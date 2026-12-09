package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
	"ocicore/internal/store"
)

// quotaTTL 是配额结果的缓存时长。
//
// 配额变化很慢（只有创建/删除资源时才变），但每次查询要发 3–4 个 API 调用。
// 缓存 5 分钟能让配额面板秒开，代价是刚创建完实例时可能看到旧数字——
// 这点延迟远比每次刷新都等两秒可接受。
const (
	quotaTTL             = 5 * time.Minute
	maxQuotaCacheEntries = 256
)

// QuotaItem 是一项配额的用量。
type QuotaItem struct {
	// Key 是稳定的语义标识（ocpu/memory/block/micro），前端按它取值。
	//
	// 前端一度直接匹配 Name 里的 OCI 限额名，结果限额名一改就整片显示成
	// 0/0——而且不报错，看起来像"配额真的是零"。Key 把这层耦合切断。
	Key   string `json:"key"`
	Name  string `json:"name"`
	Label string `json:"label"`
	Used  int64  `json:"used"`
	Limit int64  `json:"limit"`
	// Known 为 false 表示这项配额没查到（权限不足或该区域不支持）。
	// 前端应显示"未知"而不是"0"——把未知画成 0 会让用户以为还有额度。
	Known bool `json:"known"`
	// Error 记录查不到的原因。静默吞掉会让"没权限"和"配额真的是 0"
	// 长得一模一样，排障时无从下手。
	Error string `json:"error,omitempty"`
	// Unlimited 表示这项没有实际上限。
	//
	// 升级号（PAYG）的 ARM 限额，Oracle 返回的是 100000000——一亿核。
	// 那不是真实上限，是"不限"的哨兵值。照着画进度条永远是 0%，
	// 还会把"2 / 100000000 OCPU"这么长一串塞进卡片，把整行挤散。
	Unlimited bool `json:"unlimited"`
}

// unlimitedThreshold 是判定"哨兵值"的门槛。
//
// 取一百万：真实的服务限额都在几十到几千的量级，没有哪个租户会有
// 一百万个 OCPU 或一百万 GB 内存。用门槛而不是精确匹配 100000000，
// 是因为 Oracle 未必在每个服务上都用同一个数。
const unlimitedThreshold int64 = 1_000_000

// AccountQuota 是一个账号的配额汇总。
type AccountQuota struct {
	AccountID string      `json:"accountId"`
	Region    string      `json:"region"`
	Items     []QuotaItem `json:"items"`
	Error     string      `json:"error,omitempty"`
	FetchedAt time.Time   `json:"fetchedAt"`
}

type quotaFlight struct {
	done      chan struct{}
	val       AccountQuota
	cacheable bool
}

// quotaCache 是带并发归并（singleflight）、容量上限与过期清理的进程内配额缓存。
type quotaCache struct {
	mu       sync.Mutex
	entries  map[string]*AccountQuota
	inflight map[string]*quotaFlight
	maxKeys  int
}

func newQuotaCache() *quotaCache {
	return &quotaCache{
		entries:  make(map[string]*AccountQuota),
		inflight: make(map[string]*quotaFlight),
		maxKeys:  maxQuotaCacheEntries,
	}
}

func (c *quotaCache) get(key string) (*AccountQuota, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if time.Since(entry.FetchedAt) > quotaTTL {
		delete(c.entries, key)
		return nil, false
	}
	return entry, true
}

func (c *quotaCache) invalidate(accountID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := accountID + "|"
	for k := range c.entries {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		}
	}
}

func (c *quotaCache) put(key string, q *AccountQuota) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.evictLocked(now, key)
	cp := *q
	c.entries[key] = &cp
}

func (c *quotaCache) evictLocked(now time.Time, incomingKey string) {
	for k, e := range c.entries {
		if now.Sub(e.FetchedAt) > quotaTTL {
			delete(c.entries, k)
		}
	}
	if _, exists := c.entries[incomingKey]; exists || c.maxKeys <= 0 || len(c.entries) < c.maxKeys {
		return
	}
	var (
		oldestKey  string
		oldestTime time.Time
		first      = true
	)
	for k, e := range c.entries {
		if first || e.FetchedAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = e.FetchedAt
			first = false
		}
	}
	if !first {
		delete(c.entries, oldestKey)
	}
}

func (c *quotaCache) do(ctx context.Context, key string, refresh bool, fn func() (AccountQuota, bool)) (AccountQuota, bool) {
	c.mu.Lock()
	if !refresh {
		if entry, ok := c.entries[key]; ok {
			if time.Since(entry.FetchedAt) <= quotaTTL {
				cp := *entry
				c.mu.Unlock()
				return cp, true
			}
			delete(c.entries, key)
		}
	}
	if flight, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-flight.done:
			return flight.val, flight.cacheable
		case <-ctx.Done():
			return AccountQuota{Error: ctx.Err().Error()}, false
		}
	}
	flight := &quotaFlight{done: make(chan struct{})}
	c.inflight[key] = flight
	c.mu.Unlock()

	val, cacheable := fn()
	if cacheable && val.Error == "" {
		c.put(key, &val)
	}

	c.mu.Lock()
	flight.val = val
	flight.cacheable = cacheable
	delete(c.inflight, key)
	close(flight.done)
	c.mu.Unlock()
	return val, cacheable
}

// quotaSpecs 是要查询的配额项。
//
// 只查免费额度用户真正关心的这几项：全量拉限额定义会返回上百条，
// 绝大多数与这个工具的使用场景无关。
var quotaSpecs = []struct {
	key     string
	service string
	limit   string
	label   string
	scope   ociclient.LimitScope
}{
	{"ocpu", ociclient.LimitServiceCompute, ociclient.LimitARMCores, "ARM OCPU", ociclient.ScopeRegion},
	{"memory", ociclient.LimitServiceCompute, ociclient.LimitARMMemory, i18n.M("api.quota.arm_mem"), ociclient.ScopeRegion},
	{"micro", ociclient.LimitServiceCompute, ociclient.LimitE2MicroVMs, i18n.M("api.quota.micro"), ociclient.ScopeAD},
	{"block", ociclient.LimitServiceBlockStorage, ociclient.LimitStorageGB, i18n.M("api.quota.block"), ociclient.ScopeRegion},
}

// allowedComputeAgentMetrics 是 oci_computeagent 命名空间允许查询的指标白名单，
// 防止任意字符串拼入 MQL，同时配合去重将单次并发扇出严格限制在 6 个以内。
var allowedComputeAgentMetrics = map[string]bool{
	ociclient.MetricCPUUtilization:    true,
	ociclient.MetricMemoryUtilization: true,
	ociclient.MetricNetworkBytesIn:    true,
	ociclient.MetricNetworkBytesOut:   true,
	ociclient.MetricDiskBytesRead:     true,
	ociclient.MetricDiskBytesWritten:  true,
}

func (s *Server) handleQuota(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "true"

	var accounts []store.Account
	if id := r.URL.Query().Get("accountId"); id != "" {
		acc, err := s.st.GetAccount(ctx, id)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		accounts = []store.Account{*acc}
	} else {
		all, err := s.st.ListAccounts(ctx)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		accounts = all
	}

	results := make([]AccountQuota, len(accounts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)

	for i := range accounts {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = AccountQuota{AccountID: accounts[idx].ID, Error: ctx.Err().Error()}
				return
			}
			results[idx], _ = s.accountQuotaWithStatus(ctx, &accounts[idx], refresh)
		}(i)
	}
	wg.Wait()

	writeJSON(w, http.StatusOK, map[string]any{"quotas": results})
}

// accountQuota 取回单个账号的配额，优先走缓存。
func (s *Server) accountQuota(ctx context.Context, acc *store.Account, refresh bool) AccountQuota {
	q, _ := s.accountQuotaWithStatus(ctx, acc, refresh)
	return q
}

func (s *Server) accountQuotaWithStatus(ctx context.Context, acc *store.Account, refresh bool) (AccountQuota, bool) {
	region := acc.HomeRegion
	if region == "" {
		region = acc.DefaultRegion
	}
	if !acc.Enabled {
		return AccountQuota{
			AccountID: acc.ID,
			Region:    region,
			FetchedAt: time.Now(),
			Error:     i18n.M("api.quota.disabled"),
		}, false
	}

	key := acc.ID + "|" + region
	q, cacheable := s.quotas.do(ctx, key, refresh, func() (AccountQuota, bool) {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()

		result := AccountQuota{AccountID: acc.ID, Region: region, FetchedAt: time.Now()}
		client, err := s.conns.For(fetchCtx, acc)
		if err != nil {
			result.Error = err.Error()
			return result, false
		}

		items := make([]QuotaItem, len(quotaSpecs))
		var (
			uncacheable atomic.Bool
			wg          sync.WaitGroup
		)
		for i, spec := range quotaSpecs {
			wg.Add(1)
			go func(idx int, key, service, limit, label string, scope ociclient.LimitScope) {
				defer wg.Done()
				item, okCache := fetchQuotaItemWithStatus(fetchCtx, client, region, acc.CompartmentOCID,
					service, limit, label, scope)
				if !okCache {
					uncacheable.Store(true)
				}
				item.Key = key
				items[idx] = item
			}(i, spec.key, spec.service, spec.limit, spec.label, spec.scope)
		}
		wg.Wait()

		result.Items = items
		return result, !uncacheable.Load()
	})
	q.AccountID = acc.ID
	q.Region = region
	return q, cacheable
}

// handleInstanceMetrics 返回实例的监控数据。
func (s *Server) handleInstanceMetrics(w http.ResponseWriter, r *http.Request) {
	rawMetrics := splitCSV(r.URL.Query().Get("metrics"))
	var metrics []string
	if len(rawMetrics) == 0 {
		metrics = []string{
			ociclient.MetricCPUUtilization,
			ociclient.MetricMemoryUtilization,
			ociclient.MetricNetworkBytesIn,
			ociclient.MetricNetworkBytesOut,
		}
	} else {
		seen := make(map[string]bool, len(allowedComputeAgentMetrics))
		metrics = make([]string, 0, len(allowedComputeAgentMetrics))
		for _, m := range rawMetrics {
			if !allowedComputeAgentMetrics[m] {
				writeError(w, http.StatusBadRequest, "invalid_metric", i18n.M("api.bad_body", m))
				return
			}
			if !seen[m] {
				seen[m] = true
				metrics = append(metrics, m)
			}
		}
	}

	inst, err := s.st.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	client, acc, err := s.conns.ForID(r.Context(), inst.AccountID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "credentials", err.Error())
		return
	}

	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours <= 0 || hours > 24*30 {
		hours = 6
	}
	span := time.Duration(hours) * time.Hour
	end := time.Now()
	start := end.Add(-span)
	resolution := ociclient.ResolutionFor(span)

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	type seriesOut struct {
		Metric      string                `json:"metric"`
		Aggregation string                `json:"aggregation"`
		Datapoints  []ociclient.Datapoint `json:"datapoints"`
		Error       string                `json:"error,omitempty"`
	}

	out := make([]seriesOut, len(metrics))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, metric := range metrics {
		wg.Add(1)
		go func(idx int, metric string) {
			defer wg.Done()
			agg := ociclient.DefaultAggregationFor(metric)
			entry := seriesOut{Metric: metric, Aggregation: agg}

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				entry.Error = shortOCIError(ctx.Err())
				out[idx] = entry
				return
			}

			series, err := client.SummarizeMetrics(ctx, ociclient.MetricQuery{
				CompartmentID: orText(acc.CompartmentOCID, acc.TenancyOCID),
				Region:        inst.Region,
				Namespace:     ociclient.NamespaceComputeAgent,
				Query:         ociclient.InstanceMetricQuery(metric, inst.ID, resolution, agg),
				StartTime:     start,
				EndTime:       end,
				Resolution:    resolution,
			})
			if err != nil {
				entry.Error = shortOCIError(err)
			} else if len(series) > 0 {
				entry.Datapoints = series[0].AggregatedDatapoints
			}
			out[idx] = entry
		}(i, metric)
	}
	wg.Wait()

	writeJSON(w, http.StatusOK, map[string]any{
		"instanceId": inst.ID,
		"start":      start,
		"end":        end,
		"resolution": resolution,
		"series":     out,
		// 没装 Oracle Cloud Agent 的实例查不到任何数据，接口会正常返回空序列。
		// 前端要能区分"没数据"与"调用失败"，因此这里给一句说明。
		"notice": i18n.M("api.metrics_notice"),
	})
}

// fetchQuotaItem 查一项配额的上限与已用量。
func fetchQuotaItem(ctx context.Context, client *ociclient.Client,
	region, compartmentID, service, limit, label string, scope ociclient.LimitScope) QuotaItem {
	item, _ := fetchQuotaItemWithStatus(ctx, client, region, compartmentID, service, limit, label, scope)
	return item
}

// fetchQuotaItemWithStatus 查一项配额并返回该结果是否适合写入缓存（遇 429/超时/网络故障时返回 cacheable=false）。
func fetchQuotaItemWithStatus(ctx context.Context, client *ociclient.Client,
	region, compartmentID, service, limit, label string, scope ociclient.LimitScope) (QuotaItem, bool) {

	item := QuotaItem{Name: limit, Label: label}

	values, err := client.ListLimitValues(ctx, region, compartmentID, service, limit)
	if err != nil {
		item.Error = shortOCIError(err)
		return item, !isUncacheableOCIError(err)
	}
	if len(values) == 0 {
		item.Error = i18n.M("api.quota.no_limit")
		return item, true
	}

	// AD 作用域的限额是每个 AD 各一份配额，总量要相加；
	// REGION 作用域只会返回一条。
	domains := make([]string, 0, len(values))
	for _, v := range values {
		item.Limit += v.Value
		if v.AvailabilityDomain != "" {
			domains = append(domains, v.AvailabilityDomain)
		}
	}
	// 拿到上限就算"已知"：用量查不到时显示 "? / 上限" 也远好过整项空白。
	item.Known = true
	if item.Limit >= unlimitedThreshold {
		item.Unlimited = true
	}

	if scope != ociclient.ScopeAD {
		domains = []string{""}
	} else if len(domains) == 0 {
		item.Error = i18n.M("api.quota.no_ad")
		return item, true
	}

	var (
		mu          sync.Mutex
		usedSum     int64
		usedOK      bool
		firstErr    string
		uncacheable bool
		wg          sync.WaitGroup
	)
	for _, ad := range domains {
		wg.Add(1)
		go func(ad string) {
			defer wg.Done()
			avail, err := client.GetResourceAvailability(ctx, region, compartmentID, service, limit, ad)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == "" {
					firstErr = shortOCIError(err)
				}
				if isUncacheableOCIError(err) {
					uncacheable = true
				}
				return
			}
			if avail != nil && avail.Used != nil {
				usedSum += *avail.Used
				usedOK = true
			}
		}(ad)
	}
	wg.Wait()

	if usedOK && firstErr == "" {
		item.Used = usedSum
	} else if usedOK {
		item.Used = usedSum
		item.Error = i18n.M("api.quota.usage_failed", firstErr)
	} else if firstErr != "" {
		// 上限是可信的，用量不是——把原因留下，但不要因此把整项标成未知。
		item.Error = i18n.M("api.quota.usage_failed", firstErr)
	}
	return item, !uncacheable
}

func shortOCIError(err error) string {
	if apiErr, ok := ociclient.AsAPIError(err); ok {
		if apiErr.Code != "" {
			return apiErr.Code + " · " + apiErr.Message
		}
		return apiErr.Message
	}
	return err.Error()
}
