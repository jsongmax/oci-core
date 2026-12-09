// Command server 是 OCI Core 的单二进制服务：HTTP 接口 + 嵌入式前端。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"ocicore/internal/config"
	"ocicore/internal/cryptobox"
	"ocicore/internal/httpapi"
	"ocicore/internal/i18n"
	"ocicore/internal/instancesvc"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
	"ocicore/internal/web"
)

// version 由构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

func main() {
	slog.SetDefault(newLogger(os.Stderr, "info", "text"))

	if err := run(); err != nil {
		var se *shutdownError
		if errors.As(err, &se) {
			slog.Error("服务关闭超时或出错", "err", se.err)
		} else {
			slog.Error("启动失败", "err", err)
		}
		os.Exit(1)
	}
}

// shutdownError 区分停机排空阶段的超时/错误与启动期失败，避免停机超时被误记为"启动失败"。
type shutdownError struct {
	err error
}

func (e *shutdownError) Error() string { return e.err.Error() }
func (e *shutdownError) Unwrap() error { return e.err }

func newLogger(w io.Writer, levelStr, formatStr string) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}

	opts := &slog.HandlerOptions{
		Level: level,
		// 错误信息里可能带消息信封（见 internal/i18n），日志里按默认语言展开成可读文字。
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch v := a.Value.Any().(type) {
			case string:
				if i18n.Contains(v) {
					return slog.String(a.Key, i18n.Render(i18n.Default, v))
				}
			case error:
				if i18n.Contains(v.Error()) {
					return slog.String(a.Key, i18n.Message(i18n.Default, v))
				}
			}
			return a
		},
	}
	if strings.EqualFold(strings.TrimSpace(formatStr), "json") {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

func run() error {
	httpapi.Version = version

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	slog.SetDefault(newLogger(os.Stderr, cfg.LogLevel, cfg.LogFormat))

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("创建数据目录失败: %w", err)
	}
	if err := cryptobox.TightenDirPermissions(cfg.DataDir); err != nil {
		slog.Warn("收紧数据目录权限失败", "dir", cfg.DataDir, "err", err)
	}

	// 主密钥优先取环境变量，便于容器化部署时由外部密钥管理注入；
	// 其次取 OCICORE_MASTER_KEY_FILE 指定的文件，未提供则回落到数据目录下的密钥文件。
	var masterKey []byte
	if cfg.MasterKeyHex != "" {
		if masterKey, err = cryptobox.DecodeKey(cfg.MasterKeyHex); err != nil {
			return err
		}
		slog.Info("主密钥来自环境变量", "var", "OCICORE_MASTER_KEY（或兼容的 OCI_TOOLS_MASTER_KEY）")
	} else {
		keyPath := cfg.MasterKeyPath()
		if masterKey, err = cryptobox.LoadOrCreateMasterKey(keyPath); err != nil {
			return err
		}
		slog.Info("主密钥文件就绪", "path", keyPath)
		if cfg.MasterKeyInsideDataDir() {
			slog.Warn("主密钥文件与数据库位于同一数据目录内，建议通过 OCICORE_MASTER_KEY 或 OCICORE_MASTER_KEY_FILE 分离存放",
				"path", keyPath, "data_dir", cfg.DataDir)
		}
	}

	box, err := cryptobox.New(masterKey)
	if err != nil {
		return err
	}

	st, err := store.Open(cfg.DBPath(), box)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := cryptobox.TightenSQLitePermissions(cfg.DBPath()); err != nil {
		slog.Warn("收紧数据库文件权限失败", "path", cfg.DBPath(), "err", err)
	}

	if err := warnOnFirstRun(st, cfg); err != nil {
		return err
	}

	conns := ociconn.New(st)
	instances := instancesvc.New(st, conns, instancesvc.NewBus())

	api := httpapi.New(httpapi.Deps{
		Store:     st,
		Config:    cfg,
		Conns:     conns,
		Instances: instances,
	})
	handler, err := buildHandler(api, cfg)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	settings, err := st.Settings(ctx)
	if err != nil {
		return err
	}

	var bgWG sync.WaitGroup
	runLoop := func(fn func(context.Context)) {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			fn(ctx)
		}()
	}

	runLoop(func(ctx context.Context) { purgeSessionsPeriodically(ctx, st) })
	// 定期复查凭据。间隔从设置里读，改动一分钟内生效，不需要重启。
	runLoop(api.RunAccountChecker)
	runLoop(api.RunAuditPruner)
	// 容量守候。调度器只看持久化的 next_at，重启后退避进度原样恢复——
	// 只存内存的话每次重启都把退避清零，等于变相提高了对 Oracle 的请求频率。
	runLoop(api.RunHunter)
	runLoop(api.RunCapacityMonitor)

	// 进程重启会丢掉内存里的轮询协程。不恢复的话，那些停在"关机中"的行
	// 要等到下一轮全量同步才会更新，用户会以为界面卡死了。
	instances.ResumeWatches(ctx)
	instances.StartBackgroundSync(ctx, time.Duration(settings.SyncIntervalMinutes)*time.Minute)

	errCh := make(chan error, 1)
	go func() {
		slog.Info("服务已启动", "addr", cfg.Addr, "version", version, "data", cfg.DataDir)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		stop()
		api.CloseEvents()
		drainCtx, cancelDrain := context.WithTimeout(context.Background(), 3*time.Second)
		_ = api.Wait(drainCtx)
		_ = waitInstancesContext(drainCtx, instances)
		_ = waitGroupContext(drainCtx, &bgWG)
		cancelDrain()
		return err
	case <-ctx.Done():
		slog.Info("收到退出信号，正在关闭")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. 先关闭 SSE 事件总线，唤醒所有活跃的 /api/events 连接退出，避免卡死 srv.Shutdown。
	api.CloseEvents()

	// 2. 停止接收新 HTTP 连接并等待在途请求返回。
	var shutdownErrs []error
	if err := srv.Shutdown(shutdownCtx); err != nil {
		shutdownErrs = append(shutdownErrs, fmt.Errorf("HTTP 服务关闭: %w", err))
	}

	// 3. 在 defer st.Close() 关闭 SQLite 之前，等待后台任务、实例轮询协程与所有后台循环排空。
	if err := api.Wait(shutdownCtx); err != nil {
		shutdownErrs = append(shutdownErrs, fmt.Errorf("等待后台任务排空: %w", err))
	}
	if err := waitInstancesContext(shutdownCtx, instances); err != nil {
		shutdownErrs = append(shutdownErrs, fmt.Errorf("等待实例轮询协程退出: %w", err))
	}
	if err := waitGroupContext(shutdownCtx, &bgWG); err != nil {
		shutdownErrs = append(shutdownErrs, fmt.Errorf("等待后台循环退出: %w", err))
	}
	if len(shutdownErrs) > 0 {
		return &shutdownError{err: errors.Join(shutdownErrs...)}
	}
	return nil
}

func waitInstancesContext(ctx context.Context, instances *instancesvc.Service) error {
	if instances == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		instances.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func waitGroupContext(ctx context.Context, wg *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		wg.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// warnOnFirstRun 在首次运行与公网监听时给出明确提示。
//
// 这个面板持有全部 Oracle 租户的完整控制权，暴露在公网上等同于把
// 所有云账号的钥匙挂在门口。默认只听回环，用户改成公网时必须知情。
func warnOnFirstRun(st *store.Store, cfg config.Config) error {
	count, err := st.CountUsers(context.Background())
	if err != nil {
		return err
	}
	if count == 0 {
		slog.Info("尚未初始化，请在浏览器中打开面板完成首次设置")
	}
	if cfg.ListensPublicly() {
		slog.Warn("正在监听非回环地址，本面板持有全部 Oracle 租户的控制权，" +
			"请务必置于 TLS 反向代理之后，并确认已启用两步验证")
	}
	return nil
}

// buildHandler 把 API 与前端资源组合成一个处理器。
//
// 配置了 StaticDir 就用磁盘上的目录，否则用编译时嵌入的产物。
// 前者是给前端开发用的：改完 vite build 一下就能看到效果，不用重编 Go。
func buildHandler(api *httpapi.Server, cfg config.Config) (http.Handler, error) {
	var assets fs.FS
	if cfg.StaticDir != "" {
		slog.Info("使用磁盘上的前端资源", "dir", cfg.StaticDir)
		assets = os.DirFS(cfg.StaticDir)
	} else {
		embedded, err := web.FS()
		if err != nil {
			return nil, err
		}
		assets = embedded
	}
	fileServer := http.FileServer(http.FS(assets))

	mux := http.NewServeMux()
	mux.Handle("/api/", api.Handler())
	mux.Handle("/", spaHandler(assets, fileServer))
	return api.SecurityHeaders(mux), nil
}

// spaHandler 提供静态资源，并把未匹配的路径回落到 index.html，
// 让前端路由（/accounts、/instances 等）在直接访问时也能正常渲染。
func spaHandler(assets fs.FS, fileServer http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		if _, err := fs.Stat(assets, path); err == nil {
			fileServer.ServeHTTP(w, r)
			return
		}
		// 未知路径一律交给 SPA 处理。带扩展名的请求例外——
		// 那是真的找不到资源，回落 HTML 只会让调试更困难。
		if strings.Contains(pathBase(path), ".") {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		fileServer.ServeHTTP(w, r2)
	})
}

func pathBase(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

// purgeSessionsPeriodically 在启动时及随后每小时清理过期会话，避免表无限增长。
func purgeSessionsPeriodically(ctx context.Context, st *store.Store) {
	purgeOnce := func() {
		if n, err := st.PurgeExpiredSessions(ctx); err != nil {
			if ctx.Err() == nil {
				slog.Warn("清理过期会话失败", "err", err)
			}
		} else if n > 0 {
			slog.Info("已清理过期会话", "count", n)
		}
	}
	purgeOnce()

	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			purgeOnce()
		}
	}
}
