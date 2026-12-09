// Package notify 把系统事件推送到用户配置的渠道。
//
// 设计取向：发送失败绝不影响主流程。通知是旁路，一个 Telegram token 过期
// 不该让实例关不了机。所有错误都记录在渠道行上，用户在通知页能看到。
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"ocicore/internal/i18n"
	"ocicore/internal/store"
)

// 事件类型。与设计规格里的"事件订阅矩阵"一一对应。
const (
	EventInstanceAnomaly = "instance.anomaly" // 实例状态异常变化（尚未推送，见 EventDefs）
	EventAccountAuthFail = "account.auth"     // 账号认证失败
	EventQuotaNearLimit  = "quota.limit"      // 配额接近上限（尚未推送，见 EventDefs）
	EventDiskNearFull    = "disk.full"        // 引导卷空间告警（尚未推送，见 EventDefs）
	EventInstanceCreated = "instance.created" // 实例创建完成
	EventDangerOperation = "danger.operation" // 危险操作已执行
	EventHuntSucceeded   = "hunt.succeeded"   // 守候任务抢到了实例
	EventHuntStopped     = "hunt.stopped"     // 守候任务停止（失败/到期/配额满）
	EventCapacityChanged = "capacity.changed" // 容量监控项的状态发生变化
)

// EventDef 描述一个可订阅的事件。
type EventDef struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// EventDefs 返回全部可订阅事件，供前端渲染订阅矩阵。
//
// 只列真正有地方推送的事件。EventInstanceAnomaly、EventQuotaNearLimit、
// EventDiskNearFull 还没有任何触发点，列出来用户能订阅却永远收不到，
// 所以先不放进清单；实现推送后再加回来。已存进渠道的这几项订阅保持不动，
// 加回来之后自动生效。
func EventDefs() []EventDef {
	return []EventDef{
		{EventAccountAuthFail, i18n.M("notify.ev.auth_fail"), i18n.M("notify.ev.auth_fail.desc")},
		{EventInstanceCreated, i18n.M("notify.ev.created"), i18n.M("notify.ev.created.desc")},
		{EventDangerOperation, i18n.M("notify.ev.danger"), i18n.M("notify.ev.danger.desc")},
		{EventHuntSucceeded, i18n.M("notify.ev.hunt_ok"), i18n.M("notify.ev.hunt_ok.desc")},
		{EventHuntStopped, i18n.M("notify.ev.hunt_stop"), i18n.M("notify.ev.hunt_stop.desc")},
		{EventCapacityChanged, i18n.M("notify.ev.capacity"), i18n.M("notify.ev.capacity.desc")},
	}
}

// 支持的渠道类型。
const (
	KindTelegram = "telegram"
	KindWeCom    = "wecom"
	KindDingTalk = "dingtalk"
	KindEmail    = "email"
	KindWebhook  = "webhook"
)

// KindDef 描述一种渠道及其所需的配置字段。
type KindDef struct {
	Kind   string     `json:"kind"`
	Label  string     `json:"label"`
	Fields []FieldDef `json:"fields"`
}

// FieldDef 是渠道配置表单的一个字段。
type FieldDef struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Required bool   `json:"required"`
	Secret   bool   `json:"secret"`
	Hint     string `json:"hint,omitempty"`
	// Options 非空时，该字段是下拉选择，值只能取其中之一。
	Options []FieldOption `json:"options,omitempty"`
}

// FieldOption 是下拉字段的一个选项。
type FieldOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// KindDefs 返回全部渠道类型定义，供前端动态渲染配置表单。
func KindDefs() []KindDef {
	return []KindDef{
		{Kind: KindTelegram, Label: "Telegram", Fields: []FieldDef{
			{Key: "token", Label: "Bot Token", Required: true, Secret: true,
				Hint: i18n.M("notify.hint.botfather")},
			{Key: "chatId", Label: "Chat ID", Required: true,
				Hint: i18n.M("notify.hint.userinfobot")},
		}},
		{Kind: KindWeCom, Label: i18n.M("notify.kind.wecom"), Fields: []FieldDef{
			{Key: "webhook", Label: i18n.M("notify.f.group_webhook"), Required: true, Secret: true},
		}},
		{Kind: KindDingTalk, Label: i18n.M("notify.kind.dingtalk"), Fields: []FieldDef{
			{Key: "webhook", Label: i18n.M("notify.f.group_webhook"), Required: true, Secret: true},
			{Key: "secret", Label: i18n.M("notify.f.sign_secret"), Secret: true, Hint: i18n.M("notify.hint.sign_secret")},
		}},
		{Kind: KindEmail, Label: i18n.M("notify.kind.email"), Fields: []FieldDef{
			{Key: "host", Label: i18n.M("notify.f.smtp_host"), Required: true},
			{Key: "port", Label: i18n.M("notify.f.port"), Required: true, Hint: i18n.M("notify.hint.port")},
			{Key: "security", Label: i18n.M("notify.f.security"), Options: []FieldOption{
				{Value: SecurityAuto, Label: i18n.M("notify.opt.auto")},
				{Value: SecuritySSL, Label: i18n.M("notify.opt.ssl")},
				{Value: SecurityStartTLS, Label: i18n.M("notify.opt.starttls")},
			}},
			{Key: "username", Label: i18n.M("notify.f.username"), Required: true},
			{Key: "password", Label: i18n.M("notify.f.password"), Required: true, Secret: true},
			{Key: "from", Label: i18n.M("notify.f.from"), Required: true},
			{Key: "to", Label: i18n.M("notify.f.to"), Required: true, Hint: i18n.M("notify.hint.to")},
		}},
		{Kind: KindWebhook, Label: i18n.M("notify.kind.webhook"), Fields: []FieldDef{
			{Key: "url", Label: "URL", Required: true, Secret: true},
			{Key: "method", Label: i18n.M("notify.f.method"), Hint: i18n.M("notify.hint.method")},
		}},
	}
}

// Message 是一条待发送的通知。
type Message struct {
	Event string
	Title string
	Body  string
	// Fields 是附加的键值信息，各渠道按自己的格式渲染。
	Fields map[string]string
}

// sendTimeout 是单次发送的超时。通知是旁路，不值得为它长时间挂着。
const (
	sendTimeout          = 15 * time.Second
	asyncWorkerCount     = 4
	asyncQueueSize       = 128
	defaultRetryBackoff  = 200 * time.Millisecond
	shutdownDrainTimeout = 5 * time.Second
)

type dispatchJob struct {
	ch  store.Channel
	msg Message
}

// Dispatcher 把消息分发到所有订阅了该事件的渠道。
type Dispatcher struct {
	st          *store.Store
	client      *http.Client
	mailControl func(string, string, syscall.RawConn) error
	// now 供测试注入确定性时钟（例如校验钉钉加签时间戳），为空时取 time.Now。
	now func() time.Time
	// retryBackoff 为瞬时网络或 5xx 错误重试前的退避时长；<=0 时取 defaultRetryBackoff。
	retryBackoff time.Duration

	mu             sync.Mutex
	workersStarted bool
	closed         bool
	queue          chan dispatchJob
	stopCtx        context.Context
	stopCancel     context.CancelFunc
	workerWG       sync.WaitGroup
	pending        int
	idleCh         chan struct{}
}

func (d *Dispatcher) dialControl() func(string, string, syscall.RawConn) error {
	if d != nil && d.mailControl != nil {
		return d.mailControl
	}
	return newStrictDialControl(nil)
}

func (d *Dispatcher) nowTime() time.Time {
	if d != nil && d.now != nil {
		return d.now()
	}
	return time.Now()
}

// Option 调整分发器的行为。
type Option func(*dispatcherOptions)

type dispatcherOptions struct {
	allowedNets []netip.Prefix
}

// WithAllowedNets 放行默认禁止的内网目的地，见 egress.go。
func WithAllowedNets(nets []netip.Prefix) Option {
	return func(o *dispatcherOptions) { o.allowedNets = append(o.allowedNets, nets...) }
}

// NewDispatcher 创建分发器。HTTP 类渠道默认不能访问回环、内网与链路本地地址。
func NewDispatcher(st *store.Store, opts ...Option) *Dispatcher {
	var o dispatcherOptions
	for _, opt := range opts {
		opt(&o)
	}
	return &Dispatcher{
		st:          st,
		client:      newHTTPClient(o.allowedNets),
		mailControl: newStrictDialControl(o.allowedNets),
	}
}

// Dispatch 把消息异步投递到有界工作池，推送给所有启用且订阅了该事件的渠道。
//
// 不阻塞调用方、不返回错误：调用方是业务主流程（如 SyncAll、容量巡检或危险操作审计），
// 慢 Webhook 或 SMTP 超时绝不能拖住主链路。瞬时网络或 5xx 错误会自动做一次短退避重试，
// 最终发送结果记录在渠道行上；测试或优雅关停可调用 Flush / Close 等待队列排空。
func (d *Dispatcher) Dispatch(ctx context.Context, msg Message) {
	if d == nil || d.st == nil {
		return
	}
	listCtx, listCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	channels, err := d.st.ListChannels(listCtx)
	listCancel()
	if err != nil {
		slog.Warn("读取通知渠道失败", "err", err)
		return
	}

	var matched []store.Channel
	for i := range channels {
		ch := channels[i]
		if ch.Enabled && subscribes(ch.Events, msg.Event) {
			matched = append(matched, ch)
		}
	}
	if len(matched) == 0 {
		return
	}

	// 拷贝附加字段字典，防止调用方在异步投递返回后并发修改原 map。
	if len(msg.Fields) > 0 {
		cp := make(map[string]string, len(msg.Fields))
		for k, v := range msg.Fields {
			cp[k] = v
		}
		msg.Fields = cp
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.ensureWorkersLocked()

	for i := range matched {
		job := dispatchJob{ch: matched[i], msg: msg}
		select {
		case d.queue <- job:
			if d.pending == 0 {
				d.idleCh = make(chan struct{})
			}
			d.pending++
		default:
			slog.Warn("通知异步队列已满，丢弃通知", "channel", job.ch.Name, "event", msg.Event)
		}
	}
}

func (d *Dispatcher) ensureWorkersLocked() {
	if d.workersStarted {
		return
	}
	d.workersStarted = true
	d.queue = make(chan dispatchJob, asyncQueueSize)
	d.stopCtx, d.stopCancel = context.WithCancel(context.Background())
	for i := 0; i < asyncWorkerCount; i++ {
		d.workerWG.Add(1)
		go d.workerLoop()
	}
}

func (d *Dispatcher) workerLoop() {
	defer d.workerWG.Done()
	for job := range d.queue {
		d.deliverJob(job)
		d.mu.Lock()
		d.pending--
		if d.pending == 0 && d.idleCh != nil {
			close(d.idleCh)
			d.idleCh = nil
		}
		d.mu.Unlock()
	}
}

func (d *Dispatcher) retryDelay() time.Duration {
	if d != nil && d.retryBackoff > 0 {
		return d.retryBackoff
	}
	return defaultRetryBackoff
}

func (d *Dispatcher) deliverJob(job dispatchJob) {
	baseCtx := d.stopCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}

	err := d.attemptSend(baseCtx, &job.ch, job.msg)
	if err != nil && isTransientNotifyError(err) && baseCtx.Err() == nil {
		timer := time.NewTimer(d.retryDelay())
		select {
		case <-timer.C:
			err = d.attemptSend(baseCtx, &job.ch, job.msg)
		case <-baseCtx.Done():
			timer.Stop()
		}
	}

	errMsg := ""
	if err != nil {
		errMsg = err.Error()
		slog.Warn("发送通知失败", "channel", job.ch.Name, "kind", job.ch.Kind, "err", err)
	}
	if d.st != nil {
		recCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if recErr := d.st.RecordChannelSend(recCtx, job.ch.ID, errMsg); recErr != nil {
			slog.Debug("记录发送结果失败", "channel", job.ch.ID, "err", recErr)
		}
		cancel()
	}
}

func (d *Dispatcher) attemptSend(baseCtx context.Context, ch *store.Channel, msg Message) error {
	sendCtx, cancel := context.WithTimeout(baseCtx, sendTimeout)
	defer cancel()
	return d.Send(sendCtx, ch, msg)
}

// isTransientNotifyError 判断发送失败是否属于值得做一次短退避重试的瞬时故障（网络抖动、超时、429 或 5xx）。
// 配置缺失、出网网段拦截、协议不支持、4xx 鉴权/参数错误以及业务错误码均属于确定性错误，不重试。
func isTransientNotifyError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrEgressBlocked) || errors.Is(err, context.Canceled) {
		return false
	}
	raw := err.Error()
	if i18n.Contains(raw) {
		return false
	}
	if strings.HasPrefix(raw, "unsupported HTTP method") {
		return false
	}
	if strings.HasPrefix(raw, "HTTP ") && len(raw) >= 8 {
		code, parseErr := strconv.Atoi(raw[5:8])
		if parseErr == nil {
			return code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500
		}
	}
	return true
}

// Flush 等待当前所有已入队的异步通知发送并落库完毕，直到队列空闲或 ctx 超时取消。
func (d *Dispatcher) Flush(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	if d.pending == 0 {
		d.mu.Unlock()
		return nil
	}
	ch := d.idleCh
	d.mu.Unlock()

	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close 停止接收新异步通知，排空已入队任务（有超时保护）并释放底层空闲连接。可安全重复调用。
func (d *Dispatcher) Close() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	started := d.workersStarted
	if started {
		close(d.queue)
	}
	d.mu.Unlock()

	if started {
		done := make(chan struct{})
		go func() {
			d.workerWG.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(shutdownDrainTimeout):
			if d.stopCancel != nil {
				d.stopCancel()
			}
			<-done
		}
		if d.stopCancel != nil {
			d.stopCancel()
		}
	}
	if d.client != nil {
		d.client.CloseIdleConnections()
	}
}

// Send 向单个渠道发送消息。测试按钮直接调用它。
//
// 自带 sendTimeout 上限：测试按钮传进来的是请求 ctx，没有超时，
// 渠道一旦卡住，前端就一直停在"发送中"。
func (d *Dispatcher) Send(ctx context.Context, ch *store.Channel, msg Message) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	msg = d.localize(ctx, msg)
	defer cancel()

	var err error
	switch ch.Kind {
	case KindTelegram:
		err = d.sendTelegram(ctx, ch.Config, msg)
	case KindWeCom:
		err = d.sendWeCom(ctx, ch.Config, msg)
	case KindDingTalk:
		err = d.sendDingTalk(ctx, ch.Config, msg)
	case KindEmail:
		err = d.sendEmail(ctx, ch.Config, msg)
	case KindWebhook:
		err = d.sendWebhook(ctx, ch.Config, msg)
	default:
		err = i18n.Err("notify.err.unsupported_kind", ch.Kind)
	}
	if err != nil {
		return sanitizeSendError(err, ch.Config)
	}
	return nil
}

func subscribes(events []string, event string) bool {
	for _, e := range events {
		if e == event {
			return true
		}
	}
	return false
}

// plainText 把消息渲染成纯文本，多数渠道都能用。
func plainText(msg Message) string {
	var b strings.Builder
	b.WriteString(msg.Title)
	if msg.Body != "" {
		b.WriteString("\n")
		b.WriteString(msg.Body)
	}
	for k, v := range msg.Fields {
		b.WriteString("\n")
		b.WriteString(k)
		b.WriteString("：")
		b.WriteString(v)
	}
	return b.String()
}

func (d *Dispatcher) sendTelegram(ctx context.Context, cfg map[string]string, msg Message) error {
	token, chatID := cfg["token"], cfg["chatId"]
	if token == "" || chatID == "" {
		return i18n.Err("notify.err.telegram_cfg")
	}
	payload := map[string]any{
		"chat_id": chatID,
		"text":    plainText(msg),
	}
	return sanitizeSendError(d.postJSON(ctx, "https://api.telegram.org/bot"+token+"/sendMessage", payload, token), cfg)
}

func (d *Dispatcher) sendWeCom(ctx context.Context, cfg map[string]string, msg Message) error {
	webhook := cfg["webhook"]
	if webhook == "" {
		return i18n.Err("notify.err.wecom_cfg")
	}
	payload := map[string]any{
		"msgtype": "text",
		"text":    map[string]string{"content": plainText(msg)},
	}
	return sanitizeSendError(d.postJSON(ctx, webhook, payload, webhook), cfg)
}

func (d *Dispatcher) sendDingTalk(ctx context.Context, cfg map[string]string, msg Message) error {
	webhook := strings.TrimSpace(cfg["webhook"])
	if webhook == "" {
		return i18n.Err("notify.err.dingtalk_cfg")
	}
	target := webhook
	secret := strings.TrimSpace(cfg["secret"])
	if secret != "" {
		signed, err := signDingTalkURL(webhook, secret, d.nowTime())
		if err != nil {
			return sanitizeSendError(err, cfg)
		}
		target = signed
	}
	payload := map[string]any{
		"msgtype": "text",
		"text":    map[string]string{"content": plainText(msg)},
	}
	return sanitizeSendError(d.postJSON(ctx, target, payload, webhook, secret, target), cfg)
}

// signDingTalkURL 按钉钉自定义机器人加签规范计算 timestamp（毫秒）与 HMAC-SHA256 签名并拼入查询参数。
func signDingTalkURL(rawURL, secret string, now time.Time) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", i18n.Err("notify.err.dingtalk_cfg")
	}
	ts := strconv.FormatInt(now.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "\n" + secret))
	sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	q := u.Query()
	q.Set("timestamp", ts)
	q.Set("sign", sign)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (d *Dispatcher) sendWebhook(ctx context.Context, cfg map[string]string, msg Message) error {
	target := strings.TrimSpace(cfg["url"])
	if target == "" {
		return i18n.Err("notify.err.webhook_cfg")
	}
	method := strings.ToUpper(strings.TrimSpace(cfg["method"]))
	if method == "" {
		method = http.MethodPost
	}
	var payload any
	switch method {
	case http.MethodGet:
		payload = nil
	case http.MethodPost, http.MethodPut:
		payload = map[string]any{
			"event":  msg.Event,
			"title":  msg.Title,
			"body":   msg.Body,
			"fields": msg.Fields,
			"source": "ocicore",
		}
	default:
		return fmt.Errorf("unsupported HTTP method %q", method)
	}
	return sanitizeSendError(d.doJSON(ctx, method, target, payload, target), cfg)
}

// postJSON 发送 POST JSON 请求并检查响应。
//
// 一并检查响应体里的业务错误码：企业微信和钉钉在参数错误时
// 依然返回 HTTP 200，只在 body 里写 errcode，只看状态码会漏掉。
// 返回的错误已剥离 *url.Error.URL 并脱敏所有机密参数与原始 URL。
func (d *Dispatcher) postJSON(ctx context.Context, targetURL string, payload any, extraSecrets ...string) error {
	return d.doJSON(ctx, http.MethodPost, targetURL, payload, extraSecrets...)
}

func (d *Dispatcher) doJSON(ctx context.Context, method, targetURL string, payload any, extraSecrets ...string) error {
	secrets := collectSecretTokens(nil, append([]string{targetURL}, extraSecrets...)...)

	var bodyReader io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return sanitizeErrorWithTokens(err, secrets)
		}
		bodyReader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return sanitizeErrorWithTokens(err, secrets)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return sanitizeErrorWithTokens(err, secrets)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if resp.StatusCode >= 400 {
		detail := scrubText(strings.TrimSpace(string(body)), secrets)
		if detail == "" {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, detail)
	}

	if len(body) > 0 {
		var result struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
			OK      *bool  `json:"ok"`
			Desc    string `json:"description"`
		}
		if json.Unmarshal(body, &result) == nil {
			if result.ErrCode != 0 {
				return i18n.Err("notify.err.channel_code", result.ErrCode, scrubText(result.ErrMsg, secrets))
			}
			if result.OK != nil && !*result.OK {
				return i18n.Err("notify.err.channel_failed", scrubText(result.Desc, secrets))
			}
		}
	}
	return nil
}

// secretConfigKeys 列出通知配置中绝不能出现在错误信息、日志或数据库 last_error 里的机密键。
var secretConfigKeys = []string{"token", "secret", "password", "webhook", "url"}

// rawURLPattern 匹配错误信息中残留的 http(s) URL（排除空白、引号及 i18n 信封控制符）。
var rawURLPattern = regexp.MustCompile(`(?i)https?://[^\s"'<>` + "`" + `\x1e\x1f]+`)

type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.cause }

// ScrubError 清除错误文本中的原始 http(s) URL 及给定配置里的机密字段值，保留 i18n 消息信封完整。
func ScrubError(text string, cfg map[string]string) string {
	if text == "" {
		return ""
	}
	return scrubText(text, collectSecretTokens(cfg))
}

func sanitizeSendError(err error, cfg map[string]string) error {
	if err == nil {
		return nil
	}
	return sanitizeErrorWithTokens(err, collectSecretTokens(cfg))
}

func sanitizeErrorWithTokens(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	unwrapped := unwrapURLError(err)
	orig := unwrapped.Error()
	clean := scrubText(orig, secrets)
	if clean == orig {
		return unwrapped
	}
	return &redactedError{msg: clean, cause: unwrapped}
}

// unwrapURLError 剥离错误链上的 *url.Error，移除其中的 .URL，同时保留底层错误以支持 errors.Is。
func unwrapURLError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	var direct *url.Error
	if ok := asDirectURLError(err, &direct); ok {
		inner := unwrapURLError(direct.Err)
		if inner == nil {
			if direct.Op != "" {
				return errors.New(direct.Op + ": request failed")
			}
			return errors.New("request failed")
		}
		if direct.Op != "" {
			return fmt.Errorf("%s: %w", direct.Op, inner)
		}
		return inner
	}
	inner := unwrapURLError(ue.Err)
	msg := err.Error()
	if ue.URL != "" {
		msg = strings.ReplaceAll(msg, ue.URL, "[REDACTED]")
	}
	return &redactedError{msg: msg, cause: inner}
}

func asDirectURLError(err error, out **url.Error) bool {
	ue, ok := err.(*url.Error)
	if ok {
		*out = ue
	}
	return ok
}

func collectSecretTokens(cfg map[string]string, extras ...string) []string {
	seen := make(map[string]struct{})
	add := func(v string) {
		if v == "" {
			return
		}
		seen[v] = struct{}{}
	}
	addVariants := func(raw string) {
		if raw == "" {
			return
		}
		add(raw)
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		add(trimmed)
		if qe := url.QueryEscape(trimmed); qe != "" {
			add(qe)
		}
		if pe := url.PathEscape(trimmed); pe != "" {
			add(pe)
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			if u, err := url.Parse(trimmed); err == nil {
				if u.User != nil {
					if pw, ok := u.User.Password(); ok && pw != "" {
						add(pw)
						add(url.QueryEscape(pw))
					}
				}
				// 服务端 4xx/5xx 响应体常只回显相对路径或 RequestURI（不含协议与主机名），
				// 而 Slack / Telegram / Bark 等渠道的机密令牌恰好嵌在路径或查询串中。
				if uri := u.RequestURI(); len(uri) > 1 {
					add(uri)
				}
				if len(u.Path) > 1 {
					add(u.Path)
				}
				for qk, qvals := range u.Query() {
					if isSensitiveQueryKey(qk) {
						for _, qv := range qvals {
							if strings.TrimSpace(qv) != "" {
								add(qv)
								add(url.QueryEscape(qv))
							}
						}
					}
				}
			}
		}
	}

	for _, k := range secretConfigKeys {
		if v, ok := cfg[k]; ok {
			addVariants(v)
		}
	}
	for _, ex := range extras {
		addVariants(ex)
	}

	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for tok := range seen {
		out = append(out, tok)
	}
	// 先替换更长的串，避免子串先被替换后留下残片。
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func isSensitiveQueryKey(k string) bool {
	low := strings.ToLower(strings.TrimSpace(k))
	for _, needle := range []string{"token", "secret", "key", "sign", "pass", "auth"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// scrubText 脱敏普通文本段，同时对 \x1e...\x1f 之间的 i18n 消息信封解包脱敏字符串参数后再重封，
// 既不破坏 base64 信封编码，也不放过被编码进信封里的历史 URL 或机密字段。
func scrubText(s string, secrets []string) string {
	if s == "" {
		return ""
	}
	if !strings.ContainsRune(s, '\x1e') {
		return scrubSegment(s, secrets)
	}
	var b strings.Builder
	b.Grow(len(s))
	rest := s
	for {
		start := strings.IndexByte(rest, '\x1e')
		if start < 0 {
			b.WriteString(scrubSegment(rest, secrets))
			break
		}
		b.WriteString(scrubSegment(rest[:start], secrets))
		afterOpen := rest[start+1:]
		end := strings.IndexByte(afterOpen, '\x1f')
		if end < 0 {
			// 未闭合的控制符不构成合法信封，按普通文本脱敏。
			b.WriteString(scrubSegment(rest[start:], secrets))
			break
		}
		b.WriteString(scrubI18nEnvelope(afterOpen[:end], secrets))
		rest = afterOpen[end+1:]
	}
	return b.String()
}

func scrubI18nEnvelope(encoded string, secrets []string) string {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "\x1e" + encoded + "\x1f"
	}
	var p struct {
		K string `json:"k"`
		A []any  `json:"a,omitempty"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.K == "" {
		return "\x1e" + encoded + "\x1f"
	}
	changed := false
	for i, arg := range p.A {
		if str, ok := arg.(string); ok {
			clean := scrubText(str, secrets)
			if clean != str {
				p.A[i] = clean
				changed = true
			}
		}
	}
	if !changed {
		return "\x1e" + encoded + "\x1f"
	}
	reencoded, err := json.Marshal(p)
	if err != nil {
		return "\x1e" + encoded + "\x1f"
	}
	return "\x1e" + base64.RawURLEncoding.EncodeToString(reencoded) + "\x1f"
}

func scrubSegment(seg string, secrets []string) string {
	if seg == "" {
		return ""
	}
	// 先按完整机密值替换，再兜底清除任何残留的 http(s) URL。
	for _, sec := range secrets {
		if sec != "" && strings.Contains(seg, sec) {
			seg = strings.ReplaceAll(seg, sec, "[REDACTED]")
		}
	}
	seg = rawURLPattern.ReplaceAllStringFunc(seg, func(m string) string {
		suffix := ""
		for len(m) > 0 {
			r, size := utf8.DecodeLastRuneInString(m)
			if r == '）' || r == '，' || r == '。' || r == '；' || r == '】' ||
				(r == ')' && !strings.ContainsRune(m[:len(m)-size], '(')) ||
				(r == ']' && !strings.ContainsRune(m[:len(m)-size], '[')) {
				suffix = string(r) + suffix
				m = m[:len(m)-size]
				continue
			}
			break
		}
		return "[REDACTED]" + suffix
	})
	return seg
}

var crlfStripper = strings.NewReplacer("\r", "", "\n", "")

func stripCRLF(s string) string {
	return crlfStripper.Replace(s)
}

func (d *Dispatcher) sendEmail(ctx context.Context, cfg map[string]string, msg Message) error {
	host, port := strings.TrimSpace(cfg["host"]), strings.TrimSpace(cfg["port"])
	username, password := cfg["username"], cfg["password"]
	rawFrom, rawTo := strings.TrimSpace(cfg["from"]), cfg["to"]

	if host == "" || port == "" || rawFrom == "" || strings.TrimSpace(rawTo) == "" {
		return i18n.Err("notify.err.email_cfg")
	}
	if strings.ContainsAny(host, "\r\n") || strings.ContainsAny(port, "\r\n") || strings.ContainsAny(rawFrom, "\r\n") {
		return i18n.Err("notify.err.email_cfg")
	}

	parsedFrom, err := mail.ParseAddress(rawFrom)
	if err != nil || parsedFrom.Address == "" || strings.ContainsAny(parsedFrom.Address, "\r\n") {
		return i18n.Err("notify.err.email_cfg")
	}

	if strings.ContainsAny(rawTo, "\r\n") {
		return i18n.Err("notify.err.email_to")
	}
	envelopeRecipients := make([]string, 0, 4)
	headerRecipients := make([]string, 0, 4)
	for _, part := range strings.Split(rawTo, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		parsedRcpt, err := mail.ParseAddress(part)
		if err != nil || parsedRcpt.Address == "" || strings.ContainsAny(parsedRcpt.Address, "\r\n") {
			return i18n.Err("notify.err.email_to")
		}
		envelopeRecipients = append(envelopeRecipients, parsedRcpt.Address)
		headerRecipients = append(headerRecipients, stripCRLF(parsedRcpt.String()))
	}
	if len(envelopeRecipients) == 0 {
		return i18n.Err("notify.err.email_to")
	}

	safeFromHeader := stripCRLF(parsedFrom.String())
	safeSubject := stripCRLF(msg.Title)

	var body bytes.Buffer
	fmt.Fprintf(&body, "From: %s\r\n", safeFromHeader)
	fmt.Fprintf(&body, "To: %s\r\n", strings.Join(headerRecipients, ", "))
	fmt.Fprintf(&body, "Subject: [OCI Core] %s\r\n", safeSubject)
	body.WriteString("MIME-Version: 1.0\r\n")
	body.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n")
	body.WriteString(plainText(msg))

	var auth smtp.Auth
	if username != "" {
		auth = smtp.PlainAuth("", username, password, host)
	}
	security := cfg["security"]
	if security == SecurityAuto && port == smtpsPort {
		security = SecuritySSL
	}
	return sendMailWithControl(ctx, d.dialControl(), host, port, security, auth, parsedFrom.Address, envelopeRecipients, body.Bytes())
}

// 邮件渠道的加密方式，对应配置里的 security 字段。
const (
	// SecurityAuto 按端口推断：465 用隐式 TLS，其余在服务器支持时升级 STARTTLS。
	// 旧渠道没有这个字段，取值就是它。
	SecurityAuto = ""
	// SecuritySSL 是隐式 TLS（SMTPS）：连上就先握手。
	SecuritySSL = "ssl"
	// SecurityStartTLS 要求服务器支持 STARTTLS，不支持就报错而不是明文发送。
	SecurityStartTLS = "starttls"
)

// smtpsPort 是隐式 TLS（SMTPS）的约定端口。
const smtpsPort = "465"

// sendMail 等价于 smtp.SendMail，但受 ctx 约束，并支持隐式 TLS。
//
// smtp.SendMail 既不认 ctx 也没有超时；对 465 端口用明文连接时，
// 服务器等 TLS 握手、客户端等问候语，会永久互等。
func sendMail(ctx context.Context, host, port, security string, auth smtp.Auth, from string, to []string, msg []byte) error {
	return sendMailWithControl(ctx, nil, host, port, security, auth, from, to, msg)
}

func sendMailWithControl(
	ctx context.Context,
	control func(string, string, syscall.RawConn) error,
	host, port, security string,
	auth smtp.Auth,
	from string,
	to []string,
	msg []byte,
) error {
	implicitTLS := security == SecuritySSL
	addr := net.JoinHostPort(host, port)
	tlsConfig := &tls.Config{ServerName: host}
	netDialer := &net.Dialer{Timeout: 10 * time.Second, Control: control}

	var conn net.Conn
	var err error
	if implicitTLS {
		conn, err = (&tls.Dialer{NetDialer: netDialer, Config: tlsConfig}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = netDialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()

	// 后续读写都是阻塞 IO，用 deadline 和 ctx 取消兜住。
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return err
		}
		// 目标端口返回的不是合法 SMTP 220 问候语（例如内网 SSH / Redis / HTTP banner）：
		// 绝不把远端原始字节拼进错误信息回显给调用方，防止变成内网协议 banner 探测器。
		return i18n.Err("smtp.invalid_banner")
	}
	defer c.Close()

	if !implicitTLS {
		ok, _ := c.Extension("STARTTLS")
		if !ok && security == SecurityStartTLS {
			return i18n.Err("notify.err.no_starttls")
		}
		if ok {
			if err := c.StartTLS(tlsConfig); err != nil {
				return err
			}
		}
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return i18n.Err("notify.err.no_auth")
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// localize 按设置里的通知语言把消息定稿。
//
// 消息在业务代码里写成消息信封（见 internal/i18n），推送出去之前必须展开——
// Telegram、邮件那头没有人替我们渲染。语言读不到时用默认语言。
func (d *Dispatcher) localize(ctx context.Context, msg Message) Message {
	lang := i18n.Default
	if d.st != nil {
		if s, err := d.st.Settings(ctx); err == nil {
			lang = i18n.Lang(s.Language)
		}
	}
	msg.Title = i18n.Render(lang, msg.Title)
	msg.Body = i18n.Render(lang, msg.Body)
	if len(msg.Fields) > 0 {
		fields := make(map[string]string, len(msg.Fields))
		for k, v := range msg.Fields {
			fields[i18n.Render(lang, k)] = i18n.Render(lang, v)
		}
		msg.Fields = fields
	}
	return msg
}
