package billingsvc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func billingJSONResp(status int, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newTestBillingSvc(t *testing.T, rt http.RoundTripper) (*store.Store, *Service, *store.Account) {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "billing.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey),
	})
	tenancy := "ocid1.tenancy.oc1..aaaabill"
	acc, err := st.CreateAccount(context.Background(), store.NewAccount{
		Alias:           "账单测试",
		Code:            "BIL",
		TenancyOCID:     tenancy,
		UserOCID:        "ocid1.user.oc1..aaaauser",
		Fingerprint:     ociclient.FingerprintOf(&rsaKey.PublicKey),
		PrivateKeyPEM:   string(keyPEM),
		DefaultRegion:   "ap-tokyo-1",
		CompartmentOCID: tenancy,
	})
	if err != nil {
		t.Fatal(err)
	}

	conns := ociconn.New(st, ociconn.WithTransport(rt))
	return st, New(Deps{Store: st, Conns: conns}), acc
}

func TestFoldBucketsNeverSumsAcrossIncompatibleUnits(t *testing.T) {
	items := []ociclient.UsageItem{
		{Service: "BLOCK_STORAGE", ComputedQuantity: amount(50), Unit: "GB Months"},
		{Service: "BLOCK_STORAGE", ComputedQuantity: amount(500), Unit: "Performance Units"},
		{Service: "BLOCK_STORAGE", ComputedQuantity: amount(30), Unit: "GB Months"},
	}

	got := foldBuckets(items, true)
	if len(got) != 2 {
		t.Fatalf("同一服务的不同单位必须拆分为独立行而非混合相加，实际 %d 行: %+v", len(got), got)
	}
	if got[0].Unit != "Performance Units" || got[0].Quantity != 500 {
		t.Errorf("第一行应为 500 Performance Units，实际 %+v", got[0])
	}
	if got[1].Unit != "GB Months" || got[1].Quantity != 80 {
		t.Errorf("第二行应为同单位合并后的 80 GB Months，实际 %+v", got[1])
	}
	if i18n.Render(i18n.ZH, got[0].Key) != "块存储" || i18n.Render(i18n.ZH, got[1].Key) != "块存储" {
		t.Errorf("服务名的 i18n 信封不应被破坏: %+v", got)
	}
}

func TestDetailForSkipsPartialErrorCacheCoalescesAndInvalidates(t *testing.T) {
	var failUsage atomic.Bool
	var apiCalls atomic.Int32
	var slowFetch atomic.Bool

	_, svc, acc := newTestBillingSvc(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		apiCalls.Add(1)
		if slowFetch.Load() {
			time.Sleep(40 * time.Millisecond)
		}
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		qType, _ := req["queryType"].(string)
		if qType == "USAGE" && failUsage.Load() {
			return billingJSONResp(http.StatusTooManyRequests, `{"code":"TooManyRequests","message":"throttled"}`), nil
		}
		return billingJSONResp(http.StatusOK, `{"items":[{"timeUsageStarted":"2026-10-01T00:00:00Z","computedAmount":0,"computedQuantity":12,"unit":"GB","currency":"USD","service":"COMPUTE","skuName":"Outbound Data Transfer Zone 1"}]}`), nil
	}))
	ctx := context.Background()

	// 1. 子查询（USAGE）发生 429 局部失败时，当次返回可用主数据，但绝不能写入 30 分钟缓存。
	failUsage.Store(true)
	partial := svc.DetailFor(ociclient.WithNoThrottleRetry(ctx), acc, 30, false)
	if partial.Status != StatusFree {
		t.Fatalf("主查询成功（金额 0）应返回 StatusFree，实际 %+v", partial)
	}
	svc.mu.Lock()
	_, cachedAfterPartial := svc.details[acc.ID+"|30"]
	svc.mu.Unlock()
	if cachedAfterPartial {
		t.Fatal("存在子查询失败的残缺 Detail 绝不能写入 30 分钟缓存")
	}

	// 2. 恢复正常后，10 路并发 DetailFor(!refresh) 必须单飞合并为 1 轮（4 个子请求），并写入缓存。
	failUsage.Store(false)
	slowFetch.Store(true)
	apiCalls.Store(0)

	const callers = 10
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]Detail, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx] = svc.DetailFor(ctx, acc, 30, false)
		}(i)
	}
	close(start)
	wg.Wait()

	if got := apiCalls.Load(); got != 4 {
		t.Fatalf("10 路并发 DetailFor 应单飞合并为 4 次底层 Usage API 请求，实际 %d 次", got)
	}
	for i, r := range results {
		if r.Status != StatusFree || len(r.Usage) == 0 {
			t.Errorf("caller %d 结果不完整: %+v", i, r)
		}
	}

	// 3. EgressFor 在金额为 0 时应返回 StatusFree（而非 StatusOK），金额 > 0 时返回 StatusOK。
	slowFetch.Store(false)
	egFree := svc.EgressFor(ctx, acc, true)
	if egFree.Status != StatusFree || egFree.UsedGB != 12 {
		t.Fatalf("零金额出站流量报告应为 StatusFree 且 UsedGB=12，实际 %+v", egFree)
	}
	_ = svc.Summary(ctx, acc, true)

	// 4. Invalidate 必须同时清理 sums、egress 与所有该账号前缀的 details 缓存。
	svc.Invalidate(acc.ID)
	svc.mu.Lock()
	_, hasSum := svc.sums[acc.ID]
	_, hasEg := svc.egress[acc.ID]
	_, hasDet := svc.details[acc.ID+"|30"]
	svc.mu.Unlock()
	if hasSum || hasEg || hasDet {
		t.Errorf("Invalidate 未彻底清除账号缓存: sum=%v egress=%v detail=%v", hasSum, hasEg, hasDet)
	}
}

func TestSummariesHonorsCancelledContextOnSemaphoreWait(t *testing.T) {
	block := make(chan struct{})
	st, svc, acc1 := newTestBillingSvc(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		select {
		case <-block:
			return billingJSONResp(http.StatusOK, `{"items":[]}`), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}))

	accounts := make([]store.Account, 8)
	for i := range accounts {
		a := *acc1
		a.ID = acc1.ID + "-" + string(rune('a'+i))
		accounts[i] = a
	}
	_ = st

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	defer close(block)

	start := time.Now()
	out := svc.Summaries(ctx, accounts, true)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Summaries 在 ctx 取消后仍长时间卡死: %v", elapsed)
	}
	if len(out) != len(accounts) {
		t.Fatalf("返回切片长度 = %d，期望 %d", len(out), len(accounts))
	}
	for i, s := range out {
		if s.Status != StatusError {
			t.Errorf("账号 %d 在超时取消后状态应为 StatusError，实际 %+v", i, s)
		}
	}
}
