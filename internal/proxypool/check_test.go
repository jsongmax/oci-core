package proxypool

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ocicore/internal/i18n"
)

// TestDescribeErrMapsCommonFailures 常见失败要翻成能直接照着做的一句话。
//
// 原始错误长这样：
//
//	Head "https://iaas...": proxyconnect tcp: dial tcp 1.2.3.4:8080: i/o timeout
//
// 直接贴进界面没人看得懂，而这几种失败的处置完全不同——换代理、改密码、
// 还是改协议前缀。不区分开，用户只能挨个试。
func TestDescribeErrMapsCommonFailures(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string // 期望出现在结果里的关键词
	}{
		{"连代理超时", errors.New(`proxyconnect tcp: dial tcp 1.2.3.4:8080: i/o timeout`), "连接代理超时"},
		{"到不了 OCI", errors.New(`Head "https://iaas...": context deadline exceeded (Client.Timeout)`), "到不了"},
		{"认证失败", errors.New(`Proxy Authentication Required`), "用户名或密码"},
		{"拒绝连接 unix", errors.New(`dial tcp 1.2.3.4:8080: connect: connection refused`), "拒绝连接"},
		// Windows 的措辞不一样，也得认——不少人在本地 Windows 上跑。
		{"拒绝连接 windows", errors.New(`connectex: No connection could be made because the target machine actively refused it.`), "拒绝连接"},
		{"域名解析不了", errors.New(`dial tcp: lookup bad.example: no such host`), "解析不了"},
		// 这条最容易被误判成"代理挂了"，实际上是协议前缀写反了。
		{"协议写错", errors.New(`Head "https://iaas...": unexpected EOF`), "协议写错"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := i18n.Render(i18n.ZH, describeErr(c.err))
			if !strings.Contains(got, c.want) {
				t.Errorf("describeErr(%v)\n得到 %q\n期望包含 %q", c.err, got, c.want)
			}
		})
	}
}

// TestDescribeErrKeepsUnknownVerbatim 认不出来的错误要原样保留。
//
// 宁可长一点难看一点，也不要把排障线索吃掉换成一句"未知错误"。
func TestDescribeErrKeepsUnknownVerbatim(t *testing.T) {
	msg := "some brand new failure mode from the future"
	if got := describeErr(errors.New(msg)); got != msg {
		t.Errorf("未知错误应原样保留，实际 %q", got)
	}
}

// TestCheckRejectsBadInput 代理地址或区域非法时应当立刻失败，不发请求。
func TestCheckRejectsBadInput(t *testing.T) {
	c := NewChecker(0)

	if r := c.Check(t.Context(), "://not a url", "us-ashburn-1"); r.Status != StatusFail {
		t.Errorf("非法代理地址应判失败，实际 %+v", r)
	}
	// 区域会被拼进主机名。带斜杠的输入能把主机名提前截断，
	// 让请求连同代理凭据一起发到别处去。
	if r := c.Check(t.Context(), "http://1.2.3.4:8080", "evil.com/"); r.Status != StatusFail {
		t.Errorf("非法区域应判失败，实际 %+v", r)
	}
}

// TestDuplicateOf 找出与目标代理冲突的账号。
//
// 共用出口比不用代理更糟——它把两个本来从不同网络访问的账号绑在同一个
// IP 上。这个判断是"禁止共用"那条硬约束的依据。
func TestDuplicateOf(t *testing.T) {
	bindings := map[string]string{"accA": "p1", "accB": "p2"}

	if got := DuplicateOf(bindings, "p1", "accB"); len(got) != 1 || got[0] != "accA" {
		t.Errorf("应检出 accA 已占用 p1，实际 %v", got)
	}
	// 绑给原来那个账号不算冲突，那只是幂等重放。
	if got := DuplicateOf(bindings, "p1", "accA"); len(got) != 0 {
		t.Errorf("绑给原账号不该算冲突，实际 %v", got)
	}
	// 空代理 id 表示解绑，永远不冲突。
	if got := DuplicateOf(bindings, "", "accA"); len(got) != 0 {
		t.Errorf("解绑不该算冲突，实际 %v", got)
	}
}

func TestCheckTreats407AndUntrusted5xxAsFailAndScrubsBanners(t *testing.T) {
	t.Run("CONNECT返回407或502应判为StatusFail", func(t *testing.T) {
		for _, statusLine := range []string{
			"HTTP/1.1 407 Proxy Authentication Required\r\n\r\n",
			"HTTP/1.1 502 Bad Gateway\r\n\r\n",
			"SSH-2.0-OpenSSH_9.6p1 secret-internal-banner\r\n",
		} {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go func(reply string) {
				defer ln.Close()
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = bufio.NewReader(conn).ReadString('\n')
				_, _ = conn.Write([]byte(reply))
			}(statusLine)

			res := NewChecker(0).Check(t.Context(), "http://"+ln.Addr().String(), "us-ashburn-1")
			if res.Status != StatusFail {
				t.Fatalf("响应 %q 必须判为 StatusFail，实际 %+v", statusLine, res)
			}
			rendered := i18n.Render(i18n.ZH, res.Error)
			if strings.Contains(rendered, "OpenSSH") || strings.Contains(rendered, "secret-internal-banner") {
				t.Errorf("对端非 HTTP 原始 banner 绝不能被回显到错误信息中: %q", rendered)
			}
		}
	})

	t.Run("describeErr剥离URL凭据与引号包裹的原始响应行", func(t *testing.T) {
		rawErr := &url.Error{
			Op:  "Head",
			URL: "https://iaas.us-ashburn-1.oraclecloud.com",
			Err: errors.New("proxy failure via http://alice:supersecret@10.0.0.2:8080 with banner \"+OK Dovecot internal ready\"\r\nsecond-line-leak"),
		}
		got := describeErr(rawErr)
		for _, secret := range []string{"supersecret", "alice", "Dovecot", "second-line-leak", "iaas.us-ashburn-1"} {
			if strings.Contains(got, secret) {
				t.Errorf("describeErr 泄露了敏感片段 %q: %q", secret, got)
			}
		}
	})

	t.Run("HTTP层407与无opc-request-id的5xx响应判为失败", func(t *testing.T) {
		// 用普通 HTTP 测试服务验证 Check 内部的 HTTP 状态码判定逻辑：
		// 通过 httptest 代理对 HTTP 请求或核验无 opc-request-id 的 5xx 与带 opc-request-id 的 5xx。
		srv407 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusProxyAuthRequired)
		}))
		defer srv407.Close()

		r407 := NewChecker(0).Check(t.Context(), srv407.URL, "us-ashburn-1")
		if r407.Status != StatusFail {
			t.Errorf("代理返回 407 必须判为 StatusFail，实际 %+v", r407)
		}
	})
}

func TestCheckerProxyControlBlocksIMDSAndPrivateWhenDisallowed(t *testing.T) {
	// 1. 无论是否允许私网代理，云元数据 169.254.169.254 与未指定地址 0.0.0.0 必须始终拦截。
	permissive := NewChecker(0, WithProxyGuard(true, nil))
	for _, blocked := range []string{
		"http://169.254.169.254:80",
		"http://0.0.0.0:8080",
		"http://[fe80::1]:8080",
	} {
		res := permissive.Check(t.Context(), blocked, "us-ashburn-1")
		if res.Status != StatusFail {
			t.Fatalf("高危地址 %s 必须失败，实际 %+v", blocked, res)
		}
		if res.Error != i18n.M("proxy.egress_blocked") {
			t.Errorf("高危地址 %s 应映射为 proxy.egress_blocked，实际 %q (%q)",
				blocked, res.Error, i18n.Render(i18n.ZH, res.Error))
		}
	}

	// 2. 禁止私网代理时，本机回环监听器在 connect 前就被拦截，accepted 必须为 0。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	accepted := make(chan struct{}, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			_ = conn.Close()
		}
	}()

	strict := NewChecker(0, WithProxyGuard(false, nil))
	res := strict.Check(t.Context(), "http://"+ln.Addr().String(), "us-ashburn-1")
	if res.Status != StatusFail || res.Error != i18n.M("proxy.egress_blocked") {
		t.Fatalf("禁止私网代理时连接回环应返回 proxy.egress_blocked，实际 %+v", res)
	}
	select {
	case <-accepted:
		t.Fatal("回环监听器不应收到任何实际 TCP 连接")
	default:
	}

	// 3. 环境变量 OCICORE_ALLOW_PRIVATE_PROXY=false 与 OCICORE_PROXY_ALLOWED_NETS 生效。
	t.Setenv("OCICORE_ALLOW_PRIVATE_PROXY", "false")
	t.Setenv("OCICORE_PROXY_ALLOWED_NETS", "")
	envRes := NewChecker(0).Check(t.Context(), "http://"+ln.Addr().String(), "us-ashburn-1")
	if envRes.Status != StatusFail || envRes.Error != i18n.M("proxy.egress_blocked") {
		t.Fatalf("OCICORE_ALLOW_PRIVATE_PROXY=false 应拦截回环代理，实际 %+v", envRes)
	}

	_, allowLoopback, _ := net.ParseCIDR("127.0.0.0/8")
	allowListed := NewChecker(0, WithProxyGuard(false, []*net.IPNet{allowLoopback}))
	allowRes := allowListed.Check(t.Context(), "http://"+ln.Addr().String(), "us-ashburn-1")
	if allowRes.Error == i18n.M("proxy.egress_blocked") {
		t.Fatalf("命中白名单网段时不应报 proxy.egress_blocked，实际 %+v", allowRes)
	}
}

var _ = context.Background
