package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"ocicore/internal/config"
	"ocicore/internal/cryptobox"
	"ocicore/internal/instancesvc"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
)

func newHarnessWithConfig(t *testing.T, cfg config.Config) *harness {
	t.Helper()

	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	dbDir := cfg.DataDir
	if dbDir == "" {
		dbDir = t.TempDir()
	}
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dbDir, "test.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = time.Hour
	}
	conns := ociconn.New(st)
	bus := instancesvc.NewBus()
	api := New(Deps{
		Store:     st,
		Config:    cfg,
		Conns:     conns,
		Instances: instancesvc.New(st, conns, bus),
	})
	t.Cleanup(api.jobs.Wait)
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, srv: srv, store: st, api: api, client: &http.Client{Jar: jar}, bus: bus}
}

func TestSetupBootstrapTokenLifecycle(t *testing.T) {
	// 1. 本机回环默认且未配置 OCICORE_SETUP_TOKEN：无需引导令牌。
	localH := newHarnessWithConfig(t, config.Config{Addr: "127.0.0.1:8080", SessionTTL: time.Hour})
	st := decode[statusResponse](t, localH.get("/api/status"))
	if !st.SetupRequired || st.SetupTokenRequired {
		t.Fatalf("loopback status = %+v, want setupRequired=true setupTokenRequired=false", st)
	}

	// 2. 公网监听（0.0.0.0:8080）：自动生成 DataDir/setup.token，未带或错带均 403，建出首个用户后删除令牌文件。
	pubDir := filepath.Join(t.TempDir(), "pubdata")
	pubH := newHarnessWithConfig(t, config.Config{
		Addr:       "0.0.0.0:8080",
		DataDir:    pubDir,
		SessionTTL: time.Hour,
	})
	tokenFile := filepath.Join(pubDir, "setup.token")
	rawTok, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatalf("expected auto-generated setup.token on disk: %v", err)
	}
	autoTok := strings.TrimSpace(string(rawTok))
	if len(autoTok) < 32 {
		t.Fatalf("auto setup token too short: %q", autoTok)
	}

	st = decode[statusResponse](t, pubH.get("/api/status"))
	if !st.SetupRequired || !st.SetupTokenRequired {
		t.Fatalf("public status = %+v, want setupRequired=true setupTokenRequired=true", st)
	}

	// 缺令牌 -> 403 invalid_setup_token
	resp := pubH.post("/api/setup", map[string]string{
		"username": "admin", "password": "a-very-long-password",
	})
	expectErrorCode(t, resp, http.StatusForbidden, "invalid_setup_token")

	// 错令牌 -> 403 invalid_setup_token
	resp = pubH.post("/api/setup", map[string]string{
		"username": "admin", "password": "a-very-long-password", "setupToken": "wrong-token",
	})
	expectErrorCode(t, resp, http.StatusForbidden, "invalid_setup_token")

	// 正确 JSON setupToken -> 201 Created，且磁盘上的 setup.token 被立即清除。
	resp = pubH.post("/api/setup", map[string]string{
		"username": "admin", "password": "a-very-long-password", "setupToken": autoTok,
	})
	expectStatus(t, resp, http.StatusCreated)
	resp.Body.Close()

	if _, err := os.Stat(tokenFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("setup.token should be removed after user #1 created, stat err = %v", err)
	}
	st = decode[statusResponse](t, pubH.get("/api/status"))
	if st.SetupRequired || st.SetupTokenRequired {
		t.Errorf("post-setup status = %+v, want setupRequired=false setupTokenRequired=false", st)
	}

	// 3. 本机监听但显式配置了 SetupToken：支持通过 X-Setup-Token 请求头提交。
	envH := newHarnessWithConfig(t, config.Config{
		Addr:       "127.0.0.1:8080",
		SetupToken: "explicit-env-bootstrap-token",
		SessionTTL: time.Hour,
	})
	st = decode[statusResponse](t, envH.get("/api/status"))
	if !st.SetupTokenRequired {
		t.Fatal("explicit SetupToken should require setup token even on loopback")
	}
	req, err := http.NewRequest(http.MethodPost, envH.srv.URL+"/api/setup",
		strings.NewReader(`{"username":"admin","password":"a-very-long-password"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(csrfHeader, csrfValue)
	req.Header.Set(setupTokenHeader, "explicit-env-bootstrap-token")
	resp, err = envH.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, resp, http.StatusCreated)
	resp.Body.Close()
}

func TestSecurityHeadersOnSPARootAndHSTS(t *testing.T) {
	h := newHarnessWithConfig(t, config.Config{
		TrustProxyHeaders: true,
		SessionTTL:        time.Hour,
	})
	outerMux := http.NewServeMux()
	outerMux.Handle("/api/", h.api.Handler())
	outerMux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>OCI Core</title>"))
	})
	wrapped := h.api.SecurityHeaders(outerMux)

	// 明文 HTTP 请求 SPA 根路径：必须带齐 CSP / XFO / nosniff / Referrer-Policy，不发 HSTS。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	wrapped.ServeHTTP(rec, req)
	for k, wantSub := range map[string]string{
		"Content-Security-Policy": "default-src 'self'",
		"X-Frame-Options":         "DENY",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
	} {
		if got := rec.Header().Get(k); !strings.Contains(got, wantSub) {
			t.Errorf("GET / header %s = %q, want substring %q", k, got, wantSub)
		}
	}
	if hsts := rec.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Errorf("plain HTTP should not emit HSTS, got %q", hsts)
	}

	// 经可信反向代理的 HTTPS 请求：必须附加 HSTS。
	recHTTPS := httptest.NewRecorder()
	reqHTTPS := httptest.NewRequest(http.MethodGet, "/", nil)
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	wrapped.ServeHTTP(recHTTPS, reqHTTPS)
	if hsts := recHTTPS.Header().Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=") {
		t.Errorf("HTTPS GET / missing HSTS header, got %q", hsts)
	}
}

func TestHalfSessionFiveMinuteTTLTouchThrottleAndFiveTryRevocation(t *testing.T) {
	h := newHarnessWithConfig(t, config.Config{
		TrustProxyHeaders: true,
		SessionTTL:        12 * time.Hour,
	})
	h.setupAndLogin()

	ctx := context.Background()
	u, err := h.store.GetUserByUsername(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetTOTPSecret(ctx, u.ID, dangerTestSecret); err != nil {
		t.Fatal(err)
	}
	if err := h.store.EnableTOTP(ctx, u.ID, time.Now().Unix()/30-5); err != nil {
		t.Fatal(err)
	}

	// 1. 第一步口令登录签发的半会话 TTL 必须收敛在 5 分钟以内（而非 12 小时）。
	resp := h.post("/api/auth/login", map[string]string{
		"username": "admin", "password": "a-very-long-password",
	})
	expectStatus(t, resp, http.StatusOK)
	var halfToken string
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			halfToken = c.Value
			if c.MaxAge > int(totpPendingTTL.Seconds()) {
				t.Errorf("half-session cookie MaxAge = %d, want <= %d", c.MaxAge, int(totpPendingTTL.Seconds()))
			}
		}
	}
	resp.Body.Close()
	if halfToken == "" {
		t.Fatal("missing session cookie from login")
	}

	sess, err := h.store.GetSession(ctx, halfToken)
	if err != nil {
		t.Fatalf("GetSession(halfToken): %v", err)
	}
	if rem := time.Until(sess.ExpiresAt); rem > totpPendingTTL+5*time.Second || rem <= 0 {
		t.Errorf("half-session remaining TTL = %v, want ~5m", rem)
	}

	// 半会话访问受保护接口被拒（401 totp_required），且绝不触发滑动续期。
	origExp := sess.ExpiresAt
	resp = h.get("/api/accounts")
	expectErrorCode(t, resp, http.StatusUnauthorized, "totp_required")
	sessAfter, err := h.store.GetSession(ctx, halfToken)
	if err != nil {
		t.Fatal(err)
	}
	if !sessAfter.ExpiresAt.Equal(origExp) {
		t.Errorf("half-session ExpiresAt changed from %v to %v", origExp, sessAfter.ExpiresAt)
	}

	// 2. 即使攻击者每轮切换不同 X-Forwarded-For IP，连续 5 次错误验证码也会：
	//    (a) 累满按用户限流桶 totp-user:<id>，且 (b) 永久吊销该半会话记录。
	for i := 1; i <= 5; i++ {
		req, err := http.NewRequest(http.MethodPost, h.srv.URL+"/api/auth/totp/verify",
			strings.NewReader(`{"code":"000000"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(csrfHeader, csrfValue)
		req.Header.Set("X-Forwarded-For", "198.51.100."+itoa(i))
		r, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		expectErrorCode(t, r, http.StatusUnauthorized, "invalid_code")
	}

	if _, err := h.store.GetSession(ctx, halfToken); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("half-session should be deleted after 5 failed TOTP attempts, got err = %v", err)
	}

	// 同时验证按用户维度的 TOTP 限流已生效：即便换新完整会话 + 全新 IP，第 6 次调用 disable 也被 429 拦截。
	if err := h.store.CreateTOTPVerifiedSession(ctx, u.ID, "verified-tok", "127.0.0.1", "test", 12*time.Hour); err != nil {
		t.Fatal(err)
	}
	h.useSession("verified-tok")
	req6, err := http.NewRequest(http.MethodPost, h.srv.URL+"/api/auth/totp/disable",
		strings.NewReader(`{"password":"a-very-long-password","code":"000000"}`))
	if err != nil {
		t.Fatal(err)
	}
	req6.Header.Set("Content-Type", "application/json")
	req6.Header.Set(csrfHeader, csrfValue)
	req6.Header.Set("X-Forwarded-For", "203.0.113.99")
	resp6, err := h.client.Do(req6)
	if err != nil {
		t.Fatal(err)
	}
	expectErrorCode(t, resp6, http.StatusTooManyRequests, "rate_limited")

	// 3. 验证完整会话的 TouchSession 节流：
	//    - 新会话剩余 > 3/4 TTL（12h * 3/4 = 9h）时不写库；
	//    - 旧会话剩余 < 9h（例如仅剩 2h）时触发滑动续期写回 ~12h。
	freshSess, err := h.store.GetSession(ctx, "verified-tok")
	if err != nil {
		t.Fatal(err)
	}
	resp = h.get("/api/auth/me")
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()
	freshAfter, err := h.store.GetSession(ctx, "verified-tok")
	if err != nil {
		t.Fatal(err)
	}
	if !freshAfter.ExpiresAt.Equal(freshSess.ExpiresAt) {
		t.Errorf("fresh session TouchSession should be throttled, ExpiresAt moved %v -> %v",
			freshSess.ExpiresAt, freshAfter.ExpiresAt)
	}

	if err := h.store.CreateTOTPVerifiedSession(ctx, u.ID, "aging-tok", "127.0.0.1", "test", 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	h.useSession("aging-tok")
	resp = h.get("/api/auth/me")
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()
	agingAfter, err := h.store.GetSession(ctx, "aging-tok")
	if err != nil {
		t.Fatal(err)
	}
	if rem := time.Until(agingAfter.ExpiresAt); rem < 11*time.Hour {
		t.Errorf("aging session (< 3/4 TTL) should have been touched to ~12h, got remaining %v", rem)
	}
}

func TestChangePasswordRateLimitAndElevationClearing(t *testing.T) {
	h := newHarnessWithConfig(t, config.Config{
		TrustProxyHeaders: true,
		SessionTTL:        time.Hour,
	})
	h.setupAndLogin()

	// 连续 5 次错误原密码返回 401，第 6 次即使切换 IP 也命中 pwchange:<userID> 返回 429。
	for i := 1; i <= 5; i++ {
		req, err := http.NewRequest(http.MethodPost, h.srv.URL+"/api/auth/password",
			strings.NewReader(`{"current":"wrong-password","new":"another-very-long-password"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(csrfHeader, csrfValue)
		req.Header.Set("X-Forwarded-For", "198.51.100."+itoa(20+i))
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		expectErrorCode(t, resp, http.StatusUnauthorized, "invalid_credentials")
	}

	req6, err := http.NewRequest(http.MethodPost, h.srv.URL+"/api/auth/password",
		strings.NewReader(`{"current":"wrong-password","new":"another-very-long-password"}`))
	if err != nil {
		t.Fatal(err)
	}
	req6.Header.Set("Content-Type", "application/json")
	req6.Header.Set(csrfHeader, csrfValue)
	req6.Header.Set("X-Forwarded-For", "203.0.113.77")
	resp6, err := h.client.Do(req6)
	if err != nil {
		t.Fatal(err)
	}
	expectErrorCode(t, resp6, http.StatusTooManyRequests, "rate_limited")

	// 验证 logout 与 clear 都会立即销毁内存中的危险操作复核缓存。
	h.api.elevations.grant("tok-a")
	h.api.elevations.grant("tok-b")
	if !h.api.elevations.active("tok-a") || !h.api.elevations.active("tok-b") {
		t.Fatal("expected granted tokens to be active")
	}
	h.api.elevations.revoke("tok-a")
	if h.api.elevations.active("tok-a") || !h.api.elevations.active("tok-b") {
		t.Fatal("revoke(tok-a) should only remove tok-a")
	}

	// 通过真实 HTTP 登出与 revoke-all 验证清理钩子。
	ctx := context.Background()
	u, _ := h.store.GetUserByUsername(ctx, "admin")
	if err := h.store.CreateSession(ctx, u.ID, "logout-sess", "127.0.0.1", "test", time.Hour, true); err != nil {
		t.Fatal(err)
	}
	h.api.elevations.grant("logout-sess")
	h.useSession("logout-sess")
	resp := h.post("/api/auth/logout", nil)
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()
	if h.api.elevations.active("logout-sess") {
		t.Error("handleLogout should revoke session danger elevation")
	}

	if err := h.store.CreateSession(ctx, u.ID, "revoke-all-sess", "127.0.0.1", "test", time.Hour, true); err != nil {
		t.Fatal(err)
	}
	h.api.elevations.grant("revoke-all-sess")
	h.api.elevations.grant("other-elevated-sess")
	h.useSession("revoke-all-sess")
	resp = h.post("/api/auth/sessions/revoke-all", nil)
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()
	if h.api.elevations.active("revoke-all-sess") || h.api.elevations.active("other-elevated-sess") {
		t.Error("handleRevokeSessions should clear all danger elevations")
	}
}

func TestAttemptLimiterMaxBucketsCap(t *testing.T) {
	l := newAttemptLimiter(5, 15*time.Minute)
	if l.maxKeys != maxLimiterBuckets {
		t.Fatalf("default maxKeys = %d, want %d", l.maxKeys, maxLimiterBuckets)
	}
	l.maxKeys = 64
	for i := 0; i < 250; i++ {
		l.Reserve("ip-" + itoa(i))
		if len(l.buckets) > 64 {
			t.Fatalf("len(buckets) = %d exceeded cap 64", len(l.buckets))
		}
	}
}

func TestCSRFGuardsAndDangerRoutes(t *testing.T) {
	h := newHarness(t)
	h.setupAndLogin()

	// 1. 新增 s.guard 的三个 POST 接口在缺失 X-OCI-Tools 头时必须返回 403 csrf。
	for _, path := range []string{
		"/api/capacity/probe",
		"/api/proxies/check",
		"/api/proxies/nonexistent/check",
	} {
		resp := h.do(http.MethodPost, path, map[string]any{}, false)
		expectErrorCode(t, resp, http.StatusForbidden, "csrf")
	}

	// 先创建一个测试账号，供验证 PATCH /api/accounts/{id} 的字段级危险复核。
	createResp := h.post("/api/accounts", testAccountBody(t, "ProdAcc", "PROD", "prodacc"))
	expectStatus(t, createResp, http.StatusCreated)
	created := decode[struct {
		Account store.Account `json:"account"`
	}](t, createResp)

	// 2. 开启 TOTP 与「危险操作需重新验证 TOTP」。
	h.enrollAndRelogin()
	resp := h.do(http.MethodPatch, "/api/settings", map[string]any{"requireTotpForDanger": true}, true)
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()

	// 所有新增 danger 路由在未附带 X-OCI-TOTP-Code 时必须被 403 danger_totp_required 拦下。
	dangerCalls := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/instances/inst-1/console", `{"publicKey":"ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC"}`},
		{http.MethodPost, "/api/launch", `{}`},
		{http.MethodPatch, "/api/notifications/channels/ch-1", `{"name":"x"}`},
		{http.MethodPost, "/api/proxies/bind", `{"accountId":"a","proxyId":"p"}`},
		{http.MethodPatch, "/api/proxies/p-1", `{"label":"x"}`},
		{http.MethodPatch, "/api/accounts/" + created.Account.ID, `{"proxyUrl":"http://203.0.113.10:8080"}`},
		{http.MethodPatch, "/api/accounts/" + created.Account.ID, `{"userOcid":"ocid1.user.oc1..aaaanewuser"}`},
	}
	for _, tc := range dangerCalls {
		r := h.doWithCode(tc.method, tc.path, tc.body, "")
		expectErrorCode(t, r, http.StatusForbidden, "danger_totp_required")
	}

	// 仅修改账号展示别名不属于危险字段，不应索要 TOTP。
	aliasResp := h.doWithCode(http.MethodPatch, "/api/accounts/"+created.Account.ID, `{"alias":"RenamedAlias"}`, "")
	expectStatus(t, aliasResp, http.StatusOK)
	aliasResp.Body.Close()
}

func TestAuditUsernameTruncationAndCSVFormulaEscape(t *testing.T) {
	h := newHarness(t)
	h.setupAndLogin()

	// 1. 超长登录失败用户名写入审计日志时必须截断到 128 个 UTF-8 字符。
	longUser := strings.Repeat("甲", 300)
	resp := h.post("/api/auth/login", map[string]string{
		"username": longUser, "password": "wrong-password-123",
	})
	expectStatus(t, resp, http.StatusUnauthorized)
	resp.Body.Close()

	ctx := context.Background()
	entries, _, err := h.store.ListAudit(ctx, store.AuditFilter{Action: "login", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundTruncated := false
	for _, e := range entries {
		if e.Result == store.ResultFail {
			if !utf8.ValidString(e.Target) {
				t.Fatalf("truncated audit target is invalid UTF-8: %q", e.Target)
			}
			if n := utf8.RuneCountInString(e.Target); n != maxAuditUsernameRunes {
				t.Fatalf("audit target rune count = %d, want %d", n, maxAuditUsernameRunes)
			}
			foundTruncated = true
			break
		}
	}
	if !foundTruncated {
		t.Fatal("failed login audit entry not found")
	}

	// 2. 导出 CSV 时必须对 =, +, -, @, \t, \r 开头的单元格前置单引号 '。
	payloads := []string{
		"=CMD|' /C calc'!A0",
		"+SUM(1,2)",
		"-2+3",
		"@IMPORTXML()",
		"\t=1+1",
		"\r=1+1",
	}
	for _, p := range payloads {
		if err := h.store.Audit(ctx, store.AuditEntry{
			Action: "csv_test",
			Target: p,
			Detail: "  =spaced_formula",
			IP:     "127.0.0.1",
		}); err != nil {
			t.Fatal(err)
		}
	}

	expResp := h.get("/api/audit/export?action=csv_test")
	expectStatus(t, expResp, http.StatusOK)
	rawCSV, err := io.ReadAll(expResp.Body)
	expResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	// 剥离 UTF-8 BOM 后用标准 CSV 解析器逐格检查。
	rawCSV = bytes.TrimPrefix(rawCSV, []byte{0xEF, 0xBB, 0xBF})
	records, err := csv.NewReader(bytes.NewReader(rawCSV)).ReadAll()
	if err != nil {
		t.Fatalf("parse exported CSV: %v", err)
	}
	if len(records) != len(payloads)+1 {
		t.Fatalf("CSV rows = %d, want %d", len(records), len(payloads)+1)
	}
	for i, row := range records[1:] {
		targetCell, detailCell := row[3], row[4]
		if !strings.HasPrefix(targetCell, "'") {
			t.Errorf("row %d target %q was not prefixed with single quote", i, targetCell)
		}
		if !strings.HasPrefix(detailCell, "'") {
			t.Errorf("row %d detail %q was not prefixed with single quote", i, detailCell)
		}
	}
}
