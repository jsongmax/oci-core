package ociclient

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"ocicore/internal/netguard"
)

// NewProxyTransport 构造绑定指定代理地址且挂载 netguard.ProxyControl 拨号边界校验的 HTTP 传输层。
//
// 无论 allowPrivate 取何值，链路本地（169.254.0.0/16 云元数据、fe80::/10）、未指定地址（0.0.0.0/8、::）
// 与组播/广播地址始终被拦截；当 !allowPrivate 时，回环、RFC1918 私网、IPv6 ULA 与 CGNAT 也一并拦截（除非命中 allowed）。
func NewProxyTransport(proxyURL *url.URL, allowPrivate bool, allowed []*net.IPNet) *http.Transport {
	t := defaultTransport()
	if proxyURL != nil {
		t.Proxy = http.ProxyURL(proxyURL)
	}
	t.DialContext = NewGuardedProxyDialContext(8*time.Second, allowPrivate, allowed)
	return t
}

// NewGuardedProxyDialContext 构造带 netguard.ProxyControl 校验的 DialContext。
//
// 除了挂载 net.Dialer.Control（拦截 DNS 解析与重绑定后的真实目标 IP）之外，还在进入标准库拨号前
// 对字面量 IP 预先执行一次同一份 Control：因为 Go 标准库 internetAddrList 会把未指定地址
// 0.0.0.0 / :: 静默改写成回环地址 127.0.0.1 / ::1，若仅靠 Control 会在 allowPrivate=true 时放过 0.0.0.0。
func NewGuardedProxyDialContext(timeout time.Duration, allowPrivate bool, allowed []*net.IPNet) func(ctx context.Context, network, addr string) (net.Conn, error) {
	control := netguard.ProxyControl(allowPrivate, allowed)
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		Control:   control,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, port, err := net.SplitHostPort(addr); err == nil {
			cleanHost := host
			if idx := strings.IndexByte(cleanHost, '%'); idx >= 0 {
				cleanHost = cleanHost[:idx]
			}
			if ip, parseErr := netip.ParseAddr(cleanHost); parseErr == nil {
				if err := control(network, net.JoinHostPort(ip.Unmap().String(), port), nil); err != nil {
					return nil, err
				}
			}
		}
		return dialer.DialContext(ctx, network, addr)
	}
}

// DefaultProxyGuard 从环境变量（OCICORE_ALLOW_PRIVATE_PROXY / OCICORE_PROXY_ALLOWED_NETS / OCICORE_ADDR，
// 兼容旧前缀 OCI_TOOLS_）推导默认代理出网边界策略，与 config.Load 保持一致。
func DefaultProxyGuard() (bool, []*net.IPNet) {
	addr := lookupGuardEnv("ADDR")
	allowPrivate := !addrListensPublicly(addr)
	if v := lookupGuardEnv("ALLOW_PRIVATE_PROXY"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			allowPrivate = b
		} else {
			// 环境变量配置格式异常时按安全侧（禁止私网代理）降级。
			allowPrivate = false
		}
	}

	var allowed []*net.IPNet
	if raw := lookupGuardEnv("PROXY_ALLOWED_NETS"); raw != "" {
		var prefixes []netip.Prefix
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if strings.Contains(part, "/") {
				if p, err := netip.ParsePrefix(part); err == nil {
					prefixes = append(prefixes, p.Masked())
				}
				continue
			}
			if a, err := netip.ParseAddr(part); err == nil {
				u := a.Unmap()
				prefixes = append(prefixes, netip.PrefixFrom(u, u.BitLen()))
			}
		}
		allowed = netguard.PrefixesToIPNets(prefixes)
	}
	return allowPrivate, allowed
}

func lookupGuardEnv(name string) string {
	if v := strings.TrimSpace(os.Getenv("OCICORE_" + name)); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("OCI_TOOLS_" + name))
}

func addrListensPublicly(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return false
	}
	host := addr
	if idx := strings.LastIndex(host, ":"); idx >= 0 {
		host = host[:idx]
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Unmap().IsLoopback() {
		return false
	}
	return true
}
