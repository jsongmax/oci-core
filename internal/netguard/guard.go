// Package netguard 提供建连阶段的出网目的 IP 边界校验（net.Dialer.Control）。
//
// 校验落在套接字 connect 之前（address 已是 DNS 解析后的真实 IP:port），
// 因此同时挡住直填内网 IP、域名指向内网、DNS 重绑定以及 HTTP 30x 跳转。
package netguard

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"syscall"
)

// ErrEgressBlocked 表示拨号目标 IP 落在禁止出网的地址范围内。
var ErrEgressBlocked = errors.New("netguard: destination IP blocked")

// ErrInvalidDialAddress 表示传入 Control 的地址不是合法的已解析 IP:port。
var ErrInvalidDialAddress = errors.New("netguard: dial address is not a resolved IP:port")

// BlockedIPError 携带被拦截的具体目标 IP，便于上层按各自文案包装错误。
type BlockedIPError struct {
	IP netip.Addr
}

func (e *BlockedIPError) Error() string {
	return "netguard: destination IP blocked (" + e.IP.String() + ")"
}

func (e *BlockedIPError) Unwrap() error { return ErrEgressBlocked }

var (
	prefixThisNet      = netip.MustParsePrefix("0.0.0.0/8")      // RFC 1122 "本网络"，Linux/macOS 常路由回本机
	prefixCGNAT        = netip.MustParsePrefix("100.64.0.0/10")  // RFC 6598 运营商级 NAT（含阿里云元数据 100.100.100.200）
	prefixIETFProtocol = netip.MustParsePrefix("192.0.0.0/24")   // RFC 6890 IETF 协议分配
	prefixBenchmark    = netip.MustParsePrefix("198.18.0.0/15")  // RFC 2544 基准测试网段
	prefixReserved240  = netip.MustParsePrefix("240.0.0.0/4")    // 保留地址段（含受限广播 255.255.255.255）
	prefixSiteLocalV6  = netip.MustParsePrefix("fec0::/10")      // 已废弃的 IPv6 站点本地地址
	prefixLocalNAT64   = netip.MustParsePrefix("64:ff9b:1::/48") // RFC 8215 本地 NAT64，可映射到内网 IPv4
)

// PrefixesToIPNets 把 netip.Prefix 列表转换成标准库 []*net.IPNet。
func PrefixesToIPNets(prefixes []netip.Prefix) []*net.IPNet {
	if len(prefixes) == 0 {
		return nil
	}
	out := make([]*net.IPNet, 0, len(prefixes))
	for _, p := range prefixes {
		if !p.IsValid() {
			continue
		}
		p = p.Masked()
		addr := p.Addr().Unmap()
		var ip net.IP
		var totalBits int
		if addr.Is4() {
			a4 := addr.As4()
			ip = net.IP(a4[:])
			totalBits = 32
		} else {
			a16 := addr.As16()
			ip = net.IP(a16[:])
			totalBits = 128
		}
		bits := p.Bits()
		if bits > totalBits {
			bits = totalBits
		}
		out = append(out, &net.IPNet{
			IP:   ip,
			Mask: net.CIDRMask(bits, totalBits),
		})
	}
	return out
}

// IsPublicAddr 报告 ip 是否是默认可直连的公网单播地址。
func IsPublicAddr(ip netip.Addr) bool {
	ip = normalizeAddr(ip)
	if !ip.IsValid() {
		return false
	}
	if isAlwaysNonRoutable(ip) || isPrivateLoopbackOrCGNAT(ip) {
		return false
	}
	return true
}

// StrictControl 构造严格出网校验（用于通知 Webhook 与 SMTP 邮件）：
// 默认拒绝未指定、回环、链路本地（169.254.0.0/16、fe80::/10）、组播/广播、
// RFC1918 私网、IPv6 ULA（fc00::/7）与 CGNAT（100.64.0.0/10），除非命中 allowed。
func StrictControl(allowed []*net.IPNet) func(network, address string, c syscall.RawConn) error {
	nets := cloneNets(allowed)
	return func(_, address string, _ syscall.RawConn) error {
		ip, err := parseDialAddr(address)
		if err != nil {
			return err
		}
		if inAllowedNets(ip, nets) {
			return nil
		}
		if !IsPublicAddr(ip) {
			return &BlockedIPError{IP: ip}
		}
		return nil
	}
}

// ProxyControl 构造代理服务器拨号校验：
//   - 无论 allowPrivate 取何值，始终拦截未指定地址（0.0.0.0/8、::）、链路本地
//     （169.254.0.0/16 云元数据、fe80::/10）、组播与广播（224.0.0.0/4、240.0.0.0/4、ff00::/8）；
//   - 当 !allowPrivate 时，同时拦截回环（127.0.0.0/8、::1）、RFC1918 私网、IPv6 ULA
//     与 CGNAT（100.64.0.0/10），除非命中 allowed。
func ProxyControl(allowPrivate bool, allowed []*net.IPNet) func(network, address string, c syscall.RawConn) error {
	nets := cloneNets(allowed)
	return func(_, address string, _ syscall.RawConn) error {
		ip, err := parseDialAddr(address)
		if err != nil {
			return err
		}
		if isAlwaysNonRoutable(ip) {
			return &BlockedIPError{IP: ip}
		}
		if isPrivateLoopbackOrCGNAT(ip) {
			if allowPrivate || inAllowedNets(ip, nets) {
				return nil
			}
			return &BlockedIPError{IP: ip}
		}
		return nil
	}
}

func normalizeAddr(ip netip.Addr) netip.Addr {
	if !ip.IsValid() {
		return ip
	}
	return ip.Unmap().WithZone("")
}

func parseDialAddr(address string) (netip.Addr, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return netip.Addr{}, err
	}
	// 剥离可能附带的 IPv6 zone（如 fe80::1%eth0），确保地址解析稳定。
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsValid() {
		return netip.Addr{}, fmt.Errorf("%w: %s", ErrInvalidDialAddress, address)
	}
	return normalizeAddr(ip), nil
}

// isAlwaysNonRoutable 识别绝不应作为单播代理或业务目标的特殊地址段：
// 未指定/本网络、链路本地（含云 IMDS 169.254.169.254）、组播、保留/广播、废弃站点本地与本地 NAT64。
func isAlwaysNonRoutable(ip netip.Addr) bool {
	if !ip.IsValid() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	return prefixThisNet.Contains(ip) ||
		prefixReserved240.Contains(ip) ||
		prefixSiteLocalV6.Contains(ip) ||
		prefixLocalNAT64.Contains(ip)
}

// isPrivateLoopbackOrCGNAT 识别本机回环、内网、CGNAT 与协议专用网段。
func isPrivateLoopbackOrCGNAT(ip netip.Addr) bool {
	if ip.IsLoopback() || ip.IsPrivate() {
		return true
	}
	return prefixCGNAT.Contains(ip) ||
		prefixIETFProtocol.Contains(ip) ||
		prefixBenchmark.Contains(ip)
}

func inAllowedNets(ip netip.Addr, nets []*net.IPNet) bool {
	if len(nets) == 0 || !ip.IsValid() {
		return false
	}
	var stdIP net.IP
	if ip.Is4() {
		a4 := ip.As4()
		stdIP = net.IP(a4[:])
	} else {
		a16 := ip.As16()
		stdIP = net.IP(a16[:])
	}
	for _, n := range nets {
		if n != nil && n.Contains(stdIP) {
			return true
		}
	}
	return false
}

func cloneNets(in []*net.IPNet) []*net.IPNet {
	if len(in) == 0 {
		return nil
	}
	out := make([]*net.IPNet, 0, len(in))
	for _, n := range in {
		if n == nil {
			continue
		}
		cp := &net.IPNet{
			IP:   append(net.IP(nil), n.IP...),
			Mask: append(net.IPMask(nil), n.Mask...),
		}
		out = append(out, cp)
	}
	return out
}
