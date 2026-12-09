package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAllowedNets(t *testing.T) {
	nets, err := parseAllowedNets(" 10.0.0.0/8, 192.168.1.5 ,fd00::/8,")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.0.0.0/8", "192.168.1.5/32", "fd00::/8"}
	if len(nets) != len(want) {
		t.Fatalf("解析结果 %v，期望 %v", nets, want)
	}
	for i, w := range want {
		if nets[i].String() != w {
			t.Errorf("第 %d 项 = %s，期望 %s", i, nets[i], w)
		}
	}
	for _, bad := range []string{"10.0.0.0/33", "not-an-ip"} {
		if _, err := parseAllowedNets(bad); err == nil {
			t.Errorf("%q 应报错", bad)
		}
	}
}

func TestListensPublicly(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"", false}, // 零值 Config{} 在单元测试里等价于默认回环
		{"127.0.0.1:8080", false},
		{"127.0.0.2:8080", false},
		{"localhost:8080", false},
		{"LOCALHOST:8080", false},
		{"[::1]:8080", false},
		{":8080", true},
		{"0.0.0.0:8080", true},
		{"[::]:8080", true},
		{"192.168.1.10:8080", true},
	}
	for _, tc := range cases {
		got := (Config{Addr: tc.addr}).ListensPublicly()
		if got != tc.want {
			t.Errorf("Config{Addr: %q}.ListensPublicly() = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestLoadSecurityAndProxyFields(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	keyFile := filepath.Join(t.TempDir(), "secrets", "master.key")

	// 1. 默认本机监听：AllowPrivateProxy 默认 true，MasterKeyPath 落在 DataDir 内。
	t.Setenv("OCICORE_ADDR", "127.0.0.1:8080")
	t.Setenv("OCICORE_DATA_DIR", dataDir)
	t.Setenv("OCICORE_MASTER_KEY_FILE", "")
	t.Setenv("OCICORE_SETUP_TOKEN", "")
	t.Setenv("OCICORE_ALLOW_PRIVATE_PROXY", "")
	t.Setenv("OCICORE_PROXY_ALLOWED_NETS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if !cfg.AllowPrivateProxy {
		t.Error("loopback default should set AllowPrivateProxy = true")
	}
	if !cfg.MasterKeyInsideDataDir() {
		t.Error("default MasterKeyPath should report MasterKeyInsideDataDir() == true")
	}

	// 2. 公网监听：AllowPrivateProxy 默认自动收紧为 false；显式分离 MasterKeyFile 后不再位于 DataDir 内。
	t.Setenv("OCICORE_ADDR", "0.0.0.0:8080")
	t.Setenv("OCICORE_MASTER_KEY_FILE", keyFile)
	t.Setenv("OCICORE_SETUP_TOKEN", "bootstrap-secret-123")
	t.Setenv("OCICORE_PROXY_ALLOWED_NETS", "10.88.0.0/16,192.168.99.1")

	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() public unexpected error: %v", err)
	}
	if cfg.AllowPrivateProxy {
		t.Error("public Addr default should set AllowPrivateProxy = false")
	}
	if cfg.MasterKeyPath() != keyFile {
		t.Errorf("MasterKeyPath() = %q, want %q", cfg.MasterKeyPath(), keyFile)
	}
	if cfg.MasterKeyInsideDataDir() {
		t.Error("external MasterKeyFile should report MasterKeyInsideDataDir() == false")
	}
	if cfg.SetupToken != "bootstrap-secret-123" {
		t.Errorf("SetupToken = %q, want bootstrap-secret-123", cfg.SetupToken)
	}
	if len(cfg.ProxyAllowedNets) != 2 {
		t.Fatalf("len(ProxyAllowedNets) = %d, want 2", len(cfg.ProxyAllowedNets))
	}

	// 3. 公网监听下允许通过 OCICORE_ALLOW_PRIVATE_PROXY=true 显式覆写；非法布尔值报错。
	t.Setenv("OCICORE_ALLOW_PRIVATE_PROXY", "true")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() explicit AllowPrivateProxy=true failed: %v", err)
	}
	if !cfg.AllowPrivateProxy {
		t.Error("explicit OCICORE_ALLOW_PRIVATE_PROXY=true should override public default")
	}

	t.Setenv("OCICORE_ALLOW_PRIVATE_PROXY", "not-a-bool")
	if _, err := Load(); err == nil {
		t.Error("invalid OCICORE_ALLOW_PRIVATE_PROXY should fail Load()")
	}
}

func TestLoadPrecedenceTTLAndLogKnobs(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	t.Setenv("OCICORE_DATA_DIR", dataDir)
	t.Setenv("OCICORE_ALLOW_PRIVATE_PROXY", "")

	// 1. OCICORE_ 优先于旧版 OCI_TOOLS_；未设 OCICORE_ 时回退读取 OCI_TOOLS_。
	t.Setenv("OCI_TOOLS_ADDR", "127.0.0.1:9001")
	t.Setenv("OCICORE_ADDR", "127.0.0.1:9002")
	t.Setenv("OCI_TOOLS_MASTER_KEY", "deadbeef")
	t.Setenv("OCICORE_MASTER_KEY", "")
	t.Setenv("OCI_TOOLS_LOG_LEVEL", "WARNING")
	t.Setenv("OCICORE_LOG_LEVEL", "")
	t.Setenv("OCICORE_LOG_FORMAT", "JSON")
	t.Setenv("OCICORE_SESSION_TTL", "45m")
	t.Setenv("OCICORE_TRUST_PROXY", "true")
	t.Setenv("OCICORE_NOTIFY_ALLOWED_NETS", "10.10.0.0/16")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9002" {
		t.Errorf("Addr = %q, want 127.0.0.1:9002", cfg.Addr)
	}
	if cfg.MasterKeyHex != "deadbeef" {
		t.Errorf("MasterKeyHex fallback = %q, want deadbeef", cfg.MasterKeyHex)
	}
	if cfg.LogLevel != "warn" {
		t.Errorf("LogLevel = %q, want warn", cfg.LogLevel)
	}
	if cfg.LogFormat != "json" {
		t.Errorf("LogFormat = %q, want json", cfg.LogFormat)
	}
	if cfg.SessionTTL != 45*time.Minute {
		t.Errorf("SessionTTL = %v, want 45m", cfg.SessionTTL)
	}
	if !cfg.TrustProxyHeaders {
		t.Error("TrustProxyHeaders = false, want true")
	}
	if !strings.HasSuffix(cfg.DBPath(), "oci-tools.db") {
		t.Errorf("DBPath() = %q, expected oci-tools.db suffix", cfg.DBPath())
	}

	// 2. SESSION_TTL 短于 1 分钟或格式非法均应拒绝。
	t.Setenv("OCICORE_SESSION_TTL", "30s")
	if _, err := Load(); err == nil {
		t.Error("SESSION_TTL < 1m should fail Load()")
	}
	t.Setenv("OCICORE_SESSION_TTL", "not-a-duration")
	if _, err := Load(); err == nil {
		t.Error("invalid SESSION_TTL should fail Load()")
	}
	t.Setenv("OCICORE_SESSION_TTL", "1h")

	// 3. 非法的 LOG_LEVEL / LOG_FORMAT / NOTIFY_ALLOWED_NETS 应报错。
	t.Setenv("OCICORE_LOG_LEVEL", "trace")
	if _, err := Load(); err == nil {
		t.Error("invalid OCICORE_LOG_LEVEL should fail Load()")
	}
	t.Setenv("OCICORE_LOG_LEVEL", "debug")

	t.Setenv("OCICORE_LOG_FORMAT", "xml")
	if _, err := Load(); err == nil {
		t.Error("invalid OCICORE_LOG_FORMAT should fail Load()")
	}
	t.Setenv("OCICORE_LOG_FORMAT", "text")

	t.Setenv("OCICORE_NOTIFY_ALLOWED_NETS", "999.999.999.999")
	if _, err := Load(); err == nil {
		t.Error("invalid OCICORE_NOTIFY_ALLOWED_NETS should fail Load()")
	}
}
