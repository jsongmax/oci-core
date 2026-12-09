package capacitysvc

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
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
	"ocicore/internal/ociclient"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newTestCapacityDeps(t *testing.T, rt http.RoundTripper) (*store.Store, *Service, *store.Account) {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "cap.db"), box)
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
	acc, err := st.CreateAccount(context.Background(), store.NewAccount{
		Alias:           "东京",
		Code:            "TYO",
		TenancyOCID:     "ocid1.tenancy.oc1..aaaatokyo",
		UserOCID:        "ocid1.user.oc1..aaaauser",
		Fingerprint:     ociclient.FingerprintOf(&rsaKey.PublicKey),
		PrivateKeyPEM:   string(keyPEM),
		DefaultRegion:   "ap-tokyo-1",
		CompartmentOCID: "ocid1.tenancy.oc1..aaaatokyo",
	})
	if err != nil {
		t.Fatal(err)
	}

	conns := ociconn.New(st, ociconn.WithTransport(rt))
	svc := New(Deps{Store: st, Conns: conns})
	return st, svc, acc
}

func TestProbeOneSkipsDisabledAccountAndSuppressesThrottleSleep(t *testing.T) {
	var calls atomic.Int32
	st, svc, acc := newTestCapacityDeps(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"code":"TooManyRequests","message":"rate limit"}`)),
		}, nil
	}))
	ctx := context.Background()

	w, err := st.CreateCapacityWatch(ctx, store.CapacityWatch{
		AccountID:          acc.ID,
		Region:             "ap-tokyo-1",
		AvailabilityDomain: "Uocm:AP-TOKYO-1-AD-1",
		Shape:              "VM.Standard.A1.Flex",
		Ocpus:              2,
		MemoryGB:           12,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1) 停用账号后：不得发出任何 OCI 请求，且应推进 last_checked_at 防止堵在队首。
	off := false
	if _, err := st.UpdateAccount(ctx, acc.ID, store.AccountUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if err := svc.probeOne(ctx, w); err != nil {
		t.Fatalf("停用账号应静默跳过而非报错: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("停用账号不应发起任何 OCI 调用，实际 %d 次", calls.Load())
	}
	afterSkip, err := st.GetCapacityWatch(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterSkip.LastCheckedAt.IsZero() {
		t.Error("停用账号跳过后应推进 LastCheckedAt，避免每轮占满到期队列")
	}

	// 2) 重新启用账号并遇到 429：WithNoThrottleRetry 必须立即返回而不睡眠 5 分钟。
	on := true
	if _, err := st.UpdateAccount(ctx, acc.ID, store.AccountUpdate{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = svc.probeOne(ctx, afterSkip)
	if apiErr, ok := ociclient.AsAPIError(err); !ok || apiErr.Class != ociclient.ClassThrottled {
		t.Fatalf("期望立即收到 ClassThrottled，实际 %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("429 探测不应在底层睡眠退避，实际耗时 %v", elapsed)
	}
	if calls.Load() != 1 {
		t.Errorf("429 不应在底层重试，实际调用 %d 次", calls.Load())
	}
}
