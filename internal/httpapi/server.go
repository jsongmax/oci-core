// Package httpapi 是面板的 HTTP 接口层。
//
// 所有接口都在 /api 下，前端 SPA 构建产物由 cmd/server 挂在根路径。
// 认证使用 HttpOnly Cookie 会话，配合自定义请求头做 CSRF 防护。
package httpapi

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ocicore/internal/auth"
	"ocicore/internal/billingsvc"
	"ocicore/internal/capacitysvc"
	"ocicore/internal/config"
	"ocicore/internal/cryptobox"
	"ocicore/internal/huntsvc"
	"ocicore/internal/i18n"
	"ocicore/internal/instancesvc"
	"ocicore/internal/jobsvc"
	"ocicore/internal/netguard"
	"ocicore/internal/notify"
	"ocicore/internal/ociclient"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
)

const (
	sessionCookie = "oci_session"

	// csrfHeader 是所有写操作必须携带的自定义头。
	//
	// 浏览器不允许跨源请求携带自定义头（除非目标站点显式开启 CORS 预检，
	// 而本服务从不开启），因此"存在该头"就等价于"请求来自本站脚本"。
	// 这比双提交 Cookie 更简单，且没有令牌同步问题。
	csrfHeader = "X-OCI-Tools"
	csrfValue  = "1"
)

// Deps 是构造 Server 所需的依赖。
//
// 用结构体而非位置参数：这一层会持续接入新的 service，
// 每加一个就改一次函数签名会让所有调用点跟着抖动。
type Deps struct {
	Store     *store.Store
	Config    config.Config
	Conns     *ociconn.Factory
	Instances *instancesvc.Service
}

// Server 持有依赖并注册路由。
type Server struct {
	st        *store.Store
	cfg       config.Config
	conns     *ociconn.Factory
	instances *instancesvc.Service
	bus       *instancesvc.Bus
	mux       *http.ServeMux
	logins    *attemptLimiter
	quotas    *quotaCache
	resources *resourcesCache
	notifier  *notify.Dispatcher
	hunter    *huntsvc.Service
	capacity  *capacitysvc.Service
	billing   *billingsvc.Service
	jobs      *jobsvc.Service
	started   time.Time

	// elevations 记录通过了危险操作复核的会话，见 danger.go。
	elevations *dangerElevations

	// setupMu 保护首次初始化引导令牌及其落盘路径。
	setupMu        sync.Mutex
	setupToken     string
	setupTokenPath string

	// sseHeartbeat 覆盖默认的 25 秒 SSE 心跳与会话复核周期，仅用于单元测试加速。
	sseHeartbeat time.Duration

	// testClientFor 仅用于单元测试替换 OCI 客户端工厂，生产环境恒为 nil。
	testClientFor func(context.Context, *store.Account) (*ociclient.Client, error)
}

// New 构造服务并注册全部路由。
func New(deps Deps) *Server {
	s := &Server{
		st:        deps.Store,
		cfg:       deps.Config,
		conns:     deps.Conns,
		instances: deps.Instances,
		mux:       http.NewServeMux(),
		logins:    newAttemptLimiter(5, 15*time.Minute),
		quotas:    newQuotaCache(),
		resources: newResourcesCache(),
		notifier:  notify.NewDispatcher(deps.Store, notify.WithAllowedNets(deps.Config.NotifyAllowedNets)),
		started:   time.Now(),

		elevations: newDangerElevations(),
	}
	if s.conns == nil {
		s.conns = ociconn.New(deps.Store)
	}
	if allowPriv, allowedNets, explicit := s.proxyGuardConfig(); explicit {
		s.conns.SetProxyGuard(allowPriv, allowedNets)
	}
	// 让后台的生命周期轮询也能推送通知（新实例就绪、账号凭据失效）。
	if s.instances != nil {
		s.bus = s.instances.Bus()
		s.instances.SetNotifier(s.notifier)
	}
	// 容量守候的调度器建在这里而不是 main：它要用到 notifier 与实例缓存，
	// 两者都只在 Server 里组装完整。
	s.capacity = capacitysvc.New(capacitysvc.Deps{
		Store: s.st, Conns: s.conns, OnChange: s.onCapacityChange,
	})
	// 账单只是按需查询，没有后台轮询，所以构造得比其余 service 简单。
	s.billing = billingsvc.New(billingsvc.Deps{Store: s.st, Conns: s.conns})
	// 长耗时操作（创建实例、换 IP、改配置……）放到后台跑，进度经 SSE 推送。
	s.jobs = jobsvc.New(jobsvc.Deps{Store: s.st, OnChange: s.onJobChange})
	s.jobs.Recover(context.Background())
	s.hunter = huntsvc.New(huntsvc.Deps{
		Store:    s.st,
		Conns:    s.conns,
		OnLaunch: s.onHuntLaunched,
		OnEvent:  s.onHuntEvent,
	})
	s.initSetupToken()
	s.routes()
	return s
}

func (s *Server) initSetupToken() {
	explicit := strings.TrimSpace(s.cfg.SetupToken)
	if explicit == "" && !s.cfg.ListensPublicly() {
		return
	}
	var tokenPath string
	if strings.TrimSpace(s.cfg.DataDir) != "" {
		tokenPath = filepath.Join(s.cfg.DataDir, "setup.token")
	}
	if s.st != nil {
		if count, err := s.st.CountUsers(context.Background()); err == nil && count > 0 {
			if tokenPath != "" {
				_ = os.Remove(tokenPath)
			}
			return
		}
	}

	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	s.setupTokenPath = tokenPath

	if explicit != "" {
		s.setupToken = explicit
		return
	}

	if tokenPath != "" {
		if raw, err := os.ReadFile(tokenPath); err == nil {
			if existing := strings.TrimSpace(string(raw)); existing != "" {
				s.setupToken = existing
				_ = cryptobox.TightenFilePermissions(tokenPath)
				slog.Warn("首次设置引导令牌已启用（监听非回环地址），完成初始化时需填入此令牌",
					"setup_token", s.setupToken, "file", tokenPath)
				return
			}
		}
	}

	generated, err := auth.NewToken()
	if err != nil {
		slog.Error("生成首次设置引导令牌失败", "err", err)
		return
	}
	s.setupToken = generated
	if tokenPath != "" {
		_ = os.MkdirAll(s.cfg.DataDir, 0o700)
		_ = cryptobox.TightenDirPermissions(s.cfg.DataDir)
		if err := os.WriteFile(tokenPath, []byte(generated+"\n"), 0o600); err != nil {
			slog.Warn("写入首次设置引导令牌文件失败", "path", tokenPath, "err", err)
		} else {
			_ = cryptobox.TightenFilePermissions(tokenPath)
		}
	}
	slog.Warn("首次设置引导令牌已生成（监听非回环地址），完成初始化时需填入此令牌",
		"setup_token", s.setupToken, "file", tokenPath)
}

func (s *Server) expectedSetupToken() string {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	return s.setupToken
}

func (s *Server) clearSetupToken() {
	s.setupMu.Lock()
	tokenPath := s.setupTokenPath
	s.setupToken = ""
	s.setupMu.Unlock()

	if tokenPath != "" {
		_ = os.Remove(tokenPath)
	}
}

func (s *Server) routes() {
	// 无需认证：存活探针、首次设置与登录。
	s.mux.HandleFunc("GET /api/healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /api/status", s.handleStatus)
	s.mux.HandleFunc("POST /api/setup", s.guard(s.handleSetup))
	s.mux.HandleFunc("POST /api/auth/login", s.guard(s.handleLogin))

	// 半登录即可访问：仅用于完成第二因子。
	s.mux.HandleFunc("POST /api/auth/totp/verify", s.guard(s.requireSession(s.handleTOTPVerify)))
	s.mux.HandleFunc("POST /api/auth/logout", s.guard(s.requireSession(s.handleLogout)))

	// 需要完整会话。
	//
	// 套了 s.danger 的接口对应前端 L2 / L3 确认框，「危险操作需重新验证 TOTP」
	// 打开时要求附带验证码。只在部分参数下才危险的接口（强制关机、批量操作、
	// 启停账号与轮换密钥、放宽策略的设置）在处理器里自己判断。
	s.mux.HandleFunc("GET /api/auth/me", s.requireAuth(s.handleMe))
	s.mux.HandleFunc("POST /api/auth/totp/setup", s.guard(s.requireAuth(s.handleTOTPSetup)))
	s.mux.HandleFunc("POST /api/auth/totp/enable", s.guard(s.requireAuth(s.handleTOTPEnable)))
	s.mux.HandleFunc("POST /api/auth/totp/disable", s.guard(s.requireAuth(s.handleTOTPDisable)))
	s.mux.HandleFunc("POST /api/auth/password", s.guard(s.requireAuth(s.handleChangePassword)))

	s.mux.HandleFunc("GET /api/accounts", s.requireAuth(s.handleListAccounts))
	s.mux.HandleFunc("POST /api/accounts", s.guard(s.requireAuth(s.handleCreateAccount)))
	s.mux.HandleFunc("GET /api/accounts/{id}", s.requireAuth(s.handleGetAccount))
	s.mux.HandleFunc("PATCH /api/accounts/{id}", s.guard(s.requireAuth(s.handleUpdateAccount)))
	s.mux.HandleFunc("DELETE /api/accounts/{id}", s.guard(s.requireAuth(s.danger(s.handleDeleteAccount))))
	s.mux.HandleFunc("POST /api/accounts/{id}/check", s.guard(s.requireAuth(s.handleCheckAccount)))
	s.mux.HandleFunc("GET /api/accounts/{id}/permissions", s.requireAuth(s.handleGetPermissions))
	s.mux.HandleFunc("POST /api/accounts/{id}/permissions", s.guard(s.requireAuth(s.handleCheckPermissions)))
	s.mux.HandleFunc("GET /api/accounts/{id}/regions", s.requireAuth(s.handleAccountRegions))
	s.mux.HandleFunc("GET /api/accounts/{id}/compartments", s.requireAuth(s.handleAccountCompartments))
	s.mux.HandleFunc("GET /api/accounts/{id}/cloud-audit", s.requireAuth(s.handleAccountCloudAudit))
	// 资源页：按账号汇总卷、公网 IP、控制台连接、VCN 与免费额度用量。只读。
	s.mux.HandleFunc("GET /api/accounts/{id}/resources", s.requireAuth(s.handleAccountResources))
	// 资源页的清理操作。删卷、释放保留 IP 不可恢复，走 danger 并要求回传名称；
	// 删控制台连接不丢数据，只要 confirm=true。
	s.mux.HandleFunc("DELETE /api/accounts/{id}/resources/volumes/{volumeId}", s.guard(s.requireAuth(s.danger(s.handleDeleteVolume))))
	s.mux.HandleFunc("DELETE /api/accounts/{id}/resources/public-ips/{ipId}", s.guard(s.requireAuth(s.danger(s.handleReleaseReservedIP))))
	s.mux.HandleFunc("DELETE /api/accounts/{id}/resources/console-connections/{connId}", s.guard(s.requireAuth(s.handleDeleteConsoleConnection)))

	// 添加账号抽屉的两个辅助接口：粘贴解析与保存前测试。
	s.mux.HandleFunc("POST /api/accounts/parse-config", s.guard(s.requireAuth(s.handleParseConfig)))
	s.mux.HandleFunc("POST /api/accounts/check-draft", s.guard(s.requireAuth(s.handleCheckDraft)))
	s.mux.HandleFunc("POST /api/accounts/check-draft/permissions", s.guard(s.requireAuth(s.handleCheckDraftPermissions)))

	s.mux.HandleFunc("GET /api/audit", s.requireAuth(s.handleListAudit))
	s.mux.HandleFunc("GET /api/audit/export", s.requireAuth(s.handleExportAudit))
	s.mux.HandleFunc("GET /api/regions", s.requireAuth(s.handleListRegions))

	// 实例管理。
	s.mux.HandleFunc("GET /api/instances", s.requireAuth(s.handleListInstances))
	s.mux.HandleFunc("GET /api/instances/{id}", s.requireAuth(s.handleGetInstance))
	s.mux.HandleFunc("POST /api/instances/sync", s.guard(s.requireAuth(s.handleSyncInstances)))
	s.mux.HandleFunc("POST /api/instances/{id}/actions/{action}", s.guard(s.requireAuth(s.handleInstanceAction)))
	s.mux.HandleFunc("PATCH /api/instances/{id}", s.guard(s.requireAuth(s.handleRenameInstance)))
	s.mux.HandleFunc("PATCH /api/instances/{id}/note", s.guard(s.requireAuth(s.handleSetInstanceNote)))
	s.mux.HandleFunc("POST /api/instances/{id}/reshape", s.guard(s.requireAuth(s.danger(s.handleReshapeInstance))))
	s.mux.HandleFunc("DELETE /api/instances/{id}", s.guard(s.requireAuth(s.danger(s.handleTerminateInstance))))
	s.mux.HandleFunc("POST /api/instances/{id}/replace-boot-volume", s.guard(s.requireAuth(s.danger(s.handleReplaceBootVolume))))
	s.mux.HandleFunc("POST /api/instances/{id}/dismiss-error", s.guard(s.requireAuth(s.handleDismissInstanceError)))

	s.mux.HandleFunc("POST /api/instances/{id}/console", s.guard(s.requireAuth(s.danger(s.handleCreateConsole))))
	s.mux.HandleFunc("POST /api/instances/bulk", s.guard(s.requireAuth(s.handleBulkAction)))
	s.mux.HandleFunc("POST /api/auth/sessions/revoke-all", s.guard(s.requireAuth(s.danger(s.handleRevokeSessions))))

	// 后台任务。长耗时操作提交后立刻返回 202 与任务快照，进度看这里。
	s.mux.HandleFunc("GET /api/jobs", s.requireAuth(s.handleListJobs))
	s.mux.HandleFunc("GET /api/jobs/{id}", s.requireAuth(s.handleGetJob))
	s.mux.HandleFunc("POST /api/jobs/{id}/cancel", s.guard(s.requireAuth(s.handleCancelJob)))
	s.mux.HandleFunc("DELETE /api/jobs/{id}", s.guard(s.requireAuth(s.handleDeleteJob)))
	s.mux.HandleFunc("POST /api/jobs/clear", s.guard(s.requireAuth(s.handleClearJobs)))

	// 实时事件流。SSE 单向推送足够，不需要 WebSocket 的双向能力。
	s.mux.HandleFunc("GET /api/events", s.requireAuth(s.handleEvents))

	// 网络。
	s.mux.HandleFunc("GET /api/network/vcns", s.requireAuth(s.handleListVcns))
	s.mux.HandleFunc("GET /api/network/subnets", s.requireAuth(s.handleListSubnets))
	s.mux.HandleFunc("GET /api/network/security-lists", s.requireAuth(s.handleListSecurityLists))
	s.mux.HandleFunc("PUT /api/network/security-lists/{id}", s.guard(s.requireAuth(s.danger(s.handleUpdateSecurityList))))
	s.mux.HandleFunc("GET /api/network/rule-templates", s.requireAuth(s.handleRuleTemplates))
	s.mux.HandleFunc("GET /api/network/public-ips", s.requireAuth(s.handleListPublicIPs))
	s.mux.HandleFunc("POST /api/network/reserved-ips", s.guard(s.requireAuth(s.handleCreateReservedIP)))
	s.mux.HandleFunc("POST /api/network/reserved-ips/{id}/unbind", s.guard(s.requireAuth(s.danger(s.handleUnbindReservedIP))))
	s.mux.HandleFunc("POST /api/network/ensure", s.guard(s.requireAuth(s.handleEnsureNetwork)))
	s.mux.HandleFunc("POST /api/instances/{id}/change-ip", s.guard(s.requireAuth(s.danger(s.handleChangePublicIP))))
	s.mux.HandleFunc("POST /api/instances/{id}/bind-reserved-ip", s.guard(s.requireAuth(s.danger(s.handleBindReservedIP))))
	s.mux.HandleFunc("POST /api/instances/{id}/switch-ephemeral-ip", s.guard(s.requireAuth(s.danger(s.handleSwitchEphemeralIP))))
	s.mux.HandleFunc("POST /api/instances/{id}/unassign-ip", s.guard(s.requireAuth(s.danger(s.handleUnassignPublicIP))))
	s.mux.HandleFunc("POST /api/instances/{id}/enable-ipv6", s.guard(s.requireAuth(s.danger(s.handleEnableIPv6))))
	s.mux.HandleFunc("DELETE /api/instances/{id}/ipv6", s.guard(s.requireAuth(s.danger(s.handleRemoveIPv6))))
	s.mux.HandleFunc("POST /api/instances/{id}/vnics/{vnicId}/ipv6", s.guard(s.requireAuth(s.danger(s.handleAddIPv6))))
	// 创建辅助私网 IP 不破坏已有网络，不走 danger；释放辅助私网 IP 会中断连接，走 danger。
	s.mux.HandleFunc("POST /api/instances/{id}/vnics/{vnicId}/private-ips", s.guard(s.requireAuth(s.handleCreateSecondaryPrivateIP)))
	s.mux.HandleFunc("DELETE /api/instances/{id}/vnics/{vnicId}/private-ips/{privateIpId}", s.guard(s.requireAuth(s.danger(s.handleDeleteSecondaryPrivateIP))))
	// 添加附属网卡只是多分配资源，不走 danger；分离会释放网卡上的公网 IP，不可找回，走 danger。
	s.mux.HandleFunc("POST /api/instances/{id}/vnics", s.guard(s.requireAuth(s.handleAttachVnic)))
	s.mux.HandleFunc("DELETE /api/instances/{id}/vnics/{attachmentId}", s.guard(s.requireAuth(s.danger(s.handleDetachVnic))))

	// 存储。
	s.mux.HandleFunc("GET /api/storage/boot-volumes", s.requireAuth(s.handleListBootVolumes))
	s.mux.HandleFunc("PATCH /api/storage/boot-volumes/{id}", s.guard(s.requireAuth(s.danger(s.handleUpdateBootVolume))))
	s.mux.HandleFunc("GET /api/storage/volumes", s.requireAuth(s.handleListVolumes))
	s.mux.HandleFunc("PATCH /api/storage/volumes/{id}", s.guard(s.requireAuth(s.danger(s.handleUpdateVolume))))
	s.mux.HandleFunc("POST /api/storage/boot-volume-attachments/detach", s.guard(s.requireAuth(s.danger(s.handleDetachBootVolume))))
	s.mux.HandleFunc("POST /api/storage/boot-volume-attachments/attach", s.guard(s.requireAuth(s.danger(s.handleAttachBootVolume))))
	// 数据盘挂载。救援模式要靠它把坏机器的引导卷挂到好机器上当普通盘改文件——
	// 上面那对 boot-volume-attachments 只能让卷当引导卷，改不了里面的东西。
	s.mux.HandleFunc("POST /api/storage/volume-attachments/attach", s.guard(s.requireAuth(s.danger(s.handleAttachVolume))))
	s.mux.HandleFunc("POST /api/storage/volume-attachments/detach", s.guard(s.requireAuth(s.danger(s.handleDetachVolume))))

	// 创建实例。
	s.mux.HandleFunc("GET /api/launch/shapes", s.requireAuth(s.handleListShapes))
	s.mux.HandleFunc("GET /api/launch/images", s.requireAuth(s.handleListImages))
	s.mux.HandleFunc("GET /api/launch/availability-domains", s.requireAuth(s.handleListADs))
	s.mux.HandleFunc("GET /api/launch/presets", s.requireAuth(s.handleLaunchPresets))
	s.mux.HandleFunc("POST /api/launch", s.guard(s.requireAuth(s.danger(s.handleLaunchInstance))))

	// 容量守候（抢机）。创建走 guard：它会持续调用 Oracle，
	// 属于需要二次确认的操作，和普通只读接口不是一个量级。
	s.mux.HandleFunc("GET /api/hunt", s.requireAuth(s.handleListHuntTasks))
	s.mux.HandleFunc("POST /api/hunt", s.guard(s.requireAuth(s.danger(s.handleCreateHuntTask))))
	s.mux.HandleFunc("POST /api/hunt/{id}/{action}", s.guard(s.requireAuth(s.handleSetHuntState)))
	s.mux.HandleFunc("DELETE /api/hunt/{id}", s.guard(s.requireAuth(s.danger(s.handleDeleteHuntTask))))

	// 容量监控。探测与增删监控项均为 POST 写/触发动作，一律走 guard 防跨站触发。
	s.mux.HandleFunc("GET /api/capacity", s.requireAuth(s.handleListCapacityWatches))
	s.mux.HandleFunc("POST /api/capacity/probe", s.guard(s.requireAuth(s.handleProbeCapacity)))
	s.mux.HandleFunc("POST /api/capacity", s.guard(s.requireAuth(s.handleCreateCapacityWatch)))
	s.mux.HandleFunc("POST /api/capacity/{id}/{action}", s.guard(s.requireAuth(s.handleSetCapacityWatchEnabled)))
	s.mux.HandleFunc("DELETE /api/capacity/{id}", s.guard(s.requireAuth(s.danger(s.handleDeleteCapacityWatch))))

	// 身份域密码策略。读是只读；写会改变整个租户的登录行为，走 guard。
	s.mux.HandleFunc("GET /api/accounts/{id}/password-policy", s.requireAuth(s.handleGetPasswordPolicy))
	s.mux.HandleFunc("PATCH /api/accounts/{id}/password-policy", s.guard(s.requireAuth(s.danger(s.handleUpdatePasswordPolicy))))

	// 代理池。导入、检测走 guard；修改、绑定、删除会影响账号出网链路，走 danger。
	s.mux.HandleFunc("GET /api/proxies", s.requireAuth(s.handleListProxies))
	s.mux.HandleFunc("POST /api/proxies/import", s.guard(s.requireAuth(s.handleImportProxies)))
	s.mux.HandleFunc("PATCH /api/proxies/{id}", s.guard(s.requireAuth(s.danger(s.handleUpdateProxy))))
	s.mux.HandleFunc("DELETE /api/proxies/{id}", s.guard(s.requireAuth(s.danger(s.handleDeleteProxy))))
	s.mux.HandleFunc("POST /api/proxies/bind", s.guard(s.requireAuth(s.danger(s.handleBindProxy))))
	s.mux.HandleFunc("POST /api/proxies/check", s.guard(s.requireAuth(s.handleCheckProxies)))
	s.mux.HandleFunc("POST /api/proxies/{id}/check", s.guard(s.requireAuth(s.handleCheckProxies)))

	// 账单。纯只读查询，不走 guard——它不改变任何东西。
	s.mux.HandleFunc("GET /api/billing", s.requireAuth(s.handleBilling))
	s.mux.HandleFunc("GET /api/billing/{id}", s.requireAuth(s.handleBillingDetail))
	s.mux.HandleFunc("GET /api/billing/{id}/egress", s.requireAuth(s.handleBillingEgress))

	// 配额与监控。
	s.mux.HandleFunc("GET /api/quota", s.requireAuth(s.handleQuota))
	s.mux.HandleFunc("GET /api/instances/{id}/metrics", s.requireAuth(s.handleInstanceMetrics))
	s.mux.HandleFunc("GET /api/instances/{id}/traffic", s.requireAuth(s.handleInstanceTraffic))

	// 通知与设置。
	s.mux.HandleFunc("GET /api/notifications/channels", s.requireAuth(s.handleListChannels))
	s.mux.HandleFunc("POST /api/notifications/channels", s.guard(s.requireAuth(s.handleCreateChannel)))
	s.mux.HandleFunc("PATCH /api/notifications/channels/{id}", s.guard(s.requireAuth(s.danger(s.handleUpdateChannel))))
	s.mux.HandleFunc("DELETE /api/notifications/channels/{id}", s.guard(s.requireAuth(s.danger(s.handleDeleteChannel))))
	s.mux.HandleFunc("POST /api/notifications/channels/{id}/test", s.guard(s.requireAuth(s.handleTestChannel)))
	s.mux.HandleFunc("GET /api/notifications/events", s.requireAuth(s.handleNotificationEvents))
	s.mux.HandleFunc("GET /api/settings", s.requireAuth(s.handleGetSettings))
	s.mux.HandleFunc("PATCH /api/settings", s.guard(s.requireAuth(s.handleUpdateSettings)))

	// 总览页数据。
	s.mux.HandleFunc("GET /api/overview", s.requireAuth(s.handleOverview))
}

// Handler 返回带全局中间件的处理器。
func (s *Server) Handler() http.Handler {
	return s.SecurityHeaders(withRequestID(s.withAccessLog(withLang(withRecover(s.mux)))))
}

// ServeHTTP 让 Server 本身可以作为 http.Handler 使用。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Handler().ServeHTTP(w, r)
}

// CloseEvents 关闭 SSE 事件总线，唤醒并结束所有活跃的 /api/events 长连接，
// 避免它们在优雅停机时拖住 http.Server.Shutdown。重复调用是幂等的。
func (s *Server) CloseEvents() {
	if s.bus != nil {
		s.bus.Close()
		return
	}
	if s.instances != nil && s.instances.Bus() != nil {
		s.instances.Bus().Close()
	}
}

// proxyGuardConfig 从 Server.cfg 提取代理拨号安全策略；仅在显式配置了 Addr 或 ProxyAllowedNets 时覆盖默认值，
// 保证零值 config.Config{} 的单测默认按本机回环处理。
func (s *Server) proxyGuardConfig() (allowPrivate bool, allowed []*net.IPNet, explicit bool) {
	if strings.TrimSpace(s.cfg.Addr) == "" && len(s.cfg.ProxyAllowedNets) == 0 {
		return true, nil, false
	}
	allow := s.cfg.AllowPrivateProxy
	if strings.TrimSpace(s.cfg.Addr) == "" {
		allow = true
	}
	return allow, netguard.PrefixesToIPNets(s.cfg.ProxyAllowedNets), true
}

// Wait 等待所有已提交的后台任务与在途异步通知排空，或直到 ctx 超时/取消。
func (s *Server) Wait(ctx context.Context) error {
	if s.jobs != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.jobs.Wait()
		}()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.notifier != nil {
		if err := s.notifier.Flush(ctx); err != nil {
			return err
		}
	}
	return nil
}

// SecurityHeaders 设置基础安全响应头（并在 HTTPS 连接上附加 HSTS）。
// 同时导出给 cmd/server 包裹顶层路由，确保前端 SPA 根路径 HTML 也带齐 CSP 与防点击劫持头。
func (s *Server) SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		// 面板是纯本地资源的 SPA，不需要加载任何外部资源。
		h.Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; "+
				"connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if s.isSecureRequest(r) {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// guard 是 CSRF 防护：所有写操作必须带上自定义头。
func (s *Server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(csrfHeader) != csrfValue {
			writeError(w, http.StatusForbidden, "csrf",
				i18n.M("api.csrf", csrfHeader))
			return
		}
		next(w, r)
	}
}

// ---- 会话上下文 ----

type ctxKey int

const (
	ctxKeySession ctxKey = iota
	ctxKeyUser
	ctxKeyToken
	ctxKeyRequestID
)

func sessionFrom(ctx context.Context) *store.Session {
	v, _ := ctx.Value(ctxKeySession).(*store.Session)
	return v
}

func userFrom(ctx context.Context) *store.User {
	v, _ := ctx.Value(ctxKeyUser).(*store.User)
	return v
}

func tokenFrom(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyToken).(string)
	return v
}

// loadSession 从 Cookie 还原会话与用户。
func (s *Server) loadSession(r *http.Request) (*store.Session, *store.User, string, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		return nil, nil, "", false
	}
	sess, err := s.st.GetSession(r.Context(), cookie.Value)
	if err != nil {
		return nil, nil, "", false
	}
	user, err := s.st.GetUser(r.Context(), sess.UserID)
	if err != nil {
		return nil, nil, "", false
	}
	return sess, user, cookie.Value, true
}

// requireSession 只要求会话存在，不要求已完成第二因子。
// 仅用于 TOTP 校验与登出这两个必须在"半登录"状态下可用的接口。
func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, user, token, ok := s.loadSession(r)
		if !ok {
			s.clearSessionCookie(w, r)
			writeError(w, http.StatusUnauthorized, "unauthenticated", i18n.M("api.login_required"))
			return
		}
		next(w, r.WithContext(withSession(r.Context(), sess, user, token)))
	}
}

// requireAuth 要求完整会话：已通过口令，且在启用了 TOTP 时也已通过第二因子。
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, user, token, ok := s.loadSession(r)
		if !ok {
			s.clearSessionCookie(w, r)
			writeError(w, http.StatusUnauthorized, "unauthenticated", i18n.M("api.login_required"))
			return
		}
		if user.TOTPEnabled && !sess.TOTPVerified {
			writeError(w, http.StatusUnauthorized, "totp_required", i18n.M("api.totp_required"))
			return
		}

		// 滑动续期：仅对已完成认证的完整会话生效，且仅在剩余有效期不足 3/4 时落库，
		// 避免轮询与并发 GET 请求每次都争抢 SQLite 写锁。
		if s.cfg.SessionTTL > 0 && time.Until(sess.ExpiresAt) < s.cfg.SessionTTL*3/4 {
			if err := s.st.TouchSession(r.Context(), token, s.cfg.SessionTTL); err != nil {
				// 续期失败不影响本次请求，交给下一次重试。
				_ = err
			}
		}
		next(w, r.WithContext(withSession(r.Context(), sess, user, token)))
	}
}

func withSession(ctx context.Context, sess *store.Session, user *store.User, token string) context.Context {
	ctx = context.WithValue(ctx, ctxKeySession, sess)
	ctx = context.WithValue(ctx, ctxKeyUser, user)
	return context.WithValue(ctx, ctxKeyToken, token)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	s.setSessionCookieWithTTL(w, r, token, s.cfg.SessionTTL)
}

func (s *Server) setSessionCookieWithTTL(w http.ResponseWriter, r *http.Request, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isSecureRequest(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isSecureRequest(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// ---- 登录失败限流 ----

// maxLimiterBuckets 限制内存限流桶的最大键数，防止伪造来源 IP 耗尽进程内存。
const maxLimiterBuckets = 10_000

// attemptLimiter 是按维度键（来源 IP、用户 ID、半会话指纹等）的固定窗口计数器。
//
// 单机部署、单用户场景下，固定窗口足够挡住暴力破解，
// 不值得为此引入更复杂的滑动窗口或外部存储。
type attemptLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	maxKeys int
	buckets map[string]*bucket
}

type bucket struct {
	count     int
	resetAt   time.Time
	lastTouch time.Time
}

func newAttemptLimiter(max int, window time.Duration) *attemptLimiter {
	return &attemptLimiter{
		max:     max,
		window:  window,
		maxKeys: maxLimiterBuckets,
		buckets: make(map[string]*bucket),
	}
}

// Reserve 在请求进入时预占一次尝试额度，返回是否放行与预占后的剩余次数。
//
// 额度必须在校验之前扣：以前是先 Allow 只看计数、校验失败后才 Fail 加一，
// 进行中的请求不占额度，首批 Argon2 算完之前同一 IP 能放进任意多个请求。
// 现在每次进入都算一次尝试，成功后由 Reset 清零。
func (l *attemptLimiter) Reserve(key string) (allowed bool, remaining int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	l.pruneLocked(now)

	b, ok := l.buckets[key]
	if !ok || now.After(b.resetAt) {
		if !ok && l.maxKeys > 0 && len(l.buckets) >= l.maxKeys {
			l.evictForInsertLocked(now)
		}
		b = &bucket{resetAt: now.Add(l.window)}
		l.buckets[key] = b
	}
	b.lastTouch = now

	if b.count >= l.max {
		return false, 0
	}
	b.count++
	return true, l.max - b.count
}

// Reset 在校验成功后清除计数。
func (l *attemptLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, key)
}

// pruneLocked 清理长期不活跃的条目，防止 map 无限增长。
func (l *attemptLimiter) pruneLocked(now time.Time) {
	if len(l.buckets) < 128 {
		return
	}
	for key, b := range l.buckets {
		if now.Sub(b.lastTouch) > 2*l.window {
			delete(l.buckets, key)
		}
	}
}

// evictForInsertLocked 在达到 maxKeys 上限时先淘汰已过窗口的条目，仍满则淘汰最久未触碰的条目。
func (l *attemptLimiter) evictForInsertLocked(now time.Time) {
	for key, b := range l.buckets {
		if now.After(b.resetAt) {
			delete(l.buckets, key)
		}
	}
	if len(l.buckets) < l.maxKeys {
		return
	}
	var (
		oldestKey  string
		oldestTime time.Time
		first      = true
	)
	for key, b := range l.buckets {
		if first || b.lastTouch.Before(oldestTime) {
			oldestKey = key
			oldestTime = b.lastTouch
			first = false
		}
	}
	if !first {
		delete(l.buckets, oldestKey)
	}
}
