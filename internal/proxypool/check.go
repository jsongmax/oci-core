package proxypool

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/netguard"
	"ocicore/internal/ociclient"
)

// 检测结果状态。
const (
	StatusOK      = "ok"
	StatusFail    = "fail"
	StatusUnknown = "unknown"
)

// DefaultCheckTimeout 是单次检测的上限。
//
// 取 10 秒：代理本身就是最容易不通的一环，等太久没有意义——
// 一条要 10 秒才握上手的代理，拿来跑 OCI 调用也是灾难。
const DefaultCheckTimeout = 10 * time.Second

// CheckResult 是一次存活检测的结果。
type CheckResult struct {
	Status    string    `json:"status"`
	LatencyMs int64     `json:"latencyMs"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
	// Region 是这次检测实际打的区域，排障时要看——
	// 同一条代理连东京和连阿什本的延迟能差好几倍。
	Region string `json:"region"`
}

// CheckerOption 定制代理检测器的出网安全策略。
type CheckerOption func(*Checker)

// WithProxyGuard 显式指定代理拨号是否允许连接私网/回环地址以及额外放行网段。
// 无论 allowPrivate 为何值，云元数据（169.254.0.0/16、fe80::/10）、未指定地址（0.0.0.0/8、::）与组播/广播始终被拦截。
func WithProxyGuard(allowPrivate bool, allowed []*net.IPNet) CheckerOption {
	return func(c *Checker) {
		c.SetProxyGuard(allowPrivate, allowed)
	}
}

// Checker 执行存活检测。
type Checker struct {
	Timeout time.Duration

	guardSet     bool
	allowPrivate bool
	allowedNets  []*net.IPNet
}

// NewChecker 构造检测器。未显式传入 WithProxyGuard 时自动遵循 OCICORE_ALLOW_PRIVATE_PROXY 与 OCICORE_PROXY_ALLOWED_NETS。
func NewChecker(timeout time.Duration, opts ...CheckerOption) *Checker {
	if timeout <= 0 {
		timeout = DefaultCheckTimeout
	}
	c := &Checker{Timeout: timeout}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// SetProxyGuard 更新检测器的代理拨号网段守卫配置。
func (c *Checker) SetProxyGuard(allowPrivate bool, allowed []*net.IPNet) {
	c.guardSet = true
	c.allowPrivate = allowPrivate
	c.allowedNets = allowed
}

func (c *Checker) resolveGuard() (bool, []*net.IPNet) {
	if c != nil && c.guardSet {
		return c.allowPrivate, c.allowedNets
	}
	return ociclient.DefaultProxyGuard()
}

// Check 通过代理访问 OCI 的端点，确认这条路真的能走通。
//
// 为什么打 OCI 而不是 ipify 之类的回显服务：
//
//   - 测的是**真正要走的那条路**。有些代理能上网但到不了 OCI，
//     打第三方全绿、真用起来全废。
//   - 不把代理列表送给任何第三方。这个面板的原则是数据留在本地、
//     不向第三方上报，检测功能没有理由破这个例。
//   - 不需要凭据、不消耗配额、不产生费用——这是个未认证请求，
//     Oracle 返回 401/404 都算通，我们要的只是"HTTP 响应回来了"。
//
// region 决定打哪个端点，应当传该代理所绑账号的 home region：
// 一条美国代理连东京 OCI 和连阿什本 OCI 的延迟差好几倍，
// 固定测一个端点给出的数字是误导。
func (c *Checker) Check(ctx context.Context, proxyURL, region string) CheckResult {
	res := CheckResult{Status: StatusFail, CheckedAt: time.Now(), Region: region}

	u, err := url.Parse(proxyURL)
	if err != nil || u.Host == "" {
		errMsg := "missing host"
		if err != nil {
			errMsg = err.Error()
		}
		res.Error = i18n.M("proxy.addr_invalid", errMsg)
		return res
	}

	target := ociclient.Endpoint(ociclient.ServiceCore, region)
	if target == "" || strings.Contains(target, "..") {
		res.Error = i18n.M("proxy.region_invalid", region)
		return res
	}

	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultCheckTimeout
	}
	allowPrivate, allowedNets := c.resolveGuard()
	transport := &http.Transport{
		Proxy:               http.ProxyURL(u),
		DialContext:         ociclient.NewGuardedProxyDialContext(timeout, allowPrivate, allowedNets),
		TLSHandshakeTimeout: timeout,
		// 检测是一次性的，别在连接池里留下东西。
		DisableKeepAlives: true,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
		// 不跟随跳转：我们只关心第一个响应回来没有。
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("User-Agent", ociclient.UserAgent)

	start := time.Now()
	resp, err := client.Do(req)
	res.LatencyMs = time.Since(start).Milliseconds()

	if err != nil {
		res.Error = describeErr(err)
		return res
	}
	defer resp.Body.Close()

	// 407 说明代理自身鉴权未过；无 opc-request-id 的 5xx 说明是代理网关（如 Squid/Nginx）
	// 报错而根本没有到达 Oracle 服务端，两者都必须判为失败而非可用。
	if resp.StatusCode == http.StatusProxyAuthRequired {
		res.Error = i18n.M("proxy.auth_failed")
		return res
	}
	if resp.StatusCode >= 500 && strings.TrimSpace(resp.Header.Get("opc-request-id")) == "" {
		res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return res
	}

	// Oracle 返回 401 或 404（或带 opc-request-id 的响应）证明请求确实抵达了 OCI 端点。
	res.Status = StatusOK
	return res
}

// describeErr 把网络错误翻成能直接显示的一句话。
//
// 原始错误长这样：
//
//	Head "https://iaas.ap-tokyo-1.oraclecloud.com": proxyconnect tcp:
//	dial tcp 1.2.3.4:8080: i/o timeout
//
// 直接贴进界面没人看得懂，而这几种失败的处理方式完全不同：
// 代理本身连不上要换代理，认证失败要改密码，到不了 OCI 说明这条代理
// 出口被墙——不区分开，用户只能挨个试。
func describeErr(err error) string {
	origErr := err
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		err = uerr.Err
	}
	msg := err.Error()
	// 保留原始完整文本以识别 "Head ...: proxyconnect" 等上下文提示，但在回显兜底时只用脱敏后的短消息。
	fullLow := strings.ToLower(origErr.Error())
	low := strings.ToLower(msg)

	switch {
	case errors.Is(origErr, netguard.ErrEgressBlocked):
		return i18n.M("proxy.egress_blocked")
	case errors.Is(origErr, context.DeadlineExceeded),
		strings.Contains(fullLow, "timeout"),
		strings.Contains(fullLow, "deadline exceeded"):
		if strings.Contains(fullLow, "proxyconnect") {
			return i18n.M("proxy.connect_timeout")
		}
		return i18n.M("proxy.oci_timeout")
	case strings.Contains(fullLow, "proxy authentication required"), strings.Contains(origErr.Error(), "407"):
		return i18n.M("proxy.auth_failed")
	// "connection refused" 是 Unix 的措辞，Windows 说的是 "actively refused"。
	// 部署目标虽是 Linux，但不少人在 Windows 上本地跑，两种都认。
	case strings.Contains(fullLow, "connection refused"),
		strings.Contains(fullLow, "actively refused"):
		return i18n.M("proxy.refused")
	case strings.Contains(fullLow, "no such host"):
		return i18n.M("proxy.dns")
	// 连上了却收到非 HTTP 字节流或立刻断开（含代理连到了非 HTTP 端口时的原始 banner 行），
	// 一律归为握手/协议异常，绝不把对端原始响应行原样回显出去。
	case strings.Contains(fullLow, "unexpected eof"),
		strings.Contains(fullLow, "malformed http"),
		strings.Contains(fullLow, "malformed mime header"),
		strings.Contains(fullLow, "transport connection broken"),
		strings.Contains(fullLow, "invalid header field"),
		strings.Contains(fullLow, "unsolicited response"):
		return i18n.M("proxy.handshake")
	case strings.Contains(low, "socks"):
		return i18n.M("proxy.socks", scrubRawResponseLine(msg))
	}
	// 认不出来时保留排障线索，但剥离可能夹带的 URL、引号包裹的原始响应行及控制字符。
	return scrubRawResponseLine(msg)
}

// scrubRawResponseLine 清理未识别网络错误中的 URL（防凭据泄露）、引号包裹的对端原始响应行与多行控制字符。
func scrubRawResponseLine(msg string) string {
	if idx := strings.IndexAny(msg, "\r\n"); idx >= 0 {
		msg = msg[:idx]
	}
	// 剥离双引号包裹的原始字节回显（例如 net/http / bufio 用 %q 打印的非预期对端 banner）。
	var b strings.Builder
	b.Grow(len(msg))
	inQuote := false
	escaped := false
	for i := 0; i < len(msg); i++ {
		ch := msg[i]
		if inQuote {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inQuote = false
				b.WriteString("[redacted]")
			}
			continue
		}
		if ch == '"' {
			inQuote = true
			continue
		}
		if ch < 0x20 || ch == 0x7f {
			continue
		}
		b.WriteByte(ch)
	}
	if inQuote {
		b.WriteString("[redacted]")
	}
	cleaned := b.String()

	// 剥离任何 http:// 或 https:// 地址片段。
	for _, scheme := range []string{"http://", "https://", "socks5://", "socks5h://"} {
		for {
			low := strings.ToLower(cleaned)
			idx := strings.Index(low, scheme)
			if idx < 0 {
				break
			}
			end := idx + len(scheme)
			for end < len(cleaned) && cleaned[end] > ' ' {
				end++
			}
			cleaned = cleaned[:idx] + "[redacted-url]" + cleaned[end:]
		}
	}

	runes := []rune(strings.TrimSpace(cleaned))
	if len(runes) > 160 {
		return string(runes[:160]) + "…"
	}
	return string(runes)
}

// DuplicateOf 在已有绑定里找出与 proxyID 冲突的账号。
//
// 共用出口比不用代理更糟：两个账号配同一条代理，等于主动把它们绑在
// 一个 IP 上，凭空制造一个本来不存在的关联信号——而这正是这个功能
// 想避免的事。所以重复绑定是硬性拒绝，不是提示。
//
// bindings 是 accountID -> proxyID 的现有映射。
func DuplicateOf(bindings map[string]string, proxyID, exceptAccountID string) []string {
	if proxyID == "" {
		return nil
	}
	var hit []string
	for accID, pid := range bindings {
		if pid == proxyID && accID != exceptAccountID {
			hit = append(hit, accID)
		}
	}
	return hit
}

// ErrDuplicateBinding 表示这条代理已经绑给别的账号了。
var ErrDuplicateBinding = i18n.Err("proxy.dup_binding")
