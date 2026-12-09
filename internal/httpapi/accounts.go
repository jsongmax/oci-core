package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"ocicore/internal/accountsvc"
	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
	"ocicore/internal/proxypool"
	"ocicore/internal/store"
)

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.st.ListAccounts(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

func (s *Server) handleGetAccount(w http.ResponseWriter, r *http.Request) {
	acc, err := s.st.GetAccount(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

// createAccountRequest 是添加账号表单。PrivateKeyPem 只在这一次请求中存在，
// 落库时立即加密，此后没有任何接口能把它读回来。
type createAccountRequest struct {
	Alias           string `json:"alias"`
	Code            string `json:"code"`
	ColorIndex      int    `json:"colorIndex"`
	TenancyOcid     string `json:"tenancyOcid"`
	UserOcid        string `json:"userOcid"`
	Fingerprint     string `json:"fingerprint"`
	PrivateKeyPem   string `json:"privateKeyPem"`
	DefaultRegion   string `json:"defaultRegion"`
	CompartmentOcid string `json:"compartmentOcid"`
	// ProxyUrl 是兼容旧客户端的完整代理地址，服务端会转成代理池里的加密实体并绑定，
	// 不会原样保存，也不会出现在任何响应里。ProxyID 非空时忽略。
	ProxyUrl string `json:"proxyUrl"`
	// ProxyID 是代理池里的代理，创建时就绑上，保存后的校验也走它。
	ProxyID string `json:"proxyId"`
	// SkipCheck 为 true 时跳过保存后的连通性校验（离线环境下有用）。
	SkipCheck bool `json:"skipCheck"`
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	var req createAccountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Code == "" {
		req.Code = store.SuggestCode(req.DefaultRegion)
	}

	acc, err := s.st.CreateAccount(r.Context(), store.NewAccount{
		Alias:           req.Alias,
		Code:            req.Code,
		ColorIndex:      req.ColorIndex,
		TenancyOCID:     req.TenancyOcid,
		UserOCID:        req.UserOcid,
		Fingerprint:     req.Fingerprint,
		PrivateKeyPEM:   req.PrivateKeyPem,
		DefaultRegion:   req.DefaultRegion,
		CompartmentOCID: req.CompartmentOcid,
		ProxyURL:        req.ProxyUrl,
		ProxyID:         req.ProxyID,
	})
	if err != nil {
		if errors.Is(err, proxypool.ErrDuplicateBinding) {
			writeProxySharedError(w)
			return
		}
		// 创建失败绝大多数是表单填写问题（PEM 无法解析、指纹不匹配、OCID 格式错），
		// 这些都应该原样告诉用户，而不是笼统地报 500。
		s.writeAccountInputError(w, err)
		return
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "account_create", AccountID: acc.ID,
		Target: acc.Alias, IP: s.clientIP(r),
	})

	resp := map[string]any{"account": acc}
	if !req.SkipCheck {
		if result := s.checkAccount(r.Context(), acc); result != nil {
			resp["check"] = result
			// 重新读一次拿到刚写入的状态。
			if refreshed, err := s.st.GetAccount(r.Context(), acc.ID); err == nil {
				resp["account"] = refreshed
			}
			if result.OK {
				s.checkPermissionsAsync(acc)
			}
		}
	}
	writeJSON(w, http.StatusCreated, resp)
}

type updateAccountRequest struct {
	Alias           *string `json:"alias"`
	Code            *string `json:"code"`
	ColorIndex      *int    `json:"colorIndex"`
	DefaultRegion   *string `json:"defaultRegion"`
	CompartmentOcid *string `json:"compartmentOcid"`
	ProxyUrl        *string `json:"proxyUrl"`
	Enabled         *bool   `json:"enabled"`
	UserOcid        *string `json:"userOcid"`
	Fingerprint     *string `json:"fingerprint"`
	PrivateKeyPem   *string `json:"privateKeyPem"`
}

func (s *Server) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	var req updateAccountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	// 空字符串的私钥是误传，不是"清空私钥"——没有私钥的账号毫无意义。
	if req.PrivateKeyPem != nil && strings.TrimSpace(*req.PrivateKeyPem) == "" {
		writeError(w, http.StatusBadRequest, "empty_key",
			i18n.M("api.empty_key"))
		return
	}
	// 启停账号、轮换凭据（私钥/指纹/UserOCID）与修改代理均会改变认证身份或出网链路，
	// 归入危险操作复核；仅改别名、颜色之类不算。
	if (req.Enabled != nil || req.PrivateKeyPem != nil || req.ProxyUrl != nil || req.UserOcid != nil || req.Fingerprint != nil) &&
		!s.requireDangerTOTP(w, r) {
		return
	}

	acc, err := s.st.UpdateAccount(r.Context(), r.PathValue("id"), store.AccountUpdate{
		Alias:           req.Alias,
		Code:            req.Code,
		ColorIndex:      req.ColorIndex,
		DefaultRegion:   req.DefaultRegion,
		CompartmentOCID: req.CompartmentOcid,
		ProxyURL:        req.ProxyUrl,
		Enabled:         req.Enabled,
		UserOCID:        req.UserOcid,
		Fingerprint:     req.Fingerprint,
		PrivateKeyPEM:   req.PrivateKeyPem,
	})
	if err != nil {
		if errors.Is(err, proxypool.ErrDuplicateBinding) {
			writeProxySharedError(w)
			return
		}
		s.writeAccountInputError(w, err)
		return
	}

	user := userFrom(r.Context())
	action := "account_update"
	if req.PrivateKeyPem != nil {
		action = "account_rotate_key"
	}
	// 账号的任何更新都可能影响已缓存的客户端：凭据（UserOCID/私钥）、
	// 默认区域、代理出口都 baked 进 Client，而缓存只按秒精度的
	// updated_at 判失效（见 ociconn.Factory.For）。同一秒内建好缓存又
	// 改了账号，updated_at 不变，旧客户端会一直沿用下去——以前只在
	// 换私钥时清缓存，改 UserOCID、默认区域或代理时同样会中招。
	// 更新成功后一律清掉，下次调用重建客户端（一次 RSA 解析的开销）。
	s.conns.Invalidate(acc.ID)
	if s.quotas != nil {
		s.quotas.invalidate(acc.ID)
	}
	if s.resources != nil {
		s.resources.invalidate(acc.ID)
	}
	if s.billing != nil {
		s.billing.Invalidate(acc.ID)
	}
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: action, AccountID: acc.ID,
		Target: acc.Alias, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, acc)
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	acc, err := s.st.GetAccount(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}

	// 删除账号是 L3 级危险操作。服务端要求客户端回传账号别名，
	// 与前端的输名确认框对应——确认框可以被绕过，服务端校验不能。
	confirm := strings.TrimSpace(r.URL.Query().Get("confirm"))
	if confirm != acc.Alias {
		writeError(w, http.StatusBadRequest, "confirm_required",
			i18n.M("api.account_confirm", acc.Alias))
		return
	}

	if err := s.st.DeleteAccount(r.Context(), id); err != nil {
		writeStoreError(w, err)
		return
	}
	// 丢掉缓存的客户端、配额、账单与资源汇总，避免已删除账号的私钥或数据继续留在内存里。
	s.conns.Invalidate(id)
	if s.quotas != nil {
		s.quotas.invalidate(id)
	}
	if s.resources != nil {
		s.resources.invalidate(id)
	}
	if s.billing != nil {
		s.billing.Invalidate(id)
	}

	user := userFrom(r.Context())
	_ = s.st.Audit(r.Context(), store.AuditEntry{
		UserID: user.ID, Action: "account_delete", AccountID: id,
		Target: acc.Alias, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleCheckAccount 对已保存的账号做一次连通性复检。
func (s *Server) handleCheckAccount(w http.ResponseWriter, r *http.Request) {
	acc, err := s.st.GetAccount(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	result := s.checkAccount(r.Context(), acc)
	if result == nil {
		writeError(w, http.StatusInternalServerError, "internal", i18n.M("api.check_failed"))
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// checkAccount 执行校验并把结论写回账号状态。返回 nil 表示解密或建连本身就失败了。
func (s *Server) checkAccount(ctx context.Context, acc *store.Account) *accountsvc.Result {
	client, err := s.conns.For(ctx, acc)
	if err != nil {
		msg := err.Error()
		_ = s.st.SetAccountStatus(ctx, acc.ID, store.StatusError, msg)
		return &accountsvc.Result{
			OK:           false,
			ErrorText:    msg,
			AccountFatal: true,
			Steps: []accountsvc.Step{
				{Key: "credentials", Label: i18n.M("api.step.read_creds"), OK: false, Detail: msg},
			},
		}
	}

	result := accountsvc.CheckClient(ctx, client)

	status, message := store.StatusOK, ""
	if !result.OK {
		status = store.StatusError
		message = strings.TrimSpace(result.ErrorCode + " " + result.ErrorText)
	}
	_ = s.st.SetAccountStatus(ctx, acc.ID, status, message)

	// 顺手把探测到的身份信息存下来。订阅区域尤其关键：跨账号同步靠它
	// 决定要去哪些区域拉实例——没有这份清单就只能盲扫三十多个区域，
	// 绝大多数都是空跑。
	if err := s.st.SetAccountIdentity(ctx, acc.ID, store.AccountIdentity{
		Regions:              result.Regions,
		HomeRegion:           result.HomeRegion,
		Email:                result.UserEmail,
		TenancyName:          result.TenancyName,
		PaymentModel:         result.PaymentModel,
		SubscriptionState:    result.SubscriptionState,
		SubscriptionStartsAt: result.SubscriptionStartsAt,
		SubscriptionEndsAt:   result.SubscriptionEndsAt,
	}); err != nil {
		slog.Warn("保存账号身份信息失败", "account", acc.ID, "err", err)
	}
	return &result
}

// handleAccountRegions 返回该账号已订阅的区域，供创建实例时的区域下拉使用。
func (s *Server) handleAccountRegions(w http.ResponseWriter, r *http.Request) {
	acc, err := s.st.GetAccount(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	client, err := s.conns.For(r.Context(), acc)
	if err != nil {
		writeError(w, http.StatusBadGateway, "credentials", err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	subs, err := client.ListRegionSubscriptions(ctx)
	if err != nil {
		writeOCIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"regions": subs})
}

// ---- 添加账号抽屉的两个辅助接口 ----

type parseConfigRequest struct {
	Text string `json:"text"`
}

// handleParseConfig 解析用户整段粘贴的 OCI 配置文件。
//
// 这是添加账号流程里最有价值的一个交互：用户从 Oracle 控制台复制的配置
// 直接粘进来就能自动拆成各个字段，消除手抄导致的绝大多数配置错误。
func (s *Server) handleParseConfig(w http.ResponseWriter, r *http.Request) {
	var req parseConfigRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	profiles := ociclient.ParseConfigFile(req.Text)
	if len(profiles) == 0 {
		writeError(w, http.StatusBadRequest, "parse_failed",
			i18n.M("api.config_parse_failed"))
		return
	}

	type profileOut struct {
		Name          string   `json:"name"`
		UserOcid      string   `json:"userOcid"`
		Fingerprint   string   `json:"fingerprint"`
		TenancyOcid   string   `json:"tenancyOcid"`
		Region        string   `json:"region"`
		KeyFile       string   `json:"keyFile"`
		HasPassPhrase bool     `json:"hasPassPhrase"`
		Complete      bool     `json:"complete"`
		Missing       []string `json:"missing"`
		SuggestedCode string   `json:"suggestedCode"`
	}

	out := make([]profileOut, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, profileOut{
			Name:          p.Name,
			UserOcid:      p.User,
			Fingerprint:   p.Fingerprint,
			TenancyOcid:   p.Tenancy,
			Region:        p.Region,
			KeyFile:       p.KeyFile,
			HasPassPhrase: p.HasPassPhrase,
			Complete:      p.Complete(),
			Missing:       p.MissingFields(),
			SuggestedCode: store.SuggestCode(p.Region),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": out})
}

type checkDraftRequest struct {
	TenancyOcid   string `json:"tenancyOcid"`
	UserOcid      string `json:"userOcid"`
	Fingerprint   string `json:"fingerprint"`
	PrivateKeyPem string `json:"privateKeyPem"`
	Region        string `json:"region"`
	ProxyUrl      string `json:"proxyUrl"`
	// ProxyID 优先于 ProxyUrl：由服务端解析出代理地址，带密码的 URL 不必经过前端。
	ProxyID string `json:"proxyId"`
}

// handleCheckDraft 在保存之前测试一份凭据是否可用。
//
// 选了代理就必须走代理：这是这个租户第一次被访问，用本机 IP 直连一次，
// 之后再换代理也抹不掉这次记录。
func (s *Server) handleCheckDraft(w http.ResponseWriter, r *http.Request) {
	draft, ok := s.decodeDraft(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, accountsvc.CheckDraft(r.Context(), draft))
}

// decodeDraft 读取草稿凭据；选了代理池里的代理时由服务端解析出地址。
func (s *Server) decodeDraft(w http.ResponseWriter, r *http.Request) (accountsvc.Draft, bool) {
	var req checkDraftRequest
	if !decodeJSON(w, r, &req) {
		return accountsvc.Draft{}, false
	}
	if req.ProxyID != "" {
		u, err := s.st.ProxyURL(r.Context(), req.ProxyID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_proxy", i18n.M("api.proxy_unusable", err.Error()))
			return accountsvc.Draft{}, false
		}
		req.ProxyUrl = u
	}
	draft := accountsvc.Draft{
		TenancyOCID:   req.TenancyOcid,
		UserOCID:      req.UserOcid,
		Fingerprint:   req.Fingerprint,
		PrivateKeyPEM: req.PrivateKeyPem,
		Region:        req.Region,
		ProxyURL:      req.ProxyUrl,
	}
	if allowPriv, allowedNets, explicit := s.proxyGuardConfig(); explicit {
		draft.AllowPrivateProxy = &allowPriv
		draft.ProxyAllowedNets = allowedNets
	}
	return draft, true
}

// ---- 区域列表 ----

func (s *Server) handleListRegions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"regions": ociclient.KnownRegions()})
}

// ---- 共用助手 ----

// writeAccountInputError 把账号写入失败归类为"用户填错了"还是"系统问题"。
func (s *Server) writeAccountInputError(w http.ResponseWriter, err error) {
	switch {
	case isValidationError(err):
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
	default:
		writeStoreError(w, err)
	}
}

// writeOCIError 把 OCI 调用失败转成响应，保留原始错误码与处理建议。
func writeOCIError(w http.ResponseWriter, err error) {
	apiErr, ok := ociclient.AsAPIError(err)
	if !ok {
		writeError(w, http.StatusBadGateway, "oci_error", err.Error())
		return
	}
	status := http.StatusBadGateway
	switch apiErr.Class {
	case ociclient.ClassAuthFailed, ociclient.ClassNotAuthorized:
		status = http.StatusForbidden
	case ociclient.ClassThrottled:
		status = http.StatusTooManyRequests
	case ociclient.ClassBadRequest, ociclient.ClassQuotaExceeded:
		status = http.StatusBadRequest
	}
	writeJSON(w, status, errorBody{
		Code:    "oci_error",
		Message: apiErr.Message,
		OciCode: apiErr.Code,
		Advice:  apiErr.Advice(),
	})
}

// writeOCIErrorWithPermHint 与 writeOCIError 相同，但无权限时把笼统建议换成
// 这项操作具体缺的那条策略——Oracle 的 NotAuthorizedOrNotFound 不会点明缺什么。
func writeOCIErrorWithPermHint(w http.ResponseWriter, err error, hint string) {
	if apiErr, ok := ociclient.AsAPIError(err); ok && apiErr.Class == ociclient.ClassNotAuthorized {
		writeJSON(w, http.StatusForbidden, errorBody{
			Code:    "oci_error",
			Message: apiErr.Message,
			OciCode: apiErr.Code,
			Advice:  hint,
		})
		return
	}
	writeOCIError(w, err)
}
