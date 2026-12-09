package notify

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
	"ocicore/internal/store"
)

func openTestNotifyStore(t *testing.T) *store.Store {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "notify_async.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestDispatchIsNonBlockingRetriesTransient5xxOnceAndDrainsCleanly(t *testing.T) {
	st := openTestNotifyStore(t)
	ctx := context.Background()

	var slowHits, flakyHits, authHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			slowHits.Add(1)
			time.Sleep(300 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		case "/flaky":
			if flakyHits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("temporary overload"))
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/auth401":
			authHits.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	chSlow, err := st.CreateChannel(ctx, store.NewChannel{
		Kind:   KindWebhook,
		Name:   "慢Webhook",
		Config: map[string]string{"url": srv.URL + "/slow"},
		Events: []string{EventDangerOperation},
	})
	if err != nil {
		t.Fatal(err)
	}
	chFlaky, err := st.CreateChannel(ctx, store.NewChannel{
		Kind:   KindWebhook,
		Name:   "抖动Webhook",
		Config: map[string]string{"url": srv.URL + "/flaky"},
		Events: []string{EventDangerOperation},
	})
	if err != nil {
		t.Fatal(err)
	}
	chAuth, err := st.CreateChannel(ctx, store.NewChannel{
		Kind:   KindWebhook,
		Name:   "鉴权失败Webhook",
		Config: map[string]string{"url": srv.URL + "/auth401"},
		Events: []string{EventDangerOperation},
	})
	if err != nil {
		t.Fatal(err)
	}

	d := NewDispatcher(st, WithAllowedNets([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}))
	defer d.Close()
	d.retryBackoff = 15 * time.Millisecond

	// 模拟 HTTP Handler 传入 r.Context() 并在返回后立即取消该 context：
	// Dispatch 必须立即非阻塞返回，且后台投递不受调用方 ctx 退出影响。
	reqCtx, cancelReq := context.WithCancel(ctx)
	start := time.Now()
	d.Dispatch(reqCtx, Message{Event: EventDangerOperation, Title: "删除实例", Body: "inst-1"})
	cancelReq()
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("Dispatch 应非阻塞立即入队返回，实际耗时 %v", elapsed)
	}

	flushCtx, cancelFlush := context.WithTimeout(ctx, 3*time.Second)
	defer cancelFlush()
	if err := d.Flush(flushCtx); err != nil {
		t.Fatalf("Flush 超时或失败: %v", err)
	}

	if slowHits.Load() != 1 {
		t.Errorf("慢渠道应送达 1 次，实际 %d 次", slowHits.Load())
	}
	if flakyHits.Load() != 2 {
		t.Errorf("503 瞬时故障渠道应重试 1 次共请求 2 次，实际 %d 次", flakyHits.Load())
	}
	if authHits.Load() != 1 {
		t.Errorf("401 确定性错误不得重试，实际请求 %d 次", authHits.Load())
	}

	savedSlow, _ := st.GetChannel(ctx, chSlow.ID)
	savedFlaky, _ := st.GetChannel(ctx, chFlaky.ID)
	savedAuth, _ := st.GetChannel(ctx, chAuth.ID)
	if savedSlow.LastError != "" {
		t.Errorf("慢渠道不应报错，实际 LastError=%q", savedSlow.LastError)
	}
	if savedFlaky.LastError != "" {
		t.Errorf("503 重试成功后 LastError 应清空，实际 %q", savedFlaky.LastError)
	}
	if savedAuth.LastError == "" {
		t.Error("401 失败后应落库 LastError")
	}

	// Close 幂等可重复调用，且关闭后再 Dispatch 不会 panic。
	d.Close()
	d.Close()
	d.Dispatch(ctx, Message{Event: EventDangerOperation, Title: "关闭后忽略"})
}
