package httpapi

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ocicore/internal/instancesvc"
	"ocicore/internal/jobsvc"
	"ocicore/internal/store"
)

// TestSSEExitsPromptlyOnCloseEventsAndServerShutdown 验证停机时先调 CloseEvents()
// 能让活跃的 /api/events 长连接立刻返回，不再把 http.Server.Shutdown 拖到超时。
func TestSSEExitsPromptlyOnCloseEventsAndServerShutdown(t *testing.T) {
	h := newHarness(t)
	h.setupAndLogin()

	srv := httptest.NewUnstartedServer(h.api.Handler())
	srv.Start()
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range h.client.Jar.Cookies(mustParseURL(t, h.srv.URL)) {
		req.AddCookie(c)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("建立 SSE 连接失败: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("读取 SSE 首行失败: %v", err)
	}
	if !strings.HasPrefix(line, "retry:") {
		t.Fatalf("首行 = %q，期望以 retry: 开头", strings.TrimSpace(line))
	}

	streamEOF := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, reader)
		streamEOF <- err
	}()

	// 模拟 cmd/server 优雅停机顺序：先关事件总线，再调 srv.Config.Shutdown。
	h.api.CloseEvents()
	// 幂等校验：重复调用不应 panic。
	h.api.CloseEvents()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Config.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("CloseEvents 后 http.Server.Shutdown 仍超时或报错: %v", err)
	}

	select {
	case err := <-streamEOF:
		if err != nil {
			t.Fatalf("SSE 响应流关闭时返回意外错误: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CloseEvents 后 SSE 客户端流未结束")
	}
}

// TestSSEExitsOnSessionRevocationHeartbeat 验证会话被注销或失效后，
// 已打开的 SSE 连接会在下一次心跳复核时自动断开，不会继续收事件。
func TestSSEExitsOnSessionRevocationHeartbeat(t *testing.T) {
	h := newHarness(t)
	h.api.sseHeartbeat = 25 * time.Millisecond
	h.setupAndLogin()

	req, err := http.NewRequest(http.MethodGet, h.srv.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("建立 SSE 连接失败: %v", err)
	}
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	reader := bufio.NewReader(resp.Body)

	// 等到至少收到一次心跳，确认有效会话下心跳可正常续传。
	gotPing := make(chan error, 1)
	go func() {
		for {
			l, err := reader.ReadString('\n')
			if err != nil {
				gotPing <- err
				return
			}
			if strings.HasPrefix(l, ": ping") {
				gotPing <- nil
				return
			}
		}
	}()
	select {
	case err := <-gotPing:
		if err != nil {
			t.Fatalf("等待首次心跳失败: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未在预期时间内收到 SSE 心跳")
	}

	// 登出当前会话（库里删除 session），下一次心跳复核应当立刻结束该 SSE 连接。
	logoutResp := h.post("/api/auth/logout", nil)
	expectStatus(t, logoutResp, http.StatusOK)
	logoutResp.Body.Close()

	closed := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, reader)
		closed <- err
	}()

	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("会话撤销后 SSE 流关闭异常: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("会话撤销后 SSE 连接未在心跳周期内主动关闭")
	}
}

// TestSSEExitsWhenTOTPUnverifiedOnHeartbeat 验证心跳复核时若用户启用了 TOTP
// 而会话处于未通过第二因子的状态，SSE 流同样会立即断开。
func TestSSEExitsWhenTOTPUnverifiedOnHeartbeat(t *testing.T) {
	h := newHarness(t)
	h.api.sseHeartbeat = 25 * time.Millisecond
	h.setupAndLogin()

	req, err := http.NewRequest(http.MethodGet, h.srv.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("建立 SSE 连接失败: %v", err)
	}
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	reader := bufio.NewReader(resp.Body)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("读取首行失败: %v", err)
	}

	// 模拟极端竞态：底层会话仍存在但 totp_verified 变为 0 且用户已启用 TOTP。
	user, err := h.store.GetUserByUsername(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetTOTPSecret(t.Context(), user.ID, "JBSWY3DPEHPK3PXP"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB().ExecContext(t.Context(),
		`UPDATE users SET totp_enabled = 1 WHERE id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB().ExecContext(t.Context(),
		`UPDATE sessions SET totp_verified = 0 WHERE user_id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}

	closed := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, reader)
		closed <- err
	}()

	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("未通过 TOTP 的会话下 SSE 关闭异常: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未通过 TOTP 的会话下 SSE 未在心跳时断开")
	}
}

type failingSSEWriter struct {
	header      http.Header
	failAfter   int
	writes      int
	wroteHeader bool
}

func (w *failingSSEWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *failingSSEWriter) WriteHeader(int) { w.wroteHeader = true }

func (w *failingSSEWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > w.failAfter {
		return 0, errors.New("broken pipe")
	}
	return len(p), nil
}

func (w *failingSSEWriter) Flush() {}

// TestSSEExitsImmediatelyOnWriteError 验证写出失败时 handleEvents 立刻退出并释放订阅。
func TestSSEExitsImmediatelyOnWriteError(t *testing.T) {
	h := newHarness(t)

	// 1. 首次 retry 写出即失败。
	req1 := httptest.NewRequest(http.MethodGet, "/api/events", nil)
	w1 := &failingSSEWriter{failAfter: 0}
	h.api.handleEvents(w1, req1)
	if got := h.bus.SubscriberCount(); got != 0 {
		t.Fatalf("首次写失败后残留订阅数 = %d，期望 0", got)
	}

	// 2. 首次写出成功，后续事件写出失败时应立即退出。
	req2 := httptest.NewRequest(http.MethodGet, "/api/events", nil)
	w2 := &failingSSEWriter{failAfter: 1}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.api.handleEvents(w2, req2)
	}()

	deadline := time.Now().Add(time.Second)
	for h.bus.SubscriberCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	h.bus.Publish(instancesvc.Event{Type: "test.fail_write"})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("事件写失败后 handleEvents 未立即退出")
	}
	if got := h.bus.SubscriberCount(); got != 0 {
		t.Fatalf("事件写失败退出后残留订阅数 = %d，期望 0", got)
	}
}

// TestServerWaitDrainsInFlightJobs 验证 Server.Wait 在 ctx 超时前阻塞等待后台任务落库完成，
// 超时时返回 ctx.Err()，排空后 SQLite 中状态已完整落定。
func TestServerWaitDrainsInFlightJobs(t *testing.T) {
	h := newHarness(t)

	started := make(chan struct{})
	release := make(chan struct{})

	job, err := h.api.jobs.Submit(jobsvc.Spec{
		Kind:  "test.drain",
		Title: "停机排空测试",
	}, func(ctx context.Context, p *jobsvc.Progress) (jobsvc.Outcome, error) {
		p.Step("执行中")
		close(started)
		<-release
		return jobsvc.Outcome{Summary: "安全落库"}, nil
	})
	if err != nil {
		t.Fatalf("提交任务失败: %v", err)
	}
	<-started

	// 任务仍在运行时，短超时应当按期返回 DeadlineExceeded。
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer shortCancel()
	if err := h.api.Wait(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("任务未结束时 Wait 应返回 DeadlineExceeded，实际: %v", err)
	}

	// 放行任务后，Wait 应当等到任务把终态写进 SQLite 才返回 nil。
	close(release)
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer drainCancel()
	if err := h.api.Wait(drainCtx); err != nil {
		t.Fatalf("排空后台任务失败: %v", err)
	}

	saved, err := h.store.GetJob(context.Background(), job.ID)
	if err != nil {
		t.Fatalf("读取落库任务失败: %v", err)
	}
	if saved.Status != store.JobSucceeded || saved.Summary != "安全落库" {
		t.Fatalf("Wait 返回后任务终态未落库: %+v", saved)
	}
}
