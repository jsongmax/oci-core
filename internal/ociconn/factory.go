// Package ociconn 按账号构建 OCI 客户端。
//
// 独立成包是为了让 httpapi 与各个 service 共用同一条建连路径——
// 私钥解密只发生在这里一处，便于审计。
package ociconn

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

// Option 定制 Factory（例如在离线测试中注入自定义传输层）。
type Option func(*Factory)

// WithTransport 替换直连账号所使用的底层 HTTP 传输层，仅供测试拦截出站请求。
func WithTransport(rt http.RoundTripper) Option {
	return func(f *Factory) { f.transport = rt }
}

// WithProxyGuard 显式指定账号代理拨号是否放行回环/私网地址以及额外放行网段。
// 无论 allowPrivate 为何值，云元数据（169.254.0.0/16、fe80::/10）、未指定地址（0.0.0.0/8、::）与组播/广播始终被拦截。
func WithProxyGuard(allowPrivate bool, allowed []*net.IPNet) Option {
	return func(f *Factory) {
		f.SetProxyGuard(allowPrivate, allowed)
	}
}

// Factory 按账号 ID 产出 OCI 客户端，并缓存已建好的客户端。
//
// 缓存的意义不在于省内存，而在于避免每次请求都做一次 RSA 私钥解析——
// 那是毫秒级开销，跨账号聚合时会被放大几十倍。
type Factory struct {
	st *store.Store

	mu        sync.RWMutex
	cache     map[string]*cacheEntry
	buildMu   sync.Mutex
	inflight  map[string]*inflightBuild
	timeout   time.Duration
	transport http.RoundTripper
	onBuild   func(accountID string)

	guardMu      sync.RWMutex
	guardSet     bool
	allowPrivate bool
	allowedNets  []*net.IPNet

	// limiter 由所有账号的客户端共享，是唯一能拦住跨账号并发总量的地方。
	// 各操作内部的信号量只管自己那次操作的扇出，管不住彼此叠加。
	limiter *ociclient.Limiter
}

type inflightBuild struct {
	done   chan struct{}
	client *ociclient.Client
	err    error
}

type cacheEntry struct {
	client *ociclient.Client
	// updatedAt 取自账号行，账号被改过（例如轮换密钥）就作废重建。
	updatedAt      time.Time
	proxyID        string
	proxyUpdatedAt time.Time
}

// New 创建工厂。
func New(st *store.Store, opts ...Option) *Factory {
	f := &Factory{
		st:       st,
		cache:    make(map[string]*cacheEntry),
		inflight: make(map[string]*inflightBuild),
		timeout:  30 * time.Second,
		limiter:  ociclient.NewLimiter(ociclient.DefaultGlobalConcurrency),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(f)
		}
	}
	return f
}

func (f *Factory) checkProxyNoEvict(ctx context.Context, acc *store.Account) (string, time.Time, error) {
	proxyID, err := f.st.AccountProxyID(ctx, acc.ID)
	if err != nil {
		return "", time.Time{}, err
	}
	if proxyID == "" {
		return "", time.Time{}, nil
	}
	p, err := f.st.GetProxy(ctx, proxyID)
	if err != nil {
		return "", time.Time{}, i18n.Wrap(err, "conn.proxy_unavailable", acc.Alias)
	}
	if !p.Enabled {
		return "", time.Time{}, i18n.Wrap(store.ErrProxyDisabled, "conn.proxy_disabled", acc.Alias)
	}
	return proxyID, p.UpdatedAt, nil
}

func (f *Factory) cachedMatch(acc *store.Account, proxyID string, proxyUpdatedAt time.Time) *ociclient.Client {
	f.mu.RLock()
	entry, ok := f.cache[acc.ID]
	f.mu.RUnlock()
	if ok && entry.updatedAt.Equal(acc.UpdatedAt) &&
		entry.proxyID == proxyID &&
		(proxyID == "" || entry.proxyUpdatedAt.Equal(proxyUpdatedAt)) {
		return entry.client
	}
	return nil
}

// For 返回某账号的客户端。账号或所绑代理自上次建连后被修改、停用时会自动作废重建或失败关闭；
// 并发冷启动建连按账号单飞合并，并在写入缓存前加锁复核账号仍存在且版本未变。
func (f *Factory) For(ctx context.Context, acc *store.Account) (*ociclient.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	proxyID, proxyUpdatedAt, err := f.checkProxyNoEvict(ctx, acc)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			f.Invalidate(acc.ID)
		}
		return nil, err
	}

	if c := f.cachedMatch(acc, proxyID, proxyUpdatedAt); c != nil {
		return c, nil
	}

	f.buildMu.Lock()
	if c := f.cachedMatch(acc, proxyID, proxyUpdatedAt); c != nil {
		f.buildMu.Unlock()
		return c, nil
	}
	if call, exists := f.inflight[acc.ID]; exists {
		f.buildMu.Unlock()
		select {
		case <-call.done:
			return call.client, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &inflightBuild{done: make(chan struct{})}
	f.inflight[acc.ID] = call
	f.buildMu.Unlock()

	defer func() {
		f.buildMu.Lock()
		delete(f.inflight, acc.ID)
		f.buildMu.Unlock()
		close(call.done)
	}()

	buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	client, err := f.build(buildCtx, acc)
	if f.onBuild != nil {
		f.onBuild(acc.ID)
	}
	if err != nil {
		call.err = err
		return nil, err
	}

	// 写入缓存前在写锁下复核库内账号行：若建连期间账号已被删除或凭据/代理已被轮换，
	// 绝不能把已删除或陈旧的客户端重新塞回缓存。
	f.mu.Lock()
	freshAcc, checkErr := f.st.GetAccount(buildCtx, acc.ID)
	if checkErr != nil {
		old := f.cache[acc.ID]
		delete(f.cache, acc.ID)
		f.mu.Unlock()
		client.Close()
		if old != nil && old.client != nil {
			old.client.Close()
		}
		call.err = checkErr
		return nil, checkErr
	}
	freshProxyID, freshProxyUpdatedAt, proxyErr := f.checkProxyNoEvict(buildCtx, freshAcc)
	if proxyErr != nil {
		old := f.cache[acc.ID]
		delete(f.cache, acc.ID)
		f.mu.Unlock()
		client.Close()
		if old != nil && old.client != nil {
			old.client.Close()
		}
		call.err = proxyErr
		return nil, proxyErr
	}
	if !freshAcc.UpdatedAt.Equal(acc.UpdatedAt) ||
		freshProxyID != proxyID ||
		(freshProxyID != "" && !freshProxyUpdatedAt.Equal(proxyUpdatedAt)) {
		f.mu.Unlock()
		client.Close()

		rebuilt, rbErr := f.build(buildCtx, freshAcc)
		if f.onBuild != nil {
			f.onBuild(freshAcc.ID)
		}
		if rbErr != nil {
			call.err = rbErr
			return nil, rbErr
		}

		f.mu.Lock()
		latestAcc, lErr := f.st.GetAccount(buildCtx, acc.ID)
		lProxyID, lProxyUpdated, lpErr := f.checkProxyNoEvict(buildCtx, freshAcc)
		if lErr != nil || lpErr != nil {
			old := f.cache[acc.ID]
			delete(f.cache, acc.ID)
			f.mu.Unlock()
			rebuilt.Close()
			if old != nil && old.client != nil {
				old.client.Close()
			}
			if lErr != nil {
				call.err = lErr
				return nil, lErr
			}
			call.err = lpErr
			return nil, lpErr
		}
		if latestAcc.UpdatedAt.Equal(freshAcc.UpdatedAt) &&
			lProxyID == freshProxyID &&
			(lProxyID == "" || lProxyUpdated.Equal(freshProxyUpdatedAt)) {
			old := f.cache[acc.ID]
			f.cache[acc.ID] = &cacheEntry{
				client:         rebuilt,
				updatedAt:      freshAcc.UpdatedAt,
				proxyID:        freshProxyID,
				proxyUpdatedAt: freshProxyUpdatedAt,
			}
			f.mu.Unlock()
			if old != nil && old.client != nil && old.client != rebuilt {
				old.client.Close()
			}
		} else {
			f.mu.Unlock()
		}
		call.client = rebuilt
		return rebuilt, nil
	}

	old := f.cache[acc.ID]
	f.cache[acc.ID] = &cacheEntry{
		client:         client,
		updatedAt:      acc.UpdatedAt,
		proxyID:        proxyID,
		proxyUpdatedAt: proxyUpdatedAt,
	}
	f.mu.Unlock()
	if old != nil && old.client != nil && old.client != client {
		old.client.Close()
	}
	call.client = client
	return client, nil
}

// ForID 按账号 ID 取客户端。
func (f *Factory) ForID(ctx context.Context, accountID string) (*ociclient.Client, *store.Account, error) {
	acc, err := f.st.GetAccount(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	client, err := f.For(ctx, acc)
	if err != nil {
		return nil, acc, err
	}
	return client, acc, nil
}

// Invalidate 丢弃某账号的缓存客户端并释放其空闲连接。账号被删除或密钥轮换后应调用。
func (f *Factory) Invalidate(accountID string) {
	f.mu.Lock()
	old := f.cache[accountID]
	delete(f.cache, accountID)
	f.mu.Unlock()
	if old != nil && old.client != nil {
		old.client.Close()
	}
}

// SetProxyGuard 更新工厂新建代理客户端时使用的拨号守卫策略，并清空已有缓存以便新策略即时生效。
func (f *Factory) SetProxyGuard(allowPrivate bool, allowed []*net.IPNet) {
	f.guardMu.Lock()
	f.guardSet = true
	f.allowPrivate = allowPrivate
	f.allowedNets = allowed
	f.guardMu.Unlock()

	f.mu.Lock()
	old := f.cache
	f.cache = make(map[string]*cacheEntry)
	f.mu.Unlock()
	for _, e := range old {
		if e != nil && e.client != nil {
			e.client.Close()
		}
	}
}

func (f *Factory) resolveProxyGuard() (bool, []*net.IPNet) {
	f.guardMu.RLock()
	set, allow, nets := f.guardSet, f.allowPrivate, f.allowedNets
	f.guardMu.RUnlock()
	if set {
		return allow, nets
	}
	return ociclient.DefaultProxyGuard()
}

func (f *Factory) build(ctx context.Context, acc *store.Account) (*ociclient.Client, error) {
	// 这是全项目唯一的私钥解密入口。返回的凭据只喂给 ociclient，
	// 绝不进入日志、错误信息或 HTTP 响应。
	creds, err := f.st.Credentials(ctx, acc.ID)
	if err != nil {
		return nil, err
	}

	opts := []ociclient.Option{ociclient.WithLimiter(f.limiter)}

	proxyURL, err := f.proxyFor(ctx, acc)
	if err != nil {
		return nil, err
	}
	if proxyURL != "" {
		u, err := url.Parse(proxyURL)
		if err != nil || u.Host == "" {
			if err == nil {
				err = errors.New("missing proxy host")
			}
			return nil, i18n.Wrap(err, "conn.proxy_invalid", acc.Alias)
		}
		// 用 ociclient 那份带 8 秒拨号超时与 netguard.ProxyControl 边界守卫的传输层，
		// 而不是 http.DefaultTransport —— 既避免不通的代理一路挂满 30 秒总超时，
		// 也彻底拦截指向云元数据（169.254.0.0/16）、未指定地址或未授权私网的代理目标。
		allowPrivate, allowedNets := f.resolveProxyGuard()
		transport := ociclient.NewProxyTransport(u, allowPrivate, allowedNets)
		opts = append(opts, ociclient.WithHTTPClient(&http.Client{
			Transport: transport,
			Timeout:   f.timeout,
		}))
	} else if f.transport != nil {
		opts = append(opts, ociclient.WithHTTPClient(&http.Client{
			Transport: f.transport,
			Timeout:   f.timeout,
		}))
	}
	return ociclient.New(creds, opts...)
}

// proxyFor 取该账号要走的代理地址，未绑定时返回空串（本机直连）。
//
// 这里**不做任何失败回落**：代理解不开或取不到就直接报错，让调用失败。
// 静默回落直连等于在用户不知情的时候把网络隔离撤了，而且恰好发生在
// 代理出问题、他最没在看的时候——用代理的全部目的就是不要那样。
func (f *Factory) proxyFor(ctx context.Context, acc *store.Account) (string, error) {
	proxyID, err := f.st.AccountProxyID(ctx, acc.ID)
	if err != nil {
		return "", err
	}
	if proxyID == "" {
		// 兜底：代理升级成独立实体之前，地址直接存在账号行上。
		// 启动迁移会把它搬进 proxies 表；迁不过去的（例如出口与别的账号冲突）
		// 以密文留在原字段，这里解密后照用，不静默改成直连。
		return f.st.LegacyProxyURL(ctx, acc.ID)
	}
	u, err := f.st.ProxyURL(ctx, proxyID)
	if err != nil {
		if errors.Is(err, store.ErrProxyDisabled) {
			return "", i18n.Wrap(err, "conn.proxy_disabled", acc.Alias)
		}
		return "", i18n.Wrap(err, "conn.proxy_unavailable", acc.Alias)
	}
	return u, nil
}
