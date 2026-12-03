package ociclient

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

// rewriteTransport 把发往 OCI 端点的请求改道到本地测试服务器，
// 让 Do 的完整路径（拼 URL、签名、重试）能在不联网的情况下跑通。
// 签名本身不校验，服务器只记录收到的请求头。
type rewriteTransport struct {
	target string
	base   http.RoundTripper
}

func (t *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := url.Parse(t.target)
	if err != nil {
		return nil, err
	}
	req2 := req.Clone(req.Context())
	req2.URL.Scheme = u.Scheme
	req2.URL.Host = u.Host
	return t.base.RoundTrip(req2)
}

func testClientWithServer(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	c, err := New(testCreds(t, testKey(t)), WithHTTPClient(&http.Client{
		Transport: &rewriteTransport{target: srv.URL, base: http.DefaultTransport},
	}))
	if err != nil {
		t.Fatalf("建客户端失败: %v", err)
	}
	return c
}

// TestDoRetriesMutatingCallWithSameRetryToken 会改动资源的调用被自动重试时，
// 各次尝试必须带同一个 opc-retry-token，否则 OCI 会把重发当成新操作执行。
//
// 场景：第一次返回 500 瞬时错误（带 Retry-After: 1，把退避压到 1 秒），
// 第二次成功。断言两次尝试的 token 相同且非空。
func TestDoRetriesMutatingCallWithSameRetryToken(t *testing.T) {
	var mu sync.Mutex
	var tokens []string
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		tokens = append(tokens, r.Header.Get("Opc-Retry-Token"))
		if calls == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"InternalError","message":"boom"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ocid1.instance.oc1..aaaa"}`))
	}))
	defer srv.Close()

	c := testClientWithServer(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var out struct {
		ID string `json:"id"`
	}
	if _, err := c.Do(ctx, Request{
		Method:  http.MethodPost,
		Service: ServiceCore,
		Path:    "/instances",
		Region:  "ap-tokyo-1",
		Body:    map[string]any{"displayName": "test"},
	}, &out); err != nil {
		t.Fatalf("Do 失败: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("请求次数 = %d，期望 2（第一次 500 后应重试一次）", calls)
	}
	if tokens[0] == "" {
		t.Fatalf("第一次尝试没有带 opc-retry-token")
	}
	if tokens[0] != tokens[1] {
		t.Errorf("两次尝试的 token 不一致: %q vs %q（重试会被 OCI 当成新操作）", tokens[0], tokens[1])
	}
	if len(tokens[0]) != 32 {
		t.Errorf("token 长度 = %d，期望 32 个 hex 字符: %q", len(tokens[0]), tokens[0])
	}
	if _, err := hex.DecodeString(tokens[0]); err != nil {
		t.Errorf("token 不是 hex 编码: %q (%v)", tokens[0], err)
	}
}

// TestDoDoesNotSendRetryTokenForGET 只读调用天生可重发，不需要幂等标识。
func TestDoDoesNotSendRetryTokenForGET(t *testing.T) {
	var mu sync.Mutex
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tokens = append(tokens, r.Header.Get("Opc-Retry-Token"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := testClientWithServer(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := c.Do(ctx, Request{
		Method:  http.MethodGet,
		Service: ServiceCore,
		Path:    "/instances",
		Region:  "ap-tokyo-1",
	}, nil); err != nil {
		t.Fatalf("Do 失败: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tokens) != 1 || tokens[0] != "" {
		t.Errorf("GET 不应带 opc-retry-token，实际 %q", tokens)
	}
}

// TestNewRetryTokenUnique 每次逻辑调用的 token 必须不同，
// 否则两次无关的操作会被 OCI 当成同一次重试去重。
func TestNewRetryTokenUnique(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 100; i++ {
		tok := newRetryToken()
		if len(tok) != 32 {
			t.Fatalf("token 长度 = %d，期望 32: %q", len(tok), tok)
		}
		if _, ok := seen[tok]; ok {
			t.Fatalf("token 重复: %q", tok)
		}
		seen[tok] = struct{}{}
	}
}
