package httpapi

import (
	"encoding/csv"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/store"
)

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	beforeID, _ := strconv.ParseInt(q.Get("beforeId"), 10, 64)

	filter := store.AuditFilter{
		AccountID: q.Get("accountId"),
		Action:    q.Get("action"),
		Limit:     limit,
		BeforeID:  beforeID,
	}
	entries, hasMore, err := s.st.ListAudit(r.Context(), filter)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	// total 只在第一页给：翻页时再数一遍纯属浪费，总数也不会因为翻页而变。
	resp := map[string]any{"entries": entries, "hasMore": hasMore}
	if beforeID == 0 {
		if total, err := s.st.CountAudit(r.Context(), filter); err == nil {
			resp["total"] = total
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleExportAudit 导出全部匹配的审计记录为 CSV。
//
// 走后端而不是让前端把已加载的那一页拼成文件：前端手里只有当前分页的
// 内容，导出的东西会悄悄少掉绝大部分记录，而按钮上写的是「导出 CSV」。
func (s *Server) handleExportAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := store.AuditFilter{
		AccountID: q.Get("accountId"),
		Action:    q.Get("action"),
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition",
		`attachment; filename="audit-`+time.Now().Format("2006-01-02")+`.csv"`)

	cw := csv.NewWriter(w)
	// UTF-8 BOM：Excel 不认无 BOM 的 UTF-8，中文会显示成乱码。
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	lang := langOf(w)
	_ = cw.Write([]string{
		i18n.T(lang, "csv.time"),
		i18n.T(lang, "csv.action"),
		i18n.T(lang, "csv.account"),
		i18n.T(lang, "csv.target"),
		i18n.T(lang, "csv.detail"),
		i18n.T(lang, "csv.ip"),
		i18n.T(lang, "csv.result"),
	})

	err := s.st.EachAudit(r.Context(), filter, func(e store.AuditEntry) error {
		return cw.Write([]string{
			escapeCSVCell(e.CreatedAt.Format("2006-01-02 15:04:05")),
			escapeCSVCell(e.Action),
			escapeCSVCell(e.AccountID),
			escapeCSVCell(i18n.Render(lang, e.Target)),
			escapeCSVCell(i18n.Render(lang, e.Detail)),
			escapeCSVCell(e.IP),
			escapeCSVCell(e.Result),
		})
	})
	cw.Flush()
	if err != nil {
		// 响应头和部分内容已经发出去了，改不了状态码。记日志，让客户端
		// 拿到一个内容不完整的文件——总比装作成功要好。
		slog.Error("导出审计日志中断", "err", err)
		return
	}
	if err := cw.Error(); err != nil {
		slog.Error("写出审计 CSV 失败", "err", err)
	}
}

// escapeCSVCell 为以公式触发符开头的单元格加上单引号前缀，防止审计字段在 Excel / LibreOffice 中触发公式执行。
func escapeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	trimmed := strings.TrimLeft(s, " \n")
	check := s[0]
	if trimmed != "" {
		switch s[0] {
		case '=', '+', '-', '@', '\t', '\r':
			return "'" + s
		}
		check = trimmed[0]
	}
	switch check {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}
