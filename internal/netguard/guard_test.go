package netguard

import (
	"errors"
	"net"
	"net/netip"
	"testing"
)

func mustCIDRs(t *testing.T, cidrs ...string) []*net.IPNet {
	t.Helper()
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, ipNet, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatalf("ParseCIDR(%q): %v", c, err)
		}
		out = append(out, ipNet)
	}
	return out
}

func TestStrictControl(t *testing.T) {
	ctrl := StrictControl(nil)

	blocked := []string{
		"0.0.0.0:80",
		"0.1.2.3:80",
		"[::]:80",
		"127.0.0.1:8080",
		"127.255.255.254:25",
		"[::1]:443",
		"[::ffff:127.0.0.1]:80",
		"169.254.169.254:80",
		"[::ffff:169.254.169.254]:80",
		"[fe80::1]:80",
		"[fe80::1%eth0]:80",
		"10.0.0.1:80",
		"[::ffff:10.0.0.1]:80",
		"172.16.0.1:80",
		"172.31.255.254:80",
		"192.168.1.1:80",
		"[fc00::1]:80",
		"[fd12:3456::1]:80",
		"100.64.0.1:80",
		"100.100.100.200:80", // 阿里云元数据 (CGNAT)
		"192.0.0.1:80",
		"198.18.0.1:80",
		"224.0.0.1:80",
		"[ff02::1]:80",
		"240.0.0.1:80",
		"255.255.255.255:80",
		"[fec0::1]:80",
		"[64:ff9b:1::10.0.0.1]:80",
	}
	for _, addr := range blocked {
		err := ctrl("tcp", addr, nil)
		if !errors.Is(err, ErrEgressBlocked) {
			t.Errorf("StrictControl(%s) = %v, want ErrEgressBlocked", addr, err)
		}
		var be *BlockedIPError
		if !errors.As(err, &be) || !be.IP.IsValid() {
			t.Errorf("StrictControl(%s) should return *BlockedIPError, got %T (%v)", addr, err, err)
		}
	}

	allowedPublic := []string{
		"8.8.8.8:443",
		"1.1.1.1:587",
		"203.0.113.10:443",
		"172.15.255.255:443",
		"172.32.0.1:443",
		"100.63.255.255:443",
		"100.128.0.1:443",
		"[2606:4700:4700::1111]:443",
	}
	for _, addr := range allowedPublic {
		if err := ctrl("tcp", addr, nil); err != nil {
			t.Errorf("StrictControl(%s) unexpected error: %v", addr, err)
		}
	}

	// 非 IP 主机名或损坏地址必须拒绝。
	if err := ctrl("tcp", "localhost:80", nil); !errors.Is(err, ErrInvalidDialAddress) {
		t.Errorf("StrictControl(localhost:80) = %v, want ErrInvalidDialAddress", err)
	}
	if err := ctrl("tcp", "missing-port", nil); err == nil {
		t.Error("StrictControl(missing-port) should fail")
	}

	// allowed 显式放行只打开指定网段，不连带放行其余内网。
	withAllow := StrictControl(mustCIDRs(t, "10.20.0.0/16", "fd00:abcd::/32"))
	if err := withAllow("tcp", "10.20.3.4:8080", nil); err != nil {
		t.Errorf("allowed 10.20.3.4 should pass: %v", err)
	}
	if err := withAllow("tcp", "[::ffff:10.20.3.4]:8080", nil); err != nil {
		t.Errorf("IPv4-mapped allowed 10.20.3.4 should pass: %v", err)
	}
	if err := withAllow("tcp", "[fd00:abcd::9]:8080", nil); err != nil {
		t.Errorf("allowed fd00:abcd::9 should pass: %v", err)
	}
	if err := withAllow("tcp", "10.21.0.1:8080", nil); !errors.Is(err, ErrEgressBlocked) {
		t.Errorf("unlisted 10.21.0.1 should still be blocked, got %v", err)
	}
}

func TestProxyControl(t *testing.T) {
	// 1. allowPrivate = true（本机监听默认）：允许回环/内网/CGNAT 本地代理，
	// 但绝不允许云元数据链路本地、未指定地址、广播或组播。
	localCtrl := ProxyControl(true, nil)
	for _, okAddr := range []string{
		"127.0.0.1:7890",
		"[::1]:1080",
		"[::ffff:127.0.0.1]:7890",
		"192.168.1.2:7890",
		"10.0.0.2:1080",
		"172.17.0.1:7890",
		"100.100.1.2:1080", // Tailscale CGNAT
		"[fd00::2]:1080",
		"8.8.8.8:443",
	} {
		if err := localCtrl("tcp", okAddr, nil); err != nil {
			t.Errorf("ProxyControl(allowPrivate=true, %s) unexpected error: %v", okAddr, err)
		}
	}

	alwaysBlocked := []string{
		"169.254.169.254:80",
		"169.254.0.1:80",
		"[::ffff:169.254.169.254]:80",
		"[fe80::1]:80",
		"0.0.0.0:7890",
		"0.0.0.1:7890",
		"[::]:7890",
		"255.255.255.255:7890",
		"240.0.0.1:7890",
		"224.0.0.1:7890",
		"[ff02::1]:7890",
		"[fec0::1]:7890",
		"[64:ff9b:1::1]:7890",
	}
	for _, bad := range alwaysBlocked {
		if err := localCtrl("tcp", bad, nil); !errors.Is(err, ErrEgressBlocked) {
			t.Errorf("ProxyControl(allowPrivate=true, %s) = %v, want ErrEgressBlocked", bad, err)
		}
	}

	// 即使显式把 169.254.0.0/16 放进 allowed，ProxyControl 也绝不放行链路本地。
	evenWithAllow := ProxyControl(false, mustCIDRs(t, "169.254.0.0/16", "0.0.0.0/8", "127.0.0.1/32"))
	if err := evenWithAllow("tcp", "169.254.169.254:80", nil); !errors.Is(err, ErrEgressBlocked) {
		t.Errorf("ProxyControl must NEVER allow 169.254.169.254, got %v", err)
	}
	if err := evenWithAllow("tcp", "0.0.0.0:80", nil); !errors.Is(err, ErrEgressBlocked) {
		t.Errorf("ProxyControl must NEVER allow 0.0.0.0, got %v", err)
	}
	if err := evenWithAllow("tcp", "127.0.0.1:7890", nil); err != nil {
		t.Errorf("ProxyControl(allowPrivate=false) should allow explicitly listed 127.0.0.1/32: %v", err)
	}

	// 2. allowPrivate = false（公网监听默认）：拒绝回环、RFC1918、CGNAT，仅放行公网与 allowed。
	publicCtrl := ProxyControl(false, mustCIDRs(t, "192.168.50.10/32"))
	for _, bad := range []string{
		"127.0.0.1:7890",
		"[::1]:1080",
		"10.0.0.2:1080",
		"172.16.0.2:1080",
		"192.168.1.2:7890",
		"100.64.0.5:1080",
		"100.100.100.200:80",
		"[fd00::1]:1080",
	} {
		if err := publicCtrl("tcp", bad, nil); !errors.Is(err, ErrEgressBlocked) {
			t.Errorf("ProxyControl(allowPrivate=false, %s) = %v, want ErrEgressBlocked", bad, err)
		}
	}
	if err := publicCtrl("tcp", "192.168.50.10:7890", nil); err != nil {
		t.Errorf("ProxyControl(allowPrivate=false) should allow 192.168.50.10: %v", err)
	}
	if err := publicCtrl("tcp", "203.0.113.5:1080", nil); err != nil {
		t.Errorf("ProxyControl(allowPrivate=false) should allow public IP: %v", err)
	}
}

func TestPrefixesToIPNets(t *testing.T) {
	prefixes := []netip.Prefix{
		netip.MustParsePrefix("10.1.0.0/16"),
		netip.MustParsePrefix("fd00:1234::/32"),
	}
	nets := PrefixesToIPNets(prefixes)
	if len(nets) != 2 {
		t.Fatalf("len(nets) = %d, want 2", len(nets))
	}
	ctrl := StrictControl(nets)
	if err := ctrl("tcp", "10.1.9.9:80", nil); err != nil {
		t.Errorf("expected 10.1.9.9 allowed: %v", err)
	}
	if err := ctrl("tcp", "[fd00:1234::1]:80", nil); err != nil {
		t.Errorf("expected fd00:1234::1 allowed: %v", err)
	}
	if err := ctrl("tcp", "10.2.0.1:80", nil); !errors.Is(err, ErrEgressBlocked) {
		t.Errorf("expected 10.2.0.1 blocked, got %v", err)
	}
}
