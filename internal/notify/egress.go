package notify

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/netguard"
)

// 出网边界。
//
// 通知 URL 与 SMTP 服务器均由面板管理员填写，面板进程却往往能访问宿主机回环、
// Docker 网桥、云元数据和内网服务。没有边界的话，一个被盗的会话就能借面板向这些
// 地址发请求，错误响应还会把对方返回的一部分内容带回界面。
//
// 默认拒绝回环、私有、链路本地等非公网目的地；确需推到内网服务时，
// 由部署方用 OCICORE_NOTIFY_ALLOWED_NETS 显式放行目标网段。
//
// 校验落在真正建连的那一刻（net.Dialer.Control 拿到的是解析后的 IP），
// 而不是只在保存配置时看一眼主机名：后者挡不住 DNS 重绑定，也挡不住跳转。
// 每次跳转都会重新拨号，因此同样受约束。
//
// 通知客户端**不使用** HTTP_PROXY / HTTPS_PROXY 等环境代理。经代理时建连的是代理，
// 目标域名交给代理自己去解析，面板这边无论预检多少次，都拦不住代理端解析到内网
// （DNS 重绑定）。与其给出一个经代理时并不成立的保证，不如只走直连。

// maxRedirects 是允许跟随的跳转次数。正常的 webhook 不该跳转，留一点余量即可。
const maxRedirects = 3

// ErrEgressBlocked 表示通知目标落在默认禁止的地址范围内。
var ErrEgressBlocked = i18n.Err("notify.err.egress_blocked")

// egressGuard 判断一个目的 IP 能否被通知请求（Webhook / SMTP）访问。
type egressGuard struct {
	allowed []netip.Prefix
}

// isPublic 报告 ip 是否是可以默认访问的公网地址。
func isPublic(ip netip.Addr) bool {
	return netguard.IsPublicAddr(ip)
}

// control 在套接字 connect 之前执行，address 已是解析后的 IP:端口。
func (g *egressGuard) control(network, address string, c syscall.RawConn) error {
	strict := netguard.StrictControl(netguard.PrefixesToIPNets(g.allowed))
	err := strict(network, address, c)
	if err == nil {
		return nil
	}
	var blocked *netguard.BlockedIPError
	if errors.As(err, &blocked) {
		return fmt.Errorf("%w%s", ErrEgressBlocked, i18n.M("notify.err.egress_hint", blocked.IP.String()))
	}
	if errors.Is(err, netguard.ErrInvalidDialAddress) {
		return i18n.Err("notify.err.dial_not_ip", address)
	}
	return err
}

func newStrictDialControl(allowed []netip.Prefix) func(string, string, syscall.RawConn) error {
	g := &egressGuard{allowed: append([]netip.Prefix(nil), allowed...)}
	return g.control
}

// newHTTPClient 构造带出网边界的 HTTP 客户端。
func newHTTPClient(allowed []netip.Prefix) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   newStrictDialControl(allowed),
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	// 不走环境代理，原因见文件开头。
	transport.Proxy = nil
	transport.DialContext = dialer.DialContext

	return &http.Client{
		Timeout:   sendTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return i18n.Err("notify.err.too_many_redirect", maxRedirects)
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return i18n.Err("notify.err.bad_redirect", req.URL.Scheme)
			}
			return nil
		},
	}
}
