package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

// maxRequestBytes 限制请求体大小。表单里最大的字段是 PEM 私钥，几 KB 足够。
const maxRequestBytes = 256 << 10 // 256 KiB

// instanceLockWait 限制同步接口等待实例互斥锁的时长：若短暂等待后后台任务仍占着该实例，
// 立刻返回 409 instance_busy，既不会撞上 HTTP WriteTimeout，也不会用 408 诱发客户端自动重放。
var instanceLockWait = 3 * time.Second

// errorBody 是统一的错误响应格式。
//
// Code 是稳定的机器可读标识，Message 是给用户看的说明，按请求语言渲染。
// 涉及 OCI 调用失败时额外带上 OciCode —— 设计稿要求原始错误码必须
// 原样可见、可复制，用户需要拿它去搜索。
type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	OciCode string `json:"ociCode,omitempty"`
	Advice  string `json:"advice,omitempty"`
}

// inputError 是纯粹的输入校验错误，与 store / 系统内部错误区分开。
type inputError struct{ msg string }

func (e *inputError) Error() string { return e.msg }

var (
	errChannelDecryptFailed = i18n.M("store.channel_decrypt_failed")
	errStoredKeyUnparseable = i18n.M("store.stored_key_unparseable")
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	if v == nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		slog.Error("序列化响应失败", "err", err)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("{\"code\":\"internal\",\"message\":\"internal server error\"}\n"))
		return
	}
	// 服务端生成的文字是消息信封，先按请求语言展开再提交状态码与响应体，避免序列化失败时发出空 200。
	data = i18n.RenderJSON(langOf(w), data)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Code: code, Message: message})
}

// writeStoreError 把持久层错误映射成合适的 HTTP 状态码。
func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound),
		errors.Is(err, store.ErrHuntNotFound),
		errors.Is(err, store.ErrJobNotFound),
		errors.Is(err, store.ErrCapacityWatchNotFound):
		writeError(w, http.StatusNotFound, "not_found", i18n.M("api.not_found"))
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "timeout", i18n.M("api.busy"))
	default:
		slog.Error("数据库操作失败", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", i18n.M("api.internal"))
	}
}

// isValidationError 判定错误是否为可安全以 400 返回给客户端的输入校验错误。
// 仅识别显式的 *inputError 或业务参数校验产生的 i18n 消息信封，并排除哨兵错误、
// 上下文取消/超时、SQL 及 cryptobox 内部错误，不依赖脆弱的 "store: " 前缀匹配。
func isValidationError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, store.ErrNotFound) ||
		errors.Is(err, store.ErrConflict) ||
		errors.Is(err, store.ErrHuntNotFound) ||
		errors.Is(err, store.ErrJobNotFound) ||
		errors.Is(err, store.ErrCapacityWatchNotFound) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, sql.ErrNoRows) ||
		errors.Is(err, sql.ErrTxDone) ||
		errors.Is(err, sql.ErrConnDone) {
		return false
	}
	var inErr *inputError
	if errors.As(err, &inErr) {
		return true
	}
	msg := err.Error()
	if strings.Contains(msg, errChannelDecryptFailed) || strings.Contains(msg, errStoredKeyUnparseable) {
		return false
	}
	return i18n.Contains(msg)
}

func writeChannelError(w http.ResponseWriter, err error) {
	if isValidationError(err) {
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	writeStoreError(w, err)
}

// isUncacheableOCIError 报告某个错误是否属于不应写入内存缓存的瞬时故障（429 限流、5xx、超时/取消或网络传输错误）。
func isUncacheableOCIError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if apiErr, ok := ociclient.AsAPIError(err); ok {
		return apiErr.StatusCode == http.StatusTooManyRequests ||
			apiErr.StatusCode >= http.StatusInternalServerError ||
			apiErr.Class == ociclient.ClassThrottled ||
			apiErr.Class == ociclient.ClassTransient
	}
	return true
}

// acquireInstanceLock 获取指定键（通常为实例 ID）的短等待互斥锁；遇到锁竞争时返回 409 instance_busy，
// 避免返回 RFC 9110 下会触发浏览器/HTTP 客户端自动重放的 408 Request Timeout。
func (s *Server) acquireInstanceLock(w http.ResponseWriter, ctx context.Context, key string) (func(), bool) {
	if s.jobs == nil || strings.TrimSpace(key) == "" {
		return func() {}, true
	}
	lockCtx, cancel := context.WithTimeout(ctx, instanceLockWait)
	defer cancel()
	unlock, err := s.jobs.AcquireKey(lockCtx, key)
	if err != nil {
		writeError(w, http.StatusConflict, "instance_busy", i18n.M("inst.busy"))
		return nil, false
	}
	return unlock, true
}

// decodeJSON 解析必填请求体，拒绝未知字段、尾随多余 JSON Token，并将超限请求映射为 413。
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil || r.Body == http.NoBody {
		writeError(w, http.StatusBadRequest, "empty_body", i18n.M("api.empty_body"))
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "empty_body", i18n.M("api.empty_body"))
			return false
		}
		writeDecodeError(w, err)
		return false
	}
	return ensureJSONEOF(w, dec)
}

// decodeOptionalJSON 解析可选请求体：兼容 HTTP/2 与 chunked 传输下 ContentLength == -1 的空 body（io.EOF 视为空输入），
// 非空时同样强制校验未知字段、尾随多余 Token 与最大字节数限制。
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return true
		}
		writeDecodeError(w, err)
		return false
	}
	return ensureJSONEOF(w, dec)
}

func ensureJSONEOF(w http.ResponseWriter, dec *json.Decoder) bool {
	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return true
	}
	if err != nil {
		writeDecodeError(w, err)
		return false
	}
	writeError(w, http.StatusBadRequest, "bad_request",
		i18n.M("api.bad_body", "unexpected trailing JSON data"))
	return false
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large",
			i18n.M("api.bad_body", err.Error()))
		return
	}
	writeError(w, http.StatusBadRequest, "bad_request", i18n.M("api.bad_body", err.Error()))
}

// clientIP 提取客户端 IP。
//
// 只有在明确配置了 TrustProxyHeaders 时才采信 X-Forwarded-For ——
// 否则任何人都能伪造该头来绕过登录失败限流。
func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxyHeaders {
		// 取最后一段，不是第一段。
		//
		// X-Forwarded-For 是「客户端声称的值, 代理逐跳追加的值」。第一段完全
		// 由客户端控制：攻击者发 `X-Forwarded-For: 1.2.3.4`，nginx 会把真实
		// IP 追加在后面变成 `1.2.3.4, <真实IP>`。取第一段就等于让攻击者自选
		// 限流桶——每次换一个伪造 IP，登录爆破的次数限制就完全失效了，
		// 审计日志记下的也是伪造 IP。
		//
		// 最后一段是紧邻本服务的那一跳写的，也就是我们信任的那个代理填的值。
		// 这在「恰好一层可信代理」下正确；多层代理需要按跳数回溯，
		// 那属于更复杂的部署，本工具不做支持。
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if idx := strings.LastIndexByte(xff, ','); idx >= 0 {
				return strings.TrimSpace(xff[idx+1:])
			}
			return strings.TrimSpace(xff)
		}
	}
	host := r.RemoteAddr
	if idx := strings.LastIndex(host, ":"); idx > 0 {
		host = host[:idx]
	}
	return strings.Trim(host, "[]")
}

// isSecureRequest 判断连接是否是 HTTPS，用于决定 Cookie 的 Secure 标志。
func (s *Server) isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if s.cfg.TrustProxyHeaders {
		return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	}
	return false
}
