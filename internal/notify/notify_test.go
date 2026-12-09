package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
	"ocicore/internal/i18n"
	"ocicore/internal/store"
)

func TestSubscribes(t *testing.T) {
	events := []string{EventInstanceCreated, EventAccountAuthFail}

	if !subscribes(events, EventInstanceCreated) {
		t.Error("已订阅的事件应当匹配")
	}
	if subscribes(events, EventQuotaNearLimit) {
		t.Error("未订阅的事件不应匹配")
	}
	if subscribes(nil, EventInstanceCreated) {
		t.Error("空订阅列表不应匹配任何事件")
	}
}

func TestPlainTextIncludesAllParts(t *testing.T) {
	msg := Message{
		Title:  "实例已就绪",
		Body:   "ssh ubuntu@1.2.3.4",
		Fields: map[string]string{"区域": "ap-tokyo-1"},
	}
	got := plainText(msg)

	for _, want := range []string{"实例已就绪", "ssh ubuntu@1.2.3.4", "区域", "ap-tokyo-1"} {
		if !strings.Contains(got, want) {
			t.Errorf("渲染结果缺少 %q:\n%s", want, got)
		}
	}
}

func TestEventDefsAndKindDefsAreComplete(t *testing.T) {
	events := EventDefs()
	if len(events) == 0 {
		t.Fatal("应当提供可订阅事件清单")
	}
	for _, e := range events {
		if e.Key == "" || e.Label == "" || e.Description == "" {
			t.Errorf("事件定义不完整: %+v", e)
		}
	}

	kinds := KindDefs()
	if len(kinds) < 5 {
		t.Fatalf("应当支持至少 5 种渠道，实际 %d", len(kinds))
	}
	for _, k := range kinds {
		if k.Kind == "" || k.Label == "" || len(k.Fields) == 0 {
			t.Errorf("渠道定义不完整: %+v", k)
		}
		for _, f := range k.Fields {
			if f.Key == "" || f.Label == "" {
				t.Errorf("渠道 %s 的字段定义不完整: %+v", k.Kind, f)
			}
		}
	}
}

// Telegram 的 token 与各类 webhook 都必须标记为 secret，
// HTTP 层据此决定哪些字段需要打码后才能下发给前端。
func TestSecretFieldsAreMarked(t *testing.T) {
	mustBeSecret := map[string][]string{
		KindTelegram: {"token"},
		KindWeCom:    {"webhook"},
		KindDingTalk: {"webhook", "secret"},
		KindEmail:    {"password"},
		KindWebhook:  {"url"},
	}

	for _, k := range KindDefs() {
		want, ok := mustBeSecret[k.Kind]
		if !ok {
			continue
		}
		marked := map[string]bool{}
		for _, f := range k.Fields {
			if f.Secret {
				marked[f.Key] = true
			}
		}
		for _, key := range want {
			if !marked[key] {
				t.Errorf("渠道 %s 的字段 %q 必须标记为 secret", k.Kind, key)
			}
		}
	}
}

func TestSendWebhookPostsPayload(t *testing.T) {
	var received map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &received)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d := loopbackDispatcher()
	ch := &store.Channel{Kind: KindWebhook, Config: map[string]string{"url": srv.URL}}

	err := d.Send(context.Background(), ch, Message{
		Event: EventInstanceCreated, Title: "实例已就绪",
	})
	if err != nil {
		t.Fatalf("发送失败: %v", err)
	}
	if received["title"] != "实例已就绪" {
		t.Errorf("收到的 payload 不正确: %+v", received)
	}
	if received["source"] != "ocicore" {
		t.Errorf("payload 应带 source 标识: %+v", received)
	}
}

// 企业微信和钉钉在参数错误时依然返回 HTTP 200，只在 body 里写 errcode。
// 只看状态码会把失败当成功，用户到真出事时才发现一直没收到通知。
func TestSendDetectsBusinessErrorInBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":93000,"errmsg":"invalid webhook url"}`))
	}))
	defer srv.Close()

	d := loopbackDispatcher()
	ch := &store.Channel{Kind: KindWeCom, Config: map[string]string{"webhook": srv.URL}}

	err := d.Send(context.Background(), ch, Message{Title: "测试"})
	if err == nil {
		t.Fatal("响应体里的 errcode 应当被识别为失败")
	}
	if !strings.Contains(i18n.Message(i18n.ZH, err), "93000") {
		t.Errorf("错误信息应包含业务错误码: %v", err)
	}
}

func TestSendReportsHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("unauthorized"))
	}))
	defer srv.Close()

	d := loopbackDispatcher()
	ch := &store.Channel{Kind: KindWebhook, Config: map[string]string{"url": srv.URL}}

	err := d.Send(context.Background(), ch, Message{Title: "测试"})
	if err == nil {
		t.Fatal("HTTP 401 应当返回错误")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("错误信息应包含状态码: %v", err)
	}
}

func TestSendRejectsIncompleteConfig(t *testing.T) {
	d := NewDispatcher(nil)
	cases := []*store.Channel{
		{Kind: KindTelegram, Config: map[string]string{"token": "x"}}, // 缺 chatId
		{Kind: KindWeCom, Config: map[string]string{}},
		{Kind: KindWebhook, Config: map[string]string{}},
		{Kind: "unknown", Config: map[string]string{}},
	}
	for _, ch := range cases {
		if err := d.Send(context.Background(), ch, Message{Title: "x"}); err == nil {
			t.Errorf("渠道 %s 配置不全时应当报错", ch.Kind)
		}
	}
}

// 465 端口是隐式 TLS：连上后客户端必须先发 TLS ClientHello，
// 而不是像 587 那样等服务器的明文问候。
func TestSendMailImplicitTLSStartsHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	first := make(chan byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 1)
		if _, err := conn.Read(buf); err == nil {
			first <- buf[0]
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = sendMail(ctx, host, port, SecuritySSL, nil, "a@x", []string{"b@x"}, []byte("x"))

	select {
	case b := <-first:
		if b != 0x16 { // TLS handshake record
			t.Errorf("首字节 = %#x, 期望 TLS 握手记录 0x16", b)
		}
	default:
		t.Error("客户端没有主动发起 TLS 握手")
	}
}

// 服务器连上后一言不发（例如对 465 端口用了明文），发送必须按 ctx 超时返回，
// 而不是永远挂着让前端停在"发送中"。
func TestSendMailHonorsContextWhenServerSilent(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	err = sendMail(ctx, host, port, SecurityAuto, nil, "a@x", []string{"b@x"}, []byte("x"))
	if err == nil {
		t.Fatal("服务器不响应时应当报错")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("超时后没有及时返回，耗时 %v", elapsed)
	}
}

// 选了 STARTTLS 而服务器不支持时，必须报错，不能退回明文发送。
func TestSendMailRequiredStartTLSRejectsPlainServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 512)
		_, _ = conn.Write([]byte("220 fake ESMTP\r\n"))
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			line := string(buf[:n])
			switch {
			case strings.HasPrefix(line, "EHLO"):
				_, _ = conn.Write([]byte("250-fake\r\n250 AUTH PLAIN\r\n"))
			case strings.HasPrefix(line, "QUIT"):
				_, _ = conn.Write([]byte("221 bye\r\n"))
				return
			default:
				_, _ = conn.Write([]byte("250 ok\r\n"))
			}
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = sendMail(ctx, host, port, SecurityStartTLS, nil, "a@x", []string{"b@x"}, []byte("x"))
	if err == nil || !strings.Contains(i18n.Message(i18n.ZH, err), "STARTTLS") {
		t.Errorf("err = %v, 期望提示不支持 STARTTLS", err)
	}
}

func TestSendDingTalkSignsWhenSecretProvided(t *testing.T) {
	var gotQuery url.Values
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer srv.Close()

	const (
		fixedMillis = int64(1700000000123)
		secret      = "SEC_dingtalk_hmac_secret_key_42"
	)
	d := loopbackDispatcher()
	d.now = func() time.Time { return time.UnixMilli(fixedMillis) }

	ch := &store.Channel{
		Kind: KindDingTalk,
		Config: map[string]string{
			"webhook": srv.URL + "/robot/send?access_token=dt_access_tok_99",
			"secret":  "  " + secret + "  ",
		},
	}
	if err := d.Send(context.Background(), ch, Message{Title: "告警测试"}); err != nil {
		t.Fatalf("钉钉加签发送失败: %v", err)
	}

	wantTS := "1700000000123"
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(wantTS + "\n" + secret))
	wantSign := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	if gotQuery.Get("access_token") != "dt_access_tok_99" {
		t.Errorf("access_token 丢失: %v", gotQuery)
	}
	if gotQuery.Get("timestamp") != wantTS {
		t.Errorf("timestamp = %q, 期望 %q", gotQuery.Get("timestamp"), wantTS)
	}
	if gotQuery.Get("sign") != wantSign {
		t.Errorf("sign = %q, 期望 %q", gotQuery.Get("sign"), wantSign)
	}

	// 未配置 secret（含纯空白）时不附加加签参数。
	gotQuery = nil
	chNoSecret := &store.Channel{
		Kind: KindDingTalk,
		Config: map[string]string{
			"webhook": srv.URL + "/robot/send?access_token=dt_access_tok_99",
			"secret":  "   ",
		},
	}
	if err := d.Send(context.Background(), chNoSecret, Message{Title: "无加签"}); err != nil {
		t.Fatalf("钉钉无加签发送失败: %v", err)
	}
	if gotQuery.Get("timestamp") != "" || gotQuery.Get("sign") != "" {
		t.Errorf("未配置 secret 时不应附加加签参数: %v", gotQuery)
	}
}

func TestSendWebhookHonorsMethod(t *testing.T) {
	var (
		gotMethod      string
		gotContentType string
		gotBody        []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d := loopbackDispatcher()

	cases := []struct {
		cfgMethod  string
		wantMethod string
		wantBody   bool
	}{
		{"", http.MethodPost, true},
		{"post", http.MethodPost, true},
		{"PUT", http.MethodPut, true},
		{"put", http.MethodPut, true},
		{"get", http.MethodGet, false},
		{"GET", http.MethodGet, false},
	}
	for _, tc := range cases {
		gotMethod, gotContentType, gotBody = "", "", nil
		ch := &store.Channel{
			Kind:   KindWebhook,
			Config: map[string]string{"url": srv.URL + "/hook", "method": tc.cfgMethod},
		}
		if err := d.Send(context.Background(), ch, Message{Event: "test", Title: "ping"}); err != nil {
			t.Fatalf("method=%q 发送失败: %v", tc.cfgMethod, err)
		}
		if gotMethod != tc.wantMethod {
			t.Errorf("cfg method=%q: 实际方法 %q, 期望 %q", tc.cfgMethod, gotMethod, tc.wantMethod)
		}
		if tc.wantBody {
			if len(gotBody) == 0 || gotContentType != "application/json" {
				t.Errorf("method=%q 应发送 JSON body (ct=%q, len=%d)", tc.cfgMethod, gotContentType, len(gotBody))
			}
		} else if len(gotBody) != 0 {
			t.Errorf("GET 请求不应携带 body，实际 %q", string(gotBody))
		}
	}

	bad := &store.Channel{
		Kind:   KindWebhook,
		Config: map[string]string{"url": srv.URL + "/hook", "method": "DELETE"},
	}
	if err := d.Send(context.Background(), bad, Message{Title: "ping"}); err == nil {
		t.Error("不支持的 HTTP 方法应当返回错误")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSendAndPostJSONNeverLeakURLsOrSecrets(t *testing.T) {
	const (
		tgToken   = "88776655:AAH_SUPER_SECRET_TG_BOT_TOKEN_XYZ"
		dtSecret  = "SEC_SUPER_SECRET_DINGTALK_SIGN_KEY"
		dtToken   = "dt_webhook_access_token_secret_112233"
		hookToken = "slack_hook_secret_path_token_998877"
		basicPass = "proxy_or_basic_auth_pw_554433"
	)

	// 1. 传输层失败：http.Client.Do 返回带完整 URL 的 *url.Error。
	d := NewDispatcher(nil)
	d.client = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	}

	channels := []*store.Channel{
		{
			Kind:   KindTelegram,
			Config: map[string]string{"token": tgToken, "chatId": "10001"},
		},
		{
			Kind: KindDingTalk,
			Config: map[string]string{
				"webhook": "https://oapi.dingtalk.com/robot/send?access_token=" + dtToken,
				"secret":  dtSecret,
			},
		},
		{
			Kind: KindWebhook,
			Config: map[string]string{
				"url": "https://user:" + basicPass + "@hooks.example.com/services/" + hookToken,
			},
		},
	}

	forbidden := []string{
		"http://", "https://", "api.telegram.org", "oapi.dingtalk.com", "hooks.example.com",
		tgToken, dtSecret, dtToken, hookToken, basicPass,
	}

	for _, ch := range channels {
		err := d.Send(context.Background(), ch, Message{Title: "test"})
		if err == nil {
			t.Fatalf("渠道 %s 应当返回超时错误", ch.Kind)
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			t.Errorf("渠道 %s 返回的错误链中仍残留 *url.Error: %+v", ch.Kind, ue)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("渠道 %s 应保留底层 context.DeadlineExceeded，实际 %v", ch.Kind, err)
		}
		for _, text := range []string{err.Error(), i18n.Message(i18n.ZH, err), i18n.Message(i18n.EN, err)} {
			for _, secret := range forbidden {
				if strings.Contains(text, secret) {
					t.Errorf("渠道 %s 错误文本泄露了 %q: %s", ch.Kind, secret, text)
				}
			}
		}
	}

	// 2. 服务端响应体回显机密或 URL（HTTP 500 回显相对路径与完整 URL，以及 HTTP 200 业务错误信封）。
	var fullTargetURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "http500") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream failed calling " + r.URL.String() + " full=" + fullTargetURL))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":false,"description":"bad token ` + tgToken + ` at https://api.telegram.org/bot` + tgToken + `/sendMessage"}`))
	}))
	defer srv.Close()

	fullTargetURL = srv.URL + "/http500/" + hookToken + "?access_token=" + dtToken
	d2 := loopbackDispatcher()
	err500 := d2.Send(context.Background(), &store.Channel{
		Kind:   KindWebhook,
		Config: map[string]string{"url": fullTargetURL},
	}, Message{Title: "x"})
	if err500 == nil {
		t.Fatal("HTTP 500 应报错")
	}
	for _, secret := range []string{"http://", "https://", hookToken, dtToken, srv.URL} {
		if strings.Contains(err500.Error(), secret) {
			t.Errorf("HTTP 500 错误泄露了 %q: %s", secret, err500.Error())
		}
	}

	// 直接调用 postJSON 且响应把 token 编进 i18n 信封的场景。
	errBiz := d2.postJSON(context.Background(), srv.URL+"/biz", map[string]string{"a": "b"}, tgToken)
	if errBiz == nil {
		t.Fatal("ok=false 应返回错误")
	}
	for _, rendered := range []string{errBiz.Error(), i18n.Message(i18n.ZH, errBiz), i18n.Message(i18n.EN, errBiz)} {
		if strings.Contains(rendered, tgToken) || strings.Contains(rendered, "https://") || strings.Contains(rendered, "http://") {
			t.Errorf("业务错误渲染后泄露了机密: %s", rendered)
		}
	}
}

func TestDispatchScrubsLogsAndPersistedLastError(t *testing.T) {
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "notify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const tgToken = "99887766:AAH_DISPATCH_PERSIST_SECRET_TOKEN"
	ctx := context.Background()
	ch, err := st.CreateChannel(ctx, store.NewChannel{
		Kind:   KindTelegram,
		Name:   "TG告警",
		Config: map[string]string{"token": tgToken, "chatId": "42"},
		Events: []string{EventDangerOperation},
	})
	if err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prevLogger)

	d := NewDispatcher(st)
	defer d.Close()
	d.retryBackoff = 10 * time.Millisecond
	d.client = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp: i/o timeout")
		}),
	}

	d.Dispatch(ctx, Message{Event: EventDangerOperation, Title: "危险操作"})
	if err := d.Flush(ctx); err != nil {
		t.Fatalf("Flush 失败: %v", err)
	}

	if logs := logBuf.String(); strings.Contains(logs, tgToken) || strings.Contains(logs, "https://") {
		t.Errorf("slog 日志泄露了 Telegram token 或 URL: %s", logs)
	}

	saved, err := st.GetChannel(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.LastError == "" {
		t.Fatal("发送失败后应记录 last_error")
	}
	if strings.Contains(saved.LastError, tgToken) || strings.Contains(saved.LastError, "https://") {
		t.Errorf("数据库 last_error 泄露了机密: %q", saved.LastError)
	}
}

func TestScrubErrorHandlesShortSecretsAndLegacyI18nEnvelopes(t *testing.T) {
	// 短密码（如 "ey" 恰好是 base64 JSON 的前缀）绝不能破坏 i18n 信封本身。
	env := i18n.M("notify.err.no_starttls")
	clean := ScrubError(env, map[string]string{"password": "ey"})
	if got := i18n.Render(i18n.ZH, clean); !strings.Contains(got, "STARTTLS") {
		t.Errorf("短密码脱敏破坏了 i18n 信封: %q", got)
	}

	// 历史数据里如果已经把 URL 编进了 i18n 信封参数，展开后也不能出现原始 URL。
	legacyEnv := i18n.M("notify.err.channel_failed", "upstream error at https://hooks.slack.com/services/T1/B2/SECRET99")
	cleanLegacy := ScrubError(legacyEnv, nil)
	for _, lang := range []i18n.Lang{i18n.ZH, i18n.EN} {
		rendered := i18n.Render(lang, cleanLegacy)
		if strings.Contains(rendered, "https://") || strings.Contains(rendered, "SECRET99") {
			t.Errorf("信封内嵌的历史 URL 未被清除 (%s): %q", lang, rendered)
		}
	}
}

func TestEmailEgressBlockedByDefaultForPlainAndSSL(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var accepted int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted++
			_ = conn.Close()
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	d := NewDispatcher(nil)

	for _, sec := range []string{SecurityAuto, SecurityStartTLS, SecuritySSL} {
		ch := &store.Channel{
			Kind: KindEmail,
			Config: map[string]string{
				"host":     host,
				"port":     port,
				"security": sec,
				"from":     "alerts@example.com",
				"to":       "ops@example.com",
			},
		}
		err := d.Send(context.Background(), ch, Message{Title: "SSRF test"})
		if !errors.Is(err, ErrEgressBlocked) {
			t.Errorf("security=%q: expected ErrEgressBlocked, got %v", sec, err)
		}
	}
	if accepted != 0 {
		t.Errorf("loopback listener accepted %d connection(s), expected 0", accepted)
	}
}

func TestEmailCRLFInjectionAndInvalidAddressRejected(t *testing.T) {
	d := loopbackDispatcher()

	badConfigs := []map[string]string{
		{
			"host": "127.0.0.1", "port": "25",
			"from": "alerts@example.com\r\nBcc: attacker@evil.com",
			"to":   "ops@example.com",
		},
		{
			"host": "127.0.0.1", "port": "25",
			"from": "not-an-email-address",
			"to":   "ops@example.com",
		},
		{
			"host": "127.0.0.1", "port": "25",
			"from": "alerts@example.com",
			"to":   "ops@example.com\r\nBcc: attacker@evil.com",
		},
		{
			"host": "127.0.0.1", "port": "25",
			"from": "alerts@example.com",
			"to":   "ops@example.com, bad address@",
		},
	}
	for i, cfg := range badConfigs {
		ch := &store.Channel{Kind: KindEmail, Config: cfg}
		if err := d.Send(context.Background(), ch, Message{Title: "Test"}); err == nil {
			t.Errorf("case %d (%v) should be rejected", i, cfg)
		}
	}

	// 验证合法的显示名 From 与含 \r\n 的 Title 发送时：信封 MAIL FROM 用裸地址，Subject 中的 CRLF 被剥除。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var mailFromLine string
	var dataBuf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("220 fake ESMTP\r\n"))
		buf := make([]byte, 1024)
		inData := false
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			chunk := string(buf[:n])
			if inData {
				dataBuf.WriteString(chunk)
				if strings.Contains(dataBuf.String(), "\r\n.\r\n") {
					_, _ = conn.Write([]byte("250 queued\r\n"))
					inData = false
				}
				continue
			}
			switch {
			case strings.HasPrefix(chunk, "EHLO"), strings.HasPrefix(chunk, "HELO"):
				_, _ = conn.Write([]byte("250 fake\r\n"))
			case strings.HasPrefix(chunk, "MAIL FROM:"):
				mailFromLine = strings.TrimSpace(chunk)
				_, _ = conn.Write([]byte("250 ok\r\n"))
			case strings.HasPrefix(chunk, "RCPT TO:"):
				_, _ = conn.Write([]byte("250 ok\r\n"))
			case strings.HasPrefix(chunk, "DATA"):
				inData = true
				_, _ = conn.Write([]byte("354 end with .\r\n"))
			case strings.HasPrefix(chunk, "QUIT"):
				_, _ = conn.Write([]byte("221 bye\r\n"))
				return
			default:
				_, _ = conn.Write([]byte("250 ok\r\n"))
			}
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	ch := &store.Channel{
		Kind: KindEmail,
		Config: map[string]string{
			"host": host, "port": port,
			"from": "OCI Core <alerts@example.com>",
			"to":   "Ops Team <ops@example.com>",
		},
	}
	if err := d.Send(context.Background(), ch, Message{
		Title: "Alert\r\nBcc: injected@evil.com",
		Body:  "Hello",
	}); err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	<-done

	if mailFromLine != "MAIL FROM:<alerts@example.com>" {
		t.Errorf("MAIL FROM = %q, want MAIL FROM:<alerts@example.com>", mailFromLine)
	}
	headersSection, _, _ := strings.Cut(dataBuf.String(), "\r\n\r\n")
	if strings.Contains(headersSection, "\r\nBcc:") {
		t.Errorf("CRLF header injection succeeded in headers:\n%s", headersSection)
	}
}

func TestEmailSanitizesNonSMTPBanner(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	const secretBanner = "SSH-2.0-OpenSSH_9.6_InternalCorpHost_SECRET_BANNER"
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(secretBanner + "\r\n"))
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	d := loopbackDispatcher()
	ch := &store.Channel{
		Kind: KindEmail,
		Config: map[string]string{
			"host": host, "port": port,
			"from": "alerts@example.com",
			"to":   "ops@example.com",
		},
	}
	err = d.Send(context.Background(), ch, Message{Title: "Probe"})
	if err == nil {
		t.Fatal("non-SMTP server must fail")
	}
	for _, rendered := range []string{err.Error(), i18n.Message(i18n.ZH, err), i18n.Message(i18n.EN, err)} {
		if strings.Contains(rendered, "OpenSSH") || strings.Contains(rendered, "SECRET_BANNER") {
			t.Errorf("SMTP error leaked raw remote banner: %q", rendered)
		}
	}
}
