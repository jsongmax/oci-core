package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"ocicore/internal/i18n"
	"ocicore/internal/notify"
	"ocicore/internal/store"
)

func TestMaskValueUTF8Safe(t *testing.T) {
	cases := []struct {
		name         string
		in           string
		mustNotMatch []string
		wantExact    string
	}{
		{
			name:      "short_ascii",
			in:        "short",
			wantExact: "••••••••",
		},
		{
			name:      "eight_runes_multibyte",
			in:        "密码测试1234",
			wantExact: "••••••••",
		},
		{
			name:      "short_emoji_multibyte",
			in:        "🔐🔑abc",
			wantExact: "••••••••",
		},
		{
			name:         "long_chinese_secret",
			in:           "甲骨文云通知超长中文密钥测试",
			mustNotMatch: []string{"通知超长中文"},
			wantExact:    "甲骨文云••••••••密钥测试",
		},
		{
			name:         "long_emoji_secret",
			in:           "🔥🚀🌟💎SECRET🎯🎈🎁🎊",
			mustNotMatch: []string{"SECRET"},
			wantExact:    "🔥🚀🌟💎••••••••🎯🎈🎁🎊",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := maskValue(tc.in)
			if !utf8.ValidString(got) {
				t.Fatalf("maskValue(%q) 产出了非法 UTF-8 字节序列: %x", tc.in, []byte(got))
			}
			if !isMasked(got) {
				t.Errorf("maskValue(%q) = %q，应能被 isMasked 识别", tc.in, got)
			}
			if tc.wantExact != "" && got != tc.wantExact {
				t.Errorf("maskValue(%q) = %q，期望 %q", tc.in, got, tc.wantExact)
			}
			for _, secret := range tc.mustNotMatch {
				if strings.Contains(got, secret) {
					t.Errorf("maskValue(%q) = %q 仍包含中间敏感片段 %q", tc.in, got, secret)
				}
			}
		})
	}
}

func TestWebhookChannelURLMaskedAndPreservedOnPatch(t *testing.T) {
	h := newHarness(t)
	h.setupAndLogin()

	const rawURL = "https://hooks.example.com/services/T111/B222/SUPER_SECRET_WEBHOOK_TOKEN"
	resp := h.post("/api/notifications/channels", map[string]any{
		"kind":   "webhook",
		"name":   "自定义钩子",
		"config": map[string]string{"url": rawURL, "method": "post"},
		"events": []string{"danger.operation"},
	})
	expectStatus(t, resp, http.StatusCreated)
	createBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if bytes.Contains(createBody, []byte("SUPER_SECRET_WEBHOOK_TOKEN")) || bytes.Contains(createBody, []byte("hooks.example.com")) {
		t.Fatalf("创建响应泄露了完整 webhook url: %s", createBody)
	}

	// GET 列表不仅要打码 url，还必须在 kinds 元数据里声明 url 为 secret: true。
	resp = h.get("/api/notifications/channels")
	expectStatus(t, resp, http.StatusOK)
	listRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if bytes.Contains(listRaw, []byte("SUPER_SECRET_WEBHOOK_TOKEN")) || bytes.Contains(listRaw, []byte("hooks.example.com")) {
		t.Fatalf("列表响应泄露了完整 webhook url: %s", listRaw)
	}

	var list struct {
		Channels []store.Channel  `json:"channels"`
		Kinds    []notify.KindDef `json:"kinds"`
	}
	resp = h.get("/api/notifications/channels")
	expectStatus(t, resp, http.StatusOK)
	list = decode[struct {
		Channels []store.Channel  `json:"channels"`
		Kinds    []notify.KindDef `json:"kinds"`
	}](t, resp)
	if len(list.Channels) != 1 {
		t.Fatalf("channels len = %d, want 1", len(list.Channels))
	}
	created := list.Channels[0]
	if !isMasked(created.Config["url"]) {
		t.Fatalf("返回的 webhook url 未打码: %q", created.Config["url"])
	}

	urlSecretMarked := false
	for _, kd := range list.Kinds {
		if kd.Kind == notify.KindWebhook {
			for _, f := range kd.Fields {
				if f.Key == "url" && f.Secret {
					urlSecretMarked = true
				}
			}
		}
	}
	if !urlSecretMarked {
		t.Error("kinds 元数据中 webhook.url 必须标记为 secret=true")
	}

	// 1) PATCH 回传打码后的 url 并修改 method：真实 url 必须原样保留。
	resp = h.do("PATCH", "/api/notifications/channels/"+created.ID, map[string]any{
		"config": map[string]string{"url": created.Config["url"], "method": "PUT"},
	}, true)
	expectStatus(t, resp, http.StatusOK)
	patched := decode[store.Channel](t, resp)
	if !isMasked(patched.Config["url"]) {
		t.Errorf("PATCH 响应中的 url 应继续打码: %q", patched.Config["url"])
	}

	saved, err := h.store.GetChannel(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Config["url"] != rawURL {
		t.Errorf("PATCH 打码值后库内真实 url 被破坏: got %q, want %q", saved.Config["url"], rawURL)
	}
	if saved.Config["method"] != "PUT" {
		t.Errorf("method 应更新为 PUT，实际 %q", saved.Config["method"])
	}

	// 2) PATCH 省略 config 中的 url（只改 method）：真实 url 同样保留。
	resp = h.do("PATCH", "/api/notifications/channels/"+created.ID, map[string]any{
		"config": map[string]string{"method": "get"},
	}, true)
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()

	saved, err = h.store.GetChannel(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Config["url"] != rawURL {
		t.Errorf("省略 url 字段时库内真实 url 应保留: got %q", saved.Config["url"])
	}

	// 3) PATCH 提交新的合法 url：应正常更新。
	const newURL = "https://hooks.example.org/v2/NEW_ROTATED_WEBHOOK_SECRET"
	resp = h.do("PATCH", "/api/notifications/channels/"+created.ID, map[string]any{
		"config": map[string]string{"url": newURL, "method": "POST"},
	}, true)
	expectStatus(t, resp, http.StatusOK)
	resp.Body.Close()

	saved, err = h.store.GetChannel(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Config["url"] != newURL {
		t.Errorf("提交新 url 后未更新: got %q, want %q", saved.Config["url"], newURL)
	}

	// 4) 非法 method 应被 400 拒绝。
	resp = h.do("PATCH", "/api/notifications/channels/"+created.ID, map[string]any{
		"config": map[string]string{"url": created.Config["url"], "method": "DELETE"},
	}, true)
	expectStatus(t, resp, http.StatusBadRequest)
	resp.Body.Close()
}

func TestChannelLastErrorAndTestResponseScrubLegacyURLsAndSecrets(t *testing.T) {
	h := newHarness(t)
	h.setupAndLogin()

	const (
		tgToken    = "77665544:AAH_LEGACY_TELEGRAM_BOT_SECRET_TOKEN"
		hookURL    = "http://127.0.0.1:19/secret-internal-hook-token"
		legacyHTTP = "http://legacy.internal.corp/webhook/OLD_SECRET_PATH"
	)

	// 1) 测试按钮触发失败时，API 响应与落库的 last_error 都不能含原始 URL 或 secret。
	resp := h.post("/api/notifications/channels", map[string]any{
		"kind":   "webhook",
		"name":   "失败测试钩子",
		"config": map[string]string{"url": hookURL},
	})
	expectStatus(t, resp, http.StatusCreated)
	hookCh := decode[store.Channel](t, resp)

	resp = h.post("/api/notifications/channels/"+hookCh.ID+"/test", nil)
	expectStatus(t, resp, http.StatusOK)
	testRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if bytes.Contains(testRaw, []byte("http://")) || bytes.Contains(testRaw, []byte("secret-internal-hook-token")) {
		t.Errorf("测试渠道响应泄露了 webhook URL: %s", testRaw)
	}

	storedHook, err := h.store.GetChannel(t.Context(), hookCh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedHook.LastError, "http://") || strings.Contains(storedHook.LastError, "secret-internal-hook-token") {
		t.Errorf("测试失败落库的 last_error 泄露了 webhook URL: %q", storedHook.LastError)
	}

	// 2) 模拟旧版本数据库在 last_error 里残留了明文 https://...bot<TOKEN> 与 i18n 信封内嵌 http:// URL。
	resp = h.post("/api/notifications/channels", map[string]any{
		"kind":   "telegram",
		"name":   "历史遗留TG",
		"config": map[string]string{"token": tgToken, "chatId": "12345"},
	})
	expectStatus(t, resp, http.StatusCreated)
	tgCh := decode[store.Channel](t, resp)

	legacyErr := `Post "https://api.telegram.org/bot` + tgToken + `/sendMessage": context deadline exceeded; ` +
		i18n.M("notify.err.channel_failed", "redirected to "+legacyHTTP)
	if err := h.store.RecordChannelSend(t.Context(), tgCh.ID, legacyErr); err != nil {
		t.Fatal(err)
	}

	resp = h.get("/api/notifications/channels")
	expectStatus(t, resp, http.StatusOK)
	rawList, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	for _, leak := range []string{"http://", "https://", "api.telegram.org", tgToken, "legacy.internal.corp", "OLD_SECRET_PATH"} {
		if bytes.Contains(rawList, []byte(leak)) {
			t.Errorf("列表接口未清洗历史 last_error 中的 %q: %s", leak, rawList)
		}
	}
}
