// Package config 集中处理运行期配置。全部通过环境变量注入，不引入配置文件格式。
package config

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Config 是服务的完整配置。
type Config struct {
	// Addr 是监听地址。默认只听回环——这个面板持有所有租户的控制权，
	// 直接暴露公网风险过高。需要外部访问时应由用户显式配置，并自行套 TLS。
	Addr string

	// StaticDir 指向一个前端产物目录。非空时优先于嵌入的资源，
	// 便于前端开发期用真实后端调试而不必每次重新编译 Go。
	StaticDir string

	// DataDir 存放 SQLite 数据库与（未单独分离时的）主密钥文件。
	DataDir string

	// MasterKeyHex 从环境变量直接注入主密钥（十六进制）。
	// 留空则退回到 MasterKeyFile 或 DataDir 下的密钥文件，文件不存在时自动生成。
	MasterKeyHex string

	// MasterKeyFile 指定独立于 DataDir 的主密钥文件路径（OCICORE_MASTER_KEY_FILE），
	// 便于将主密钥放在数据库卷之外的受限挂载点。
	MasterKeyFile string

	// SetupToken 是首次初始化引导令牌（OCICORE_SETUP_TOKEN）。
	// 非空或监听非回环地址时，完成首次设置必须一并提交该令牌。
	SetupToken string

	// SessionTTL 是会话有效期，每次请求滑动续期。
	SessionTTL time.Duration

	// TrustProxyHeaders 决定是否采信 X-Forwarded-For / X-Forwarded-Proto。
	// 只有确实部署在反向代理之后才应开启，否则客户端可以伪造来源 IP 绕过登录限流。
	TrustProxyHeaders bool

	// NotifyAllowedNets 是通知 webhook / SMTP 额外允许访问的网段。
	// 默认禁止通知请求访问回环、内网与链路本地地址，确需推到内网服务时在这里显式放行。
	NotifyAllowedNets []netip.Prefix

	// AllowPrivateProxy 决定代理池拨号是否允许连接回环、RFC1918 私网与 CGNAT 地址。
	// 未显式配置 OCICORE_ALLOW_PRIVATE_PROXY 时：仅监听回环时默认为 true（兼容本机 Clash/v2ray），
	// 监听公网/非回环时默认为 false（防面板会话借代理池探测宿主机内网）。
	AllowPrivateProxy bool

	// ProxyAllowedNets 在 AllowPrivateProxy 为 false 时显式放行指定的内网代理网段。
	ProxyAllowedNets []netip.Prefix

	// LogLevel 控制全局结构化日志级别（debug / info / warn / error），默认 info。
	LogLevel string

	// LogFormat 控制全局结构化日志格式（text / json），默认 text。
	LogFormat string
}

// DBPath 返回数据库文件路径。
//
// 文件名保留改名前的 oci-tools.db：里面存着所有账号的加密私钥，
// 主密钥在同一个目录下。改文件名的收益只是好看，代价是任何一次
// 迁移出错都可能让人打不开自己的账号。
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "oci-tools.db") }

// MasterKeyPath 返回主密钥文件路径。优先采用显式配置的 MasterKeyFile。
func (c Config) MasterKeyPath() string {
	if p := strings.TrimSpace(c.MasterKeyFile); p != "" {
		return p
	}
	return filepath.Join(c.DataDir, "master.key")
}

// MasterKeyInsideDataDir 报告主密钥文件是否落在 DataDir 目录（或其子目录）之内。
func (c Config) MasterKeyInsideDataDir() bool {
	if strings.TrimSpace(c.DataDir) == "" {
		return false
	}
	dataDir := filepath.Clean(c.DataDir)
	keyPath := filepath.Clean(c.MasterKeyPath())
	if runtime.GOOS == "windows" {
		dataDir = strings.ToLower(dataDir)
		keyPath = strings.ToLower(keyPath)
	}
	rel, err := filepath.Rel(dataDir, keyPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// legacyPrefix 是最初那版（oci-tools）的环境变量前缀。
//
// 中间还叫过一阵 OCIPerch，但那个名字只活了一个提交、没有任何部署，
// 所以不为它保留兼容——多留一个前缀就多一份要一直维护的历史包袱。
//
// 继续识别它，是因为已经部署的实例大多把 OCI_TOOLS_MASTER_KEY 写进了
// systemd unit 或 docker-compose。改名不该让别人的服务在下次重启时
// 突然读不到主密钥——那等于所有已保存的 OCI 私钥都解不开了。
const legacyPrefix = "OCI_TOOLS_"

// lookupEnv 依次尝试新前缀与旧前缀，返回第一个非空值。
func lookupEnv(name string) string {
	if v := strings.TrimSpace(os.Getenv(envPrefix + name)); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(legacyPrefix + name))
}

// envPrefix 是当前的环境变量前缀。
const envPrefix = "OCICORE_"

// Load 从环境变量读取配置并填充默认值。
func Load() (Config, error) {
	cfg := Config{
		// 端口与前端开发服务器的代理目标保持一致（见 web/vite.config.ts）。
		Addr:              orDefault(lookupEnv("ADDR"), "127.0.0.1:8080"),
		DataDir:           orDefault(lookupEnv("DATA_DIR"), "./data"),
		MasterKeyHex:      lookupEnv("MASTER_KEY"),
		MasterKeyFile:     lookupEnv("MASTER_KEY_FILE"),
		SetupToken:        lookupEnv("SETUP_TOKEN"),
		StaticDir:         lookupEnv("STATIC_DIR"),
		SessionTTL:        12 * time.Hour,
		TrustProxyHeaders: parseBool(lookupEnv("TRUST_PROXY")),
		LogLevel:          "info",
		LogFormat:         "text",
	}

	if v := lookupEnv("LOG_LEVEL"); v != "" {
		lvl, err := parseLogLevel(v)
		if err != nil {
			return cfg, fmt.Errorf("config: %sLOG_LEVEL %w", envPrefix, err)
		}
		cfg.LogLevel = lvl
	}
	if v := lookupEnv("LOG_FORMAT"); v != "" {
		fmtName, err := parseLogFormat(v)
		if err != nil {
			return cfg, fmt.Errorf("config: %sLOG_FORMAT %w", envPrefix, err)
		}
		cfg.LogFormat = fmtName
	}
	cfg.AllowPrivateProxy = !cfg.ListensPublicly()
	if v := lookupEnv("ALLOW_PRIVATE_PROXY"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return cfg, fmt.Errorf("config: %sALLOW_PRIVATE_PROXY 格式无效 (%q): %w", envPrefix, v, err)
		}
		cfg.AllowPrivateProxy = b
	}

	if v := lookupEnv("SESSION_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return cfg, fmt.Errorf("config: %sSESSION_TTL 格式无效 (%q): %w", envPrefix, v, err)
		}
		if d < time.Minute {
			return cfg, fmt.Errorf("config: %sSESSION_TTL 不能短于 1 分钟", envPrefix)
		}
		cfg.SessionTTL = d
	}

	if v := lookupEnv("NOTIFY_ALLOWED_NETS"); v != "" {
		nets, err := parseAllowedNets(v)
		if err != nil {
			return cfg, fmt.Errorf("config: %sNOTIFY_ALLOWED_NETS 无效: %w", envPrefix, err)
		}
		cfg.NotifyAllowedNets = nets
	}

	if v := lookupEnv("PROXY_ALLOWED_NETS"); v != "" {
		nets, err := parseAllowedNets(v)
		if err != nil {
			return cfg, fmt.Errorf("config: %sPROXY_ALLOWED_NETS 无效: %w", envPrefix, err)
		}
		cfg.ProxyAllowedNets = nets
	}

	abs, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return cfg, fmt.Errorf("config: 解析数据目录失败: %w", err)
	}
	cfg.DataDir = abs

	if cfg.MasterKeyFile != "" {
		keyAbs, err := filepath.Abs(cfg.MasterKeyFile)
		if err != nil {
			return cfg, fmt.Errorf("config: 解析主密钥路径失败: %w", err)
		}
		cfg.MasterKeyFile = keyAbs
	}

	return cfg, nil
}

// ListensPublicly 报告监听地址是否会接受来自外部网络的连接，
// 用于在启动日志、首次设置引导令牌及代理默认出网策略里判断暴露面。
// Addr 留空（例如单元测试直接构造零值 Config{}）时按默认回环处理，
// 而显式传入 ":8080"、"0.0.0.0:8080"、"[::]:8080" 等通配监听则视为公网可达。
func (c Config) ListensPublicly() bool {
	addr := strings.TrimSpace(c.Addr)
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

func parseBool(v string) bool {
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	return err == nil && b
}

func orDefault(v, fallback string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return fallback
}

func parseLogLevel(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "debug":
		return "debug", nil
	case "info":
		return "info", nil
	case "warn", "warning":
		return "warn", nil
	case "error":
		return "error", nil
	default:
		return "", fmt.Errorf("无效 (%q)，仅支持 debug/info/warn/error", v)
	}
}

func parseLogFormat(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "text":
		return "text", nil
	case "json":
		return "json", nil
	default:
		return "", fmt.Errorf("无效 (%q)，仅支持 text/json", v)
	}
}

// parseAllowedNets 解析逗号分隔的网段或单个 IP，例如 "10.0.0.0/8,192.168.1.5"。
func parseAllowedNets(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			p, err := netip.ParsePrefix(part)
			if err != nil {
				return nil, fmt.Errorf("网段 %q 无效: %w", part, err)
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("地址 %q 无效: %w", part, err)
		}
		out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
	}
	return out, nil
}
