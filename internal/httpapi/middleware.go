package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"ocicore/internal/i18n"
)

const (
	requestIDHeader = "X-Request-ID"
	maxRequestIDLen = 64
)

var fallbackReqSeq atomic.Uint64

// RequestIDFrom 从请求上下文读取当前请求的关联 ID。
func RequestIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyRequestID).(string)
	return v
}

// withRequestID 为每个请求分配或沿用安全的 X-Request-ID，同时写入响应头与 context。
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := sanitizeRequestID(r.Header.Get(requestIDHeader))
		if reqID == "" {
			reqID = generateRequestID()
		}
		w.Header().Set(requestIDHeader, reqID)
		ctx := context.WithValue(r.Context(), ctxKeyRequestID, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func sanitizeRequestID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxRequestIDLen {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		valid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !valid {
			return ""
		}
	}
	return s
}

func generateRequestID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("%x-%x", time.Now().UnixNano(), fallbackReqSeq.Add(1))
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	bytes       int64
}

func (w *statusRecorder) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// Unwrap 让 http.NewResponseController 与 langOf 能穿透到内层 ResponseWriter。
func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush 透传 http.Flusher，确保 SSE (/api/events) 流式推送正常识别。
func (w *statusRecorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func recorderOf(w http.ResponseWriter) *statusRecorder {
	for w != nil {
		if sr, ok := w.(*statusRecorder); ok {
			return sr
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = u.Unwrap()
	}
	return nil
}

// withAccessLog 记录结构化 HTTP 访问日志。仅记录 URL.Path，不记录可能包含敏感确认参数的查询串。
func (s *Server) withAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		level := slog.LevelInfo
		switch {
		case rec.status >= http.StatusInternalServerError:
			level = slog.LevelError
		case r.URL.Path == "/api/healthz":
			level = slog.LevelDebug
		}
		slog.Log(r.Context(), level, "http_request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"bytes", rec.bytes,
			"duration_ms", time.Since(start).Milliseconds(),
			"ip", s.clientIP(r),
			"request_id", RequestIDFrom(r.Context()),
		)
	})
}

// withRecover 捕获处理器内的未预期 panic，记录结构化错误堆栈并返回标准 JSON 500 响应。
func withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			recErr := recover()
			if recErr == nil {
				return
			}
			if recErr == http.ErrAbortHandler {
				panic(recErr)
			}
			slog.Error("HTTP 处理器发生 panic",
				"panic", recErr,
				"method", r.Method,
				"path", r.URL.Path,
				"request_id", RequestIDFrom(r.Context()),
				"stack", string(debug.Stack()),
			)
			if sr := recorderOf(w); sr != nil && sr.wroteHeader {
				return
			}
			writeError(w, http.StatusInternalServerError, "internal", i18n.M("api.internal"))
		}()
		next.ServeHTTP(w, r)
	})
}

// handleHealthz 是纯内存存活探针，不访问 SQLite，供容器健康检查与反向代理探活使用。
func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": "ok",
	})
}
