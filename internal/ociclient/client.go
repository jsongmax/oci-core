package ociclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ocicore/internal/i18n"
)

// maxResponseBytes 限制单次响应的读取上限，避免异常响应耗尽内存。
const maxResponseBytes = 8 << 20 // 8 MiB

// UserAgent 使用真实的产品标识。不伪装成官方 SDK——伪造 UA 既无益于兼容性，
// 也会让异常流量更难被 Oracle 正确归因。
const UserAgent = "OCICore/0.1 (+https://github.com/ocicore)"

// Client 是一个绑定到单个 OCI 账号（租户 + 用户 + 密钥）的 API 客户端。
// 可安全地被多 goroutine 共用。
type Client struct {
	creds  *Credentials
	signer *Signer
	http   *http.Client

	// maxRetries 是瞬时错误的自动重试次数。认证、权限、配额类错误从不重试。
	maxRetries int

	// limiter 是跨账号共享的全局并发闸；tenancySlots 是本租户自己的闸。
	// 两者都可为 nil，表示不限——测试里用得上。
	limiter      *Limiter
	tenancySlots chan struct{}
}

// NewTransport 返回一份带短拨号超时的传输层，供需要自定义 http.Client
// 的调用方复用（例如 ociconn 要挂代理）。
//
// 导出它是因为之前 ociconn 走的是 http.DefaultTransport.Clone()，
// 于是**配了代理的账号反而失去了这层保护**——而代理恰恰是最容易不通的
// 那一环，一挂就要等满 30 秒总超时才报错。
func NewTransport() *http.Transport { return defaultTransport() }

// defaultTransport 是带短拨号超时的传输层。
//
// 默认的 30 秒总超时挡不住"域名能解析但 TCP 连不上"这种情况——OCI 的
// 泛解析会让写错的服务域名照样解析出 IP，请求随后一路挂到总超时。
// 把拨号阶段单独限到 8 秒，配错域名会很快报错而不是让界面卡半分钟。
func defaultTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	t.TLSHandshakeTimeout = 8 * time.Second
	return t
}

// Option 用于定制 Client。
type Option func(*Client)

// WithHTTPClient 替换底层的 http.Client，用于设置代理或自定义超时。
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) { c.http = hc }
}

// WithMaxRetries 设置瞬时错误的重试次数。
func WithMaxRetries(n int) Option {
	return func(c *Client) { c.maxRetries = n }
}

// New 创建一个客户端。凭据会先经过离线校验，尽早暴露配置错误。
func New(creds *Credentials, opts ...Option) (*Client, error) {
	if err := creds.Validate(); err != nil {
		return nil, err
	}
	c := &Client{
		creds:      creds,
		signer:     NewSigner(creds),
		http:       &http.Client{Timeout: 30 * time.Second, Transport: defaultTransport()},
		maxRetries: 2,
		// 默认就带上租户级限流。忘了配全局限流器最多是少一层保护，
		// 而默认不限流会让"同步 + 配额 + 批量同时触发"直接打到 Oracle。
		tenancySlots: make(chan struct{}, DefaultTenancyConcurrency),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

// Region 返回该客户端默认使用的区域。
func (c *Client) Region() string { return c.creds.Region }

// TenancyOCID 返回租户 OCID。
func (c *Client) TenancyOCID() string { return c.creds.TenancyOCID }

// UserOCID 返回 IAM 用户 OCID。
func (c *Client) UserOCID() string { return c.creds.UserOCID }

// Request 描述一次 OCI API 调用。
type Request struct {
	Method  string
	Service Service
	// Path 是版本段之后的路径，必须以 / 开头，例如 "/users/ocid1.user..."。
	Path string
	// Region 覆盖客户端默认区域。留空则用默认值。
	Region string
	// BaseURL 直接指定完整的基础地址（协议 + 主机 + 版本段），用于不遵循
	// {service}.{region} 命名规则的端点——Identity Domains 每个身份域
	// 有自己的 URL，形如 https://idcs-xxxx.identity.oraclecloud.com。
	//
	// 非空时 Service 与 Region 都被忽略。地址会先过一遍 oracleBaseURL 校验：
	// 它来自 ListDomains 的响应，虽然是 Oracle 给的，但仍是流进 URL 的数据，
	// 不该无条件相信（同 region.go 里对区域名的处理）。
	BaseURL string
	Query   url.Values
	// Body 会被序列化为 JSON。为 nil 表示无请求体。
	Body any
	// NoConflictRetry 为 true 时，不在底层对 409 Conflict 做长退避重试，
	// 交由上层（如 netsvc 的冲突重试循环）或调用方自行处理。
	NoConflictRetry bool
}

// Response 携带调用方偶尔需要的响应元数据（分页游标、请求 ID）。
type Response struct {
	StatusCode   int
	OpcRequestID string
	// NextPage 是分页游标，为空表示已到最后一页。
	NextPage string
}

// Do 执行一次 API 调用，并把 JSON 响应体解码到 out（out 为 nil 时丢弃响应体）。
func (c *Client) Do(ctx context.Context, req Request, out any) (*Response, error) {
	var payload []byte
	if req.Body != nil {
		var err error
		payload, err = json.Marshal(req.Body)
		if err != nil {
			return nil, fmt.Errorf("ociclient: 序列化请求体失败: %w", err)
		}
	}

	// 会改动资源的调用带上幂等标识：见 newRetryToken 的说明。
	// 只读调用天生可重发，不需要它。
	var retryToken string
	if methodHasBody(req.Method) {
		retryToken = newRetryToken()
	}

	// 走绝对地址的端点（Identity Domains）不参与区域拼接。
	if req.BaseURL != "" {
		base, err := oracleBaseURL(req.BaseURL)
		if err != nil {
			return nil, err
		}
		target := base + req.Path
		if len(req.Query) > 0 {
			target += "?" + req.Query.Encode()
		}
		return c.doTarget(ctx, req.Method, target, payload, req.NoConflictRetry, retryToken, out)
	}

	region := req.Region
	if region == "" {
		region = c.creds.Region
	}

	// 在拼 URL 之前就把区域挡住。
	//
	// 区域名会被拼进主机名，NormalizeRegion 已经用字符集把注入挡在外面了
	// （见 region.go 的说明与 TestNormalizeRegionRejectsHostInjection）。
	// 但它对非法输入返回的是空串，于是这里会拼出 https://iaas..oraclecloud.com
	// 照常发出去——安全上无害（空 DNS 标签解析不了），可报错是一句莫名其妙的
	// DNS 失败，排障时要绕好大一圈才找得回是区域填错了。
	//
	// 在 sink 前显式判一次：既给出能看懂的错误，也让"主机名不受输入控制"
	// 这个性质在代码里直接可见，而不是只存在于另一个文件的正则里。
	if NormalizeRegion(region) == "" {
		return nil, i18n.Err("oci.region_invalid", region)
	}

	target := Endpoint(req.Service, region) + "/" + req.Service.Version + req.Path
	if len(req.Query) > 0 {
		target += "?" + req.Query.Encode()
	}
	return c.doTarget(ctx, req.Method, target, payload, req.NoConflictRetry, retryToken, out)
}

// newRetryToken 生成一次逻辑调用的幂等标识（OCI 的 opc-retry-token）。
//
// doTarget 会对瞬时错误自动重发，而 POST/PUT/PATCH 不是幂等的：
// 请求实际到达并成功、响应却在网络上丢了时，原样重发就会把操作再执行
// 一次——对 LaunchInstance 来说就是第二台实例，对 CreatePublicIP 来说
// 就是第二个预留 IP。守候任务在"轮次之间"用标签查重兜住了这个风险，
// 但客户端内部的自动重试发生在同一轮之内，查重根本看不到它。
//
// 同一次 Do 里的各次尝试共用同一个 token，OCI 只执行一次；下一次 Do
// 是新的逻辑调用，必须换 token。16 字节随机数 hex 编码，32 字符，
// 在 OCI 要求的 1–64 字符内。token 不参与签名——OCI 只要求它出现在
// 请求头里。
func newRetryToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 随机源不可用时退回时间戳：总比静默发出无 token 的重试强。
		return fmt.Sprintf("ocicore-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// doTarget 对一个已经拼好的完整地址执行请求，带重试与退避。
//
// retryToken 为空表示本次调用不需要幂等标识（只读调用）；非空时同一
// 次逻辑调用的每次尝试都带同一个 token，见 newRetryToken。
func (c *Client) doTarget(ctx context.Context, method, target string, payload []byte, noConflictRetry bool, retryToken string, out any) (*Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.attempt(ctx, method, target, payload, retryToken, out)
		if err == nil {
			return resp, nil
		}
		// 认证、权限、配额类错误重试多少次都是一样的结果，立刻返回。
		if attempt >= c.maxRetries || !IsRetryable(err) {
			return nil, err
		}
		if noConflictRetry {
			if apiErr, ok := AsAPIError(err); ok && apiErr.Class == ClassConflict {
				return nil, err
			}
		}
		// 退避期间必须尊重 context：用户关掉页面时应立刻停止。
		wait := backoffFor(err, attempt)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// oracleBaseURL 校验并归一化一个绝对端点地址。
//
// 地址来自 ListDomains 的响应。虽然那是 Oracle 自己返回的，但它仍是一段
// 流进 URL 的数据，而流进去之后我们会**带着签名**向它发请求。不校验的话，
// 一个被污染的响应就能把带签名的请求引到别处去——这跟 region.go 里防的
// 是同一类事，只是入口换成了响应体而不是用户输入。
func oracleBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("ociclient: 端点地址无法解析: %w", err)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("ociclient: 端点必须是 https: %q", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("ociclient: 端点地址含非预期成分: %q", raw)
	}
	host := strings.ToLower(u.Hostname())
	if !isOracleHost(host) {
		return "", fmt.Errorf("ociclient: 端点不在 Oracle 域内: %q", host)
	}
	// 去掉末尾斜杠，调用方的 Path 一律以 / 开头。
	return u.Scheme + "://" + u.Host + strings.TrimSuffix(u.Path, "/"), nil
}

// oracleHostSuffixes 是允许的端点域名后缀。
//
// 身份域的地址形如 idcs-xxxx.identity.oraclecloud.com，与常规服务端点
// 不是一个命名空间，所以单独列。
var oracleHostSuffixes = []string{
	".oraclecloud.com",
	".oraclegovcloud.com",
	".oraclegovcloud.uk",
	".oracle.com",
}

func isOracleHost(host string) bool {
	for _, suffix := range oracleHostSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// attempt 执行单次请求。每次尝试都重新构造并签名——Date 头必须是新鲜的，
// 陈旧超过 5 分钟的签名会被 OCI 直接拒绝。
func (c *Client) attempt(ctx context.Context, method, target string, payload []byte, retryToken string, out any) (*Response, error) {
	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("ociclient: 构造请求失败: %w", err)
	}
	httpReq.Header.Set("User-Agent", UserAgent)
	httpReq.Header.Set("Accept", "application/json")
	if retryToken != "" {
		httpReq.Header.Set("Opc-Retry-Token", retryToken)
	}

	if err := c.signer.Sign(httpReq, payload); err != nil {
		return nil, err
	}

	release, err := c.acquireSlots(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		// 网络层失败没有 HTTP 状态码，归为瞬时错误交给重试逻辑。
		return nil, &APIError{
			StatusCode: 0,
			Code:       "NetworkError",
			Message:    err.Error(),
			Class:      ClassTransient,
			Method:     method,
			URL:        target,
		}
	}
	defer httpResp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(httpResp.Body, maxResponseBytes))
	if err != nil {
		return nil, &APIError{
			StatusCode: httpResp.StatusCode,
			Code:       "ReadBodyFailed",
			Message:    err.Error(),
			Class:      ClassTransient,
			Method:     method,
			URL:        target,
		}
	}

	resp := &Response{
		StatusCode:   httpResp.StatusCode,
		OpcRequestID: httpResp.Header.Get("opc-request-id"),
		NextPage:     httpResp.Header.Get("opc-next-page"),
	}

	if httpResp.StatusCode >= 400 {
		return nil, newAPIError(httpResp, body, method, target)
	}

	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return nil, fmt.Errorf("ociclient: 解析响应失败 (%s): %w", target, err)
		}
	}
	return resp, nil
}

// newAPIError 把错误响应解析成 APIError。OCI 的错误体格式是 {"code":…,"message":…}，
// 但网关层的错误未必遵守，因此解析失败时保留原始文本。
func newAPIError(httpResp *http.Response, body []byte, method, target string) *APIError {
	var parsed struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &parsed)

	message := parsed.Message
	if message == "" {
		message = strings.TrimSpace(string(body))
		if message == "" {
			message = httpResp.Status
		}
	}

	return &APIError{
		StatusCode:   httpResp.StatusCode,
		Code:         parsed.Code,
		Message:      message,
		OpcRequestID: httpResp.Header.Get("opc-request-id"),
		Class:        Classify(httpResp.StatusCode, parsed.Code, message),
		RetryAfter:   parseRetryAfter(httpResp.Header.Get("Retry-After")),
		Method:       method,
		URL:          target,
	}
}

// parseRetryAfter 解析 Retry-After 头，支持秒数与 HTTP 日期两种格式。
func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// backoffFor 计算第 attempt 次重试前的等待时长：以分类的最小退避为基线，逐次翻倍。
//
// 抖动留到 P3 的任务引擎里做——那里有多账号并发，需要打散唤醒时刻；
// P0 的调用都是用户点击触发的单次请求，不存在惊群。
func backoffFor(err error, attempt int) time.Duration {
	base := 2 * time.Second
	if apiErr, ok := AsAPIError(err); ok {
		if b := apiErr.Backoff(); b > 0 {
			base = b
		}
	}
	wait := base << attempt
	if max := 2 * time.Minute; wait > max {
		wait = max
	}
	return wait
}

// listPages 反复调用同一个接口直到分页结束，把每页结果追加进 collect。
//
// limit 是安全上限：OCI 的游标出错时可能永远返回 next page，不设上限会无限循环。
func listPages(ctx context.Context, c *Client, req Request, limit int, collect func(page []byte) error) error {
	if req.Query == nil {
		req.Query = url.Values{}
	}
	for i := 0; i < limit; i++ {
		var raw json.RawMessage
		resp, err := c.Do(ctx, req, &raw)
		if err != nil {
			return err
		}
		if err := collect(raw); err != nil {
			return err
		}
		if resp.NextPage == "" {
			return nil
		}
		req.Query.Set("page", resp.NextPage)
	}
	return i18n.Err("oci.too_many_pages", limit, req.Path)
}
