package httpapi

import (
	"net/http"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/store"
)

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.st.Settings(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

type updateSettingsRequest struct {
	AllowTerminate       *bool `json:"allowTerminate"`
	AllowBulkActions     *bool `json:"allowBulkActions"`
	RequireTOTPForDanger *bool `json:"requireTotpForDanger"`
	ConfirmForceRestart  *bool `json:"confirmForceRestart"`
	SyncIntervalMinutes  *int  `json:"syncIntervalMinutes"`
	CheckIntervalHours   *int  `json:"checkIntervalHours"`
	AuditRetentionDays   *int  `json:"auditRetentionDays"`
	// Language 是通知与后台任务文案的语言，见 store.Settings.Language。
	Language *string `json:"language"`
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req updateSettingsRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	current, err := s.st.Settings(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	user := userFrom(r.Context())
	// 打开复核却没有绑定两步验证，之后所有危险操作都会被挡住、又没有码可输。
	if req.RequireTOTPForDanger != nil && *req.RequireTOTPForDanger && !user.TOTPEnabled {
		writeError(w, http.StatusConflict, "totp_not_enabled",
			i18n.M("api.totp_before_reauth"))
		return
	}
	if loosensDangerPolicy(current, req) {
		// 账户没绑两步验证时复核本来就无从执行，这时允许直接关掉开关，
		// 否则旧数据里"开着开关、没绑 TOTP"的用户会被永久锁住。
		turningOffOnly := req.RequireTOTPForDanger != nil && !*req.RequireTOTPForDanger &&
			req.AllowTerminate == nil && req.AllowBulkActions == nil && req.AuditRetentionDays == nil
		if !(turningOffOnly && !user.TOTPEnabled) && !s.requireDangerTOTP(w, r) {
			return
		}
	}

	settings, err := s.st.UpdateSettings(r.Context(), store.SettingsUpdate{
		AllowTerminate:       req.AllowTerminate,
		AllowBulkActions:     req.AllowBulkActions,
		RequireTOTPForDanger: req.RequireTOTPForDanger,
		ConfirmForceRestart:  req.ConfirmForceRestart,
		SyncIntervalMinutes:  req.SyncIntervalMinutes,
		CheckIntervalHours:   req.CheckIntervalHours,
		AuditRetentionDays:   req.AuditRetentionDays,
		Language:             req.Language,
	})
	if err != nil {
		writeChannelError(w, err)
		return
	}

	// 立刻应用到正在跑的后台循环。
	//
	// 以前这里什么都不做，改同步间隔要重启服务才生效，只能用一句提示文案
	// 打补丁——而"改了没反应"和"改坏了"在用户那里长得一模一样。
	// 巡检与清理循环每轮自己重读设置，只有同步间隔需要显式推过去。
	if s.instances != nil && req.SyncIntervalMinutes != nil {
		s.instances.SetSyncInterval(time.Duration(settings.SyncIntervalMinutes) * time.Minute)
	}

	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "settings_update", IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": settings,
		"notice":   i18n.M("api.settings_saved"),
	})
}

// loosensDangerPolicy 判断这次设置修改是否在放宽危险操作的防护。
//
// 关掉复核、重新允许终止或批量、改审计保留期（缩短会清掉旧日志）都要先过
// 复核，否则窃取会话的人第一步就能把门槛拆掉。收紧方向的修改不拦。
func loosensDangerPolicy(cur store.Settings, req updateSettingsRequest) bool {
	switch {
	case cur.RequireTOTPForDanger && req.RequireTOTPForDanger != nil && !*req.RequireTOTPForDanger:
		return true
	case !cur.AllowTerminate && req.AllowTerminate != nil && *req.AllowTerminate:
		return true
	case !cur.AllowBulkActions && req.AllowBulkActions != nil && *req.AllowBulkActions:
		return true
	case req.AuditRetentionDays != nil && *req.AuditRetentionDays != cur.AuditRetentionDays:
		return true
	}
	return false
}
