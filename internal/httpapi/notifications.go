package httpapi

import (
	"net/http"
	"net/url"
	"strings"

	"ocicore/internal/i18n"
	"ocicore/internal/notify"
	"ocicore/internal/store"
)

// secretFields 列出各渠道里需要打码的配置项。
//
// 与私钥同理：token 和 webhook 地址存进来之后就不该再回流到客户端。
// 拿到 Telegram token 就能冒充这个机器人，拿到群机器人 webhook 就能往群里发任何东西。
var secretFields = map[string]bool{
	"token": true, "password": true, "secret": true, "webhook": true, "url": true,
}

// maskChannel 返回可安全下发给前端的渠道视图。
//
// 同时清洗历史遗留在 last_error 里的 http(s) URL 与机密值，确保旧版本落库的
// 网络错误不会通过列表或编辑接口把 token / webhook 地址回流到客户端。
func maskChannel(ch store.Channel) store.Channel {
	if ch.LastError != "" {
		ch.LastError = notify.ScrubError(ch.LastError, ch.Config)
	}
	masked := make(map[string]string, len(ch.Config))
	for k, v := range ch.Config {
		if secretFields[k] && v != "" {
			masked[k] = maskValue(v)
			continue
		}
		masked[k] = v
	}
	ch.Config = masked
	return ch
}

// maskValue 按 Unicode 字符（rune）保留首尾各几位，中间打码——
// 让用户能认出是哪一个，又拿不到完整值，且不会截断多字节 UTF-8 字符。
func maskValue(v string) string {
	const keep = 4
	runes := []rune(v)
	if len(runes) <= keep*2 {
		return strings.Repeat("•", 8)
	}
	return string(runes[:keep]) + strings.Repeat("•", 8) + string(runes[len(runes)-keep:])
}

func (s *Server) handleListChannels(w http.ResponseWriter, r *http.Request) {
	channels, err := s.st.ListChannels(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	out := make([]store.Channel, 0, len(channels))
	for _, ch := range channels {
		out = append(out, maskChannel(ch))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"channels": out,
		"kinds":    notify.KindDefs(),
	})
}

// handleNotificationEvents 返回可订阅的事件清单，供前端渲染订阅矩阵。
func (s *Server) handleNotificationEvents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"events": notify.EventDefs()})
}

type createChannelRequest struct {
	Kind   string            `json:"kind"`
	Name   string            `json:"name"`
	Config map[string]string `json:"config"`
	Events []string          `json:"events"`
}

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	var req createChannelRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := validateChannelConfig(req.Kind, req.Config); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}

	ch, err := s.st.CreateChannel(r.Context(), store.NewChannel{
		Kind:   req.Kind,
		Name:   req.Name,
		Config: req.Config,
		Events: req.Events,
	})
	if err != nil {
		writeChannelError(w, err)
		return
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "channel_create", Target: ch.Name,
		Detail: ch.Kind, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusCreated, maskChannel(*ch))
}

type updateChannelRequest struct {
	Name    *string           `json:"name"`
	Config  map[string]string `json:"config"`
	Events  []string          `json:"events"`
	Enabled *bool             `json:"enabled"`
}

func (s *Server) handleUpdateChannel(w http.ResponseWriter, r *http.Request) {
	var req updateChannelRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	id := r.PathValue("id")
	current, err := s.st.GetChannel(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	// 前端拿到的是打码后的值，原样提交回来会把真实配置覆盖成一串圆点。
	// 因此只接受"看起来不是打码结果"的字段，其余保留原值。
	if req.Config != nil {
		merged := make(map[string]string, len(current.Config))
		for k, v := range current.Config {
			merged[k] = v
		}
		for k, v := range req.Config {
			if secretFields[k] && isMasked(v) {
				continue
			}
			merged[k] = v
		}
		req.Config = merged
		if err := validateChannelConfig(current.Kind, merged); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
			return
		}
	}

	ch, err := s.st.UpdateChannel(r.Context(), id, store.ChannelUpdate{
		Name:    req.Name,
		Config:  req.Config,
		Events:  req.Events,
		Enabled: req.Enabled,
	})
	if err != nil {
		writeChannelError(w, err)
		return
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "channel_update", Target: ch.Name, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, maskChannel(*ch))
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ch, err := s.st.GetChannel(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if err := s.st.DeleteChannel(r.Context(), id); err != nil {
		writeStoreError(w, err)
		return
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "channel_delete", Target: ch.Name, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleTestChannel 立刻发一条测试消息，把结果原样返回。
//
// 这是通知配置里最关键的交互：配错 token 是常态，
// 必须能当场看到成功还是失败，而不是等真出事时才发现没收到。
func (s *Server) handleTestChannel(w http.ResponseWriter, r *http.Request) {
	ch, err := s.st.GetChannel(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}

	msg := notify.Message{
		Event: "test",
		Title: i18n.M("api.test_title"),
		Body:  i18n.M("api.test_body"),
		Fields: map[string]string{
			i18n.M("f.channel"): ch.Name,
			i18n.M("f.type"):    ch.Kind,
		},
	}

	sendErr := s.notifier.Send(r.Context(), ch, msg)
	errMsg := ""
	if sendErr != nil {
		errMsg = notify.ScrubError(sendErr.Error(), ch.Config)
	}
	_ = s.st.RecordChannelSend(r.Context(), ch.ID, errMsg)

	if sendErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    false,
			"error": errMsg,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// validateChannelConfig 检查必填字段是否齐全、下拉字段取值是否合法。
func validateChannelConfig(kind string, config map[string]string) error {
	for _, def := range notify.KindDefs() {
		if def.Kind != kind {
			continue
		}
		var missing []string
		for _, field := range def.Fields {
			if field.Required && strings.TrimSpace(config[field.Key]) == "" {
				missing = append(missing, field.Label)
			}
			if len(field.Options) > 0 && !hasOption(field.Options, config[field.Key]) {
				return &inputError{msg: i18n.M("api.ch.field_invalid", def.Label, field.Label)}
			}
			if field.Key == "method" {
				if m := strings.ToUpper(strings.TrimSpace(config[field.Key])); m != "" &&
					m != http.MethodPost && m != http.MethodPut && m != http.MethodGet {
					return &inputError{msg: i18n.M("api.ch.field_invalid", def.Label, field.Label)}
				}
			}
			// 地址类字段只接受 http(s)。目的 IP 的限制在真正发送时按解析结果执行，
			// 这里拦不住 DNS 重绑定，只负责尽早挡掉明显填错的值。
			if v := strings.TrimSpace(config[field.Key]); v != "" && (field.Key == "url" || field.Key == "webhook") {
				if u, err := url.Parse(v); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
					return &inputError{msg: i18n.M("api.ch.field_url", def.Label, field.Label)}
				}
			}
		}
		if len(missing) > 0 {
			return errMissingFields(def.Label, missing)
		}
		return nil
	}
	return errUnknownKind(kind)
}

func hasOption(options []notify.FieldOption, v string) bool {
	for _, o := range options {
		if o.Value == v {
			return true
		}
	}
	return false
}

func isMasked(v string) bool { return strings.Contains(v, "••••") }

func errMissingFields(kindLabel string, missing []string) error {
	return &inputError{msg: i18n.M("api.ch.missing", kindLabel, strings.Join(missing, i18n.M("api.ch.list_sep")))}
}

func errUnknownKind(kind string) error {
	return &inputError{msg: i18n.M("api.ch.unknown_kind", kind)}
}
