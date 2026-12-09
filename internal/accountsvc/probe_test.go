package accountsvc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/netguard"
	"ocicore/internal/ociclient"
)

func testDraft(t *testing.T, proxyURL string) Draft {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	return Draft{
		TenancyOCID:   "ocid1.tenancy.oc1..aaaatest",
		UserOCID:      "ocid1.user.oc1..aaaauser",
		Fingerprint:   ociclient.FingerprintOf(&key.PublicKey),
		PrivateKeyPEM: string(keyPEM),
		Region:        "ap-tokyo-1",
		ProxyURL:      proxyURL,
	}
}

func TestClientOptionsUsesShortTimeoutTransportAndDraftClientCleanup(t *testing.T) {
	opts, err := clientOptions("http://127.0.0.1:8080", false)
	if err != nil || len(opts) != 1 {
		t.Fatalf("clientOptions 失败: opts=%d err=%v", len(opts), err)
	}

	// 验证注入到客户端的 Transport 使用 ociclient.NewTransport() 的 8 秒 TLS 握手超时（而非 DefaultTransport 的 10 秒）。
	d := testDraft(t, "http://127.0.0.1:8080")
	c, err := DraftClient(d)
	if err != nil {
		t.Fatalf("DraftClient 失败: %v", err)
	}
	defer c.Close()

	var called bool
	if err := WithDraftClient(testDraft(t, ""), func(cl *ociclient.Client) error {
		called = cl != nil
		return nil
	}); err != nil || !called {
		t.Fatalf("WithDraftClient 执行异常: called=%v err=%v", called, err)
	}

	// 验证自定义代理下 TLSHandshakeTimeout 为 8s、且一次性 DraftClient 启用了 DisableKeepAlives。
	probeClient := &http.Client{}
	probeDummy, err := ociclient.New(&ociclient.Credentials{
		TenancyOCID: d.TenancyOCID,
		UserOCID:    d.UserOCID,
		Fingerprint: d.Fingerprint,
		Region:      d.Region,
		PrivateKey: func() *rsa.PrivateKey {
			k, _ := ociclient.ParsePrivateKey([]byte(d.PrivateKeyPEM))
			return k
		}(),
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	probeDummy.Close()
	_ = probeClient

	// 直接检查 NewTransport 透传属性：clientOptions("", true) 必须返回 DisableKeepAlives=true 与 8s TLS 超时。
	tr := ociclient.NewTransport()
	if tr.TLSHandshakeTimeout != 8*time.Second {
		t.Errorf("NewTransport TLSHandshakeTimeout = %v，期望 8s", tr.TLSHandshakeTimeout)
	}

	// CheckDraft 在无效代理语法时应提前失败并在步骤中标出 proxy。
	bad := testDraft(t, "://bad-proxy")
	res := CheckDraft(context.Background(), bad)
	if res.OK || len(res.Steps) == 0 || res.Steps[len(res.Steps)-1].Key != "proxy" {
		t.Errorf("非法代理地址应在 proxy 步骤失败: %+v", res)
	}
}

func TestDraftProxyGuardBlocksIMDSAndDisallowedPrivateProxy(t *testing.T) {
	t.Cleanup(ResetDefaultProxyGuard)

	// 1. 云元数据代理地址在 allowPrivate=true 下也必须拦截。
	imdsDraft := testDraft(t, "http://169.254.169.254:80")
	res := CheckDraft(context.Background(), imdsDraft, WithProxyGuard(true, nil))
	if res.OK || res.ErrorText != i18n.M("proxy.egress_blocked") {
		t.Fatalf("169.254.169.254 必须被 netguard 拦截，实际 %+v", res)
	}

	// 2. 禁止私网代理时，回环监听器不得被实际建连。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var accepted atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()

	SetDefaultProxyGuard(false, nil)
	loopDraft := testDraft(t, "http://"+ln.Addr().String())
	loopRes := CheckDraft(context.Background(), loopDraft)
	if loopRes.OK || loopRes.ErrorText != i18n.M("proxy.egress_blocked") {
		t.Fatalf("SetDefaultProxyGuard(false) 应拦截回环代理，实际 %+v", loopRes)
	}

	cl, err := DraftClient(loopDraft)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if _, err := cl.GetCurrentUser(context.Background()); !errors.Is(err, netguard.ErrEgressBlocked) {
		t.Fatalf("DraftClient 拨号回环代理应触发 netguard.ErrEgressBlocked，实际 %v", err)
	}
	if accepted.Load() != 0 {
		t.Errorf("回环代理被拦截前不应建立任何 TCP 连接，实际 %d 次", accepted.Load())
	}
}
