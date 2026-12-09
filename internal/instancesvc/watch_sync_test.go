package instancesvc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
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
	"ocicore/internal/notify"
	"ocicore/internal/ociclient"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonHTTPWithRetryAfter(status int, retryAfter, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func jsonHTTP(status int, body string) *http.Response {
	return jsonHTTPWithRetryAfter(status, "", body)
}

type captureNotifier struct {
	mu   sync.Mutex
	msgs []notify.Message
}

func (n *captureNotifier) Dispatch(_ context.Context, msg notify.Message) {
	n.mu.Lock()
	n.msgs = append(n.msgs, msg)
	n.mu.Unlock()
}

func (n *captureNotifier) list() []notify.Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]notify.Message, len(n.msgs))
	copy(out, n.msgs)
	return out
}

func newTestInstanceSvc(t *testing.T, rt http.RoundTripper) (*store.Store, *Service, *store.Account, *captureNotifier) {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "inst.db"), box)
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
	tenancy := "ocid1.tenancy.oc1..aaaatokyo"
	acc, err := st.CreateAccount(context.Background(), store.NewAccount{
		Alias:           "东京",
		Code:            "TYO",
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
	svc := New(st, conns, NewBus())
	notif := &captureNotifier{}
	svc.SetNotifier(notif)
	return st, svc, acc, notif
}

func TestWatchLoopExitsOnTerminalStateAndInfersSSHUser(t *testing.T) {
	origPoll := watchPollInterval
	watchPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { watchPollInterval = origPoll })

	var getInstanceCalls atomic.Int32
	st, svc, acc, notif := newTestInstanceSvc(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/instances/"):
			getInstanceCalls.Add(1)
			return jsonHTTP(http.StatusOK, `{"id":"`+strings.TrimPrefix(r.URL.Path, "/20160918/instances/")+`","lifecycleState":"RUNNING"}`), nil
		case strings.HasSuffix(r.URL.Path, "/vnicAttachments"):
			instID := r.URL.Query().Get("instanceId")
			return jsonHTTP(http.StatusOK, `[{"id":"att-1","instanceId":"`+instID+`","vnicId":"vnic-1","lifecycleState":"ATTACHED"}]`), nil
		case strings.HasSuffix(r.URL.Path, "/vnics/vnic-1"):
			return jsonHTTP(http.StatusOK, `{"id":"vnic-1","subnetId":"sub-1","publicIp":"198.51.100.8","privateIp":"10.0.0.8","isPrimary":true}`), nil
		case strings.HasSuffix(r.URL.Path, "/privateIps"):
			return jsonHTTP(http.StatusOK, `[{"id":"priv-1","vnicId":"vnic-1","ipAddress":"10.0.0.8","isPrimary":true}]`), nil
		case strings.HasSuffix(r.URL.Path, "/bootVolumeAttachments"):
			return jsonHTTP(http.StatusOK, `[{"bootVolumeId":"bv-1","lifecycleState":"ATTACHED"}]`), nil
		case strings.HasSuffix(r.URL.Path, "/bootVolumes/bv-1"):
			return jsonHTTP(http.StatusOK, `{"id":"bv-1","sizeInGBs":50,"vpusPerGB":10}`), nil
		default:
			return jsonHTTP(http.StatusOK, `{}`), nil
		}
	}))
	ctx := context.Background()

	// 1) 已处于终态 RUNNING 的实例被调用 Watch 时，应刷新一次后立刻退出，绝不泄漏 15 分钟轮询。
	if err := st.UpsertInstance(ctx, store.Instance{
		ID: "inst-already-running", AccountID: acc.ID, Region: "ap-tokyo-1",
		CompartmentID: acc.CompartmentOCID, AvailabilityDomain: "AD-1",
		DisplayName: "running-1", LifecycleState: ociclient.LifecycleRunning,
		ImageOS: "Canonical Ubuntu", TimeCreated: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	svc.Watch("inst-already-running")
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		svc.Wait()
	}()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("已处于终态的实例轮询未及时退出（15 分钟泄漏复现）")
	}
	if len(notif.list()) != 0 {
		t.Fatalf("原本就在 RUNNING 的实例不应误报新实例就绪通知: %+v", notif.list())
	}

	// 2) 初始为 PROVISIONING（Oracle Linux），即使全量同步在第一次 tick 前已把缓存改成 RUNNING，
	// watchLoop 也必须补齐网络信息、按 ImageOS 推断出 opc 用户发送就绪通知并立即退出。
	if err := st.UpsertInstance(ctx, store.Instance{
		ID: "inst-ol", AccountID: acc.ID, Region: "ap-tokyo-1",
		CompartmentID: acc.CompartmentOCID, AvailabilityDomain: "AD-1",
		DisplayName: "ol-box", Shape: "VM.Standard.A1.Flex",
		LifecycleState: ociclient.LifecycleProvisioning,
		ImageOS:        "Oracle Linux", TimeCreated: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	svc.Watch("inst-ol")
	// 模拟并发全量同步抢先把缓存改成了 RUNNING。
	_ = st.SetInstanceState(ctx, "inst-ol", ociclient.LifecycleRunning)
	svc.Wait()

	msgs := notif.list()
	if len(msgs) != 1 || msgs[0].Body != "ssh opc@198.51.100.8" {
		t.Fatalf("Oracle Linux 应推断出 ssh opc@... 并发送就绪通知，实际 %+v", msgs)
	}

	// 3) Canonical Ubuntu 应推断出 ssh ubuntu@...
	if err := st.UpsertInstance(ctx, store.Instance{
		ID: "inst-ubuntu", AccountID: acc.ID, Region: "ap-tokyo-1",
		CompartmentID: acc.CompartmentOCID, AvailabilityDomain: "AD-1",
		DisplayName: "ub-box", Shape: "VM.Standard.A1.Flex",
		LifecycleState: ociclient.LifecycleProvisioning,
		ImageOS:        "Canonical Ubuntu", TimeCreated: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	svc.Watch("inst-ubuntu")
	svc.Wait()

	msgs = notif.list()
	if len(msgs) != 2 || msgs[1].Body != "ssh ubuntu@198.51.100.8" {
		t.Fatalf("Ubuntu 应推断出 ssh ubuntu@...，实际 %+v", msgs)
	}
}

func TestWatchVnicDeduplicatesAndDrainsOnWait(t *testing.T) {
	origPoll := vnicPollInterval
	vnicPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { vnicPollInterval = origPoll })

	release := make(chan struct{})
	var polls atomic.Int32
	st, svc, acc, _ := newTestInstanceSvc(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/vnicAttachments/att-dup") {
			polls.Add(1)
			select {
			case <-release:
				return jsonHTTP(http.StatusOK, `{"id":"att-dup","instanceId":"i-1","vnicId":"v-1","lifecycleState":"ATTACHED"}`), nil
			default:
				return jsonHTTP(http.StatusOK, `{"id":"att-dup","instanceId":"i-1","vnicId":"v-1","lifecycleState":"ATTACHING"}`), nil
			}
		}
		return jsonHTTP(http.StatusOK, `[]`), nil
	}))

	if err := st.UpsertInstance(context.Background(), store.Instance{
		ID: "i-1", AccountID: acc.ID, Region: "ap-tokyo-1",
		CompartmentID: acc.CompartmentOCID, LifecycleState: "RUNNING", TimeCreated: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 5; i++ {
		svc.watchVnic("i-1", "att-dup", "ATTACHED")
	}
	svc.watchMu.Lock()
	active := len(svc.watchingVnics)
	svc.watchMu.Unlock()
	if active != 1 {
		t.Fatalf("重复 watchVnic 应去重为 1 个协程，实际 %d", active)
	}

	close(release)
	svc.Wait()

	svc.watchMu.Lock()
	after := len(svc.watchingVnics)
	svc.watchMu.Unlock()
	if after != 0 {
		t.Errorf("Wait 返回后 watchingVnics 应清空，实际 %d", after)
	}
}

func TestSyncPreservesCachedFieldsOnTransientErrorsAndDedupsAuthFailAlerts(t *testing.T) {
	var failSubqueries atomic.Bool
	var failAuth atomic.Bool

	st, svc, acc, notif := newTestInstanceSvc(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if failAuth.Load() {
			return jsonHTTP(http.StatusUnauthorized, `{"code":"NotAuthenticated","message":"expired key"}`), nil
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/instances"):
			return jsonHTTP(http.StatusOK, `[{"id":"inst-1","compartmentId":"ocid1.tenancy.oc1..aaaatokyo","displayName":"arm","availabilityDomain":"AD-1","shape":"VM.Standard.A1.Flex","lifecycleState":"RUNNING","imageId":"img-1"}]`), nil
		case strings.Contains(r.URL.Path, "/images/"):
			return jsonHTTP(http.StatusOK, `{"id":"img-1","operatingSystem":"Canonical Ubuntu"}`), nil
		case strings.HasSuffix(r.URL.Path, "/vnicAttachments"):
			if failSubqueries.Load() {
				return jsonHTTPWithRetryAfter(http.StatusServiceUnavailable, "1", `{"code":"ServiceUnavailable","message":"busy"}`), nil
			}
			return jsonHTTP(http.StatusOK, `[{"id":"att-1","instanceId":"inst-1","vnicId":"vnic-1","lifecycleState":"ATTACHED"},{"id":"att-2","instanceId":"inst-1","vnicId":"vnic-2","lifecycleState":"ATTACHED"}]`), nil
		case strings.HasSuffix(r.URL.Path, "/vnics/vnic-1"):
			return jsonHTTP(http.StatusOK, `{"id":"vnic-1","subnetId":"sub-1","publicIp":"203.0.113.1","privateIp":"10.0.0.2","isPrimary":true,"ipv6Addresses":["2603::1"]}`), nil
		case strings.HasSuffix(r.URL.Path, "/vnics/vnic-2"):
			return jsonHTTP(http.StatusOK, `{"id":"vnic-2","subnetId":"sub-1","publicIp":"203.0.113.2","privateIp":"10.0.0.3","isPrimary":false,"ipv6Addresses":["2603::2"]}`), nil
		case strings.HasSuffix(r.URL.Path, "/publicIps"):
			if failSubqueries.Load() {
				return jsonHTTPWithRetryAfter(http.StatusServiceUnavailable, "1", `{"code":"ServiceUnavailable","message":"busy"}`), nil
			}
			return jsonHTTP(http.StatusOK, `[]`), nil
		case strings.HasSuffix(r.URL.Path, "/bootVolumes"):
			if failSubqueries.Load() {
				return jsonHTTPWithRetryAfter(http.StatusServiceUnavailable, "1", `{"code":"ServiceUnavailable","message":"busy"}`), nil
			}
			return jsonHTTP(http.StatusOK, `[{"id":"bv-1","sizeInGBs":100,"vpusPerGB":20}]`), nil
		case strings.HasSuffix(r.URL.Path, "/bootVolumeAttachments"):
			if failSubqueries.Load() {
				return jsonHTTPWithRetryAfter(http.StatusServiceUnavailable, "1", `{"code":"ServiceUnavailable","message":"busy"}`), nil
			}
			return jsonHTTP(http.StatusOK, `[{"instanceId":"inst-1","bootVolumeId":"bv-1","lifecycleState":"ATTACHED"}]`), nil
		default:
			return jsonHTTP(http.StatusOK, `[]`), nil
		}
	}))
	ctx := context.Background()

	// 1) 首轮正常同步入库完整网络与引导卷信息。
	if _, err := svc.SyncAccount(ctx, acc.ID); err != nil {
		t.Fatalf("首轮同步失败: %v", err)
	}
	if err := st.SetAccountStatus(ctx, acc.ID, store.StatusOK, ""); err != nil {
		t.Fatal(err)
	}

	// 2) 第二轮同步中网卡与引导卷旁路接口全部 503：已有缓存字段绝不能被抹空。
	failSubqueries.Store(true)
	if _, err := svc.SyncAccount(ctx, acc.ID); err != nil {
		t.Fatalf("二轮同步失败: %v", err)
	}
	got, err := st.GetInstance(ctx, "inst-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.PublicIP != "203.0.113.1" || got.PrivateIP != "10.0.0.2" || got.IPv6 != "2603::1" ||
		got.SecondaryIPv4 != "203.0.113.2" || got.SecondaryIPv6 != "2603::2" ||
		got.VnicID != "vnic-1" || got.SubnetID != "sub-1" {
		t.Errorf("旁路网络查询失败时丢失了已缓存的网络字段: %+v", got)
	}
	if got.BootVolumeID != "bv-1" || got.BootVolumeGB != 100 || got.BootVolumeVpus != 20 {
		t.Errorf("旁路引导卷查询失败时丢失了已缓存的引导卷字段: %+v", got)
	}

	// 3) 认证失败告警只在 ok -> error 首次跃迁时发 1 次，后续重复同步不再刷屏。
	failAuth.Store(true)
	if _, err := svc.SyncAll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncAll(ctx); err != nil {
		t.Fatal(err)
	}
	authAlerts := 0
	for _, m := range notif.list() {
		if m.Event == notify.EventAccountAuthFail {
			authAlerts++
		}
	}
	if authAlerts != 1 {
		t.Errorf("连续两轮 401 同步只应发送 1 次认证告警，实际 %d 次", authAlerts)
	}
}

func TestSyncAccountParallelizesAcrossRegionsAndHonorsContextCancellation(t *testing.T) {
	var activeRegions, peakRegions atomic.Int32
	blockVNIC := make(chan struct{})
	var blockNetwork atomic.Bool

	st, svc, acc, _ := newTestInstanceSvc(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/instances"):
			cur := activeRegions.Add(1)
			for {
				prev := peakRegions.Load()
				if cur <= prev || peakRegions.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(80 * time.Millisecond)
			activeRegions.Add(-1)

			host := r.URL.Host
			region := "ap-tokyo-1"
			if strings.Contains(host, "ap-osaka-1") {
				region = "ap-osaka-1"
			} else if strings.Contains(host, "us-ashburn-1") {
				region = "us-ashburn-1"
			}
			if blockNetwork.Load() {
				// 构造 10 台实例使 collectNetworkInfoWithStatus 需要排队抢占 syncConcurrency(6) 信号量。
				var items []string
				for i := 0; i < 10; i++ {
					id := region + "-inst-" + string(rune('a'+i))
					items = append(items, `{"id":"`+id+`","compartmentId":"ocid1.tenancy.oc1..aaaatokyo","displayName":"vm","availabilityDomain":"AD-1","shape":"VM.Standard.E2.1.Micro","lifecycleState":"RUNNING"}`)
				}
				return jsonHTTP(http.StatusOK, `[`+strings.Join(items, ",")+`]`), nil
			}
			return jsonHTTP(http.StatusOK, `[{"id":"`+region+`-1","compartmentId":"ocid1.tenancy.oc1..aaaatokyo","displayName":"vm","availabilityDomain":"AD-1","shape":"VM.Standard.E2.1.Micro","lifecycleState":"RUNNING"}]`), nil

		case strings.HasSuffix(r.URL.Path, "/vnicAttachments"):
			if blockNetwork.Load() {
				var items []string
				for i := 0; i < 10; i++ {
					id := "ap-tokyo-1-inst-" + string(rune('a'+i))
					vid := "vnic-" + string(rune('a'+i))
					items = append(items, `{"id":"att-`+vid+`","instanceId":"`+id+`","vnicId":"`+vid+`","lifecycleState":"ATTACHED"}`)
				}
				return jsonHTTP(http.StatusOK, `[`+strings.Join(items, ",")+`]`), nil
			}
			return jsonHTTP(http.StatusOK, `[]`), nil

		case strings.Contains(r.URL.Path, "/vnics/"):
			if blockNetwork.Load() {
				select {
				case <-blockVNIC:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			return jsonHTTP(http.StatusOK, `{"id":"vnic-1","isPrimary":true}`), nil

		default:
			return jsonHTTP(http.StatusOK, `[]`), nil
		}
	}))
	ctx := context.Background()

	// 配置 3 个订阅区域，验证 SyncAccount 并行拉取各区域而非串行等待。
	regions := []string{"ap-tokyo-1", "ap-osaka-1", "us-ashburn-1"}
	if err := st.SetAccountIdentity(ctx, acc.ID, store.AccountIdentity{Regions: regions}); err != nil {
		t.Fatal(err)
	}

	rep, err := svc.SyncAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("多区域 SyncAccount 失败: %v", err)
	}
	if rep.Regions != 3 || rep.Instances != 3 {
		t.Fatalf("应汇总 3 个区域共 3 台实例，实际 %+v", rep)
	}
	if peak := peakRegions.Load(); peak < 2 {
		t.Errorf("SyncAccount 应并发同步多区域，实际区域并发峰值仅 %d", peak)
	}

	// 验证 collectNetworkInfoWithStatus 在信号量占满且 ctx 超时时能够立即响应 ctx.Done() 退出。
	singleRegion := []string{"ap-tokyo-1"}
	if err := st.SetAccountIdentity(ctx, acc.ID, store.AccountIdentity{Regions: singleRegion}); err != nil {
		t.Fatal(err)
	}
	blockNetwork.Store(true)
	defer close(blockVNIC)

	shortCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _ = svc.SyncAccount(shortCtx, acc.ID)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("collectNetworkInfoWithStatus 信号量等待未及时响应 ctx.Done()，耗时 %v", elapsed)
	}
}
