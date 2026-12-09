// Package instancesvc 负责实例的跨账号聚合、缓存同步与生命周期编排。
package instancesvc

import (
	"context"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ocicore/internal/i18n"
	"ocicore/internal/notify"
	"ocicore/internal/ociclient"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
)

// syncConcurrency 限制同时进行的（账号 × 区域）同步任务数。
//
// 上限的作用不只是省本机资源：同一租户上并发太多请求容易触发 OCI 限流，
// 而限流会连带影响用户正在手动执行的操作。宁可慢一点。
const syncConcurrency = 6

// syncTimeout 是单个（账号 × 区域）同步任务的超时。
const syncTimeout = 60 * time.Second

// Service 聚合多个账号的实例并维护本地缓存。
type Service struct {
	st    *store.Store
	conns *ociconn.Factory
	bus   *Bus

	// syncMu 保证同一时刻只跑一轮全量同步。
	syncMu   sync.Mutex
	syncing  bool
	lastSync time.Time
	statusMu sync.RWMutex

	// watching 记录正在被轮询的实例，避免对同一台机器重复起协程；
	// watchingVnics 记录正在等待落定的网卡挂载关系，避免重复轮询；
	// watchWG 追踪全部后台轮询协程，供 Wait 优雅等待排空。
	watchMu       sync.Mutex
	watching      map[string]struct{}
	watchingVnics map[string]struct{}
	watchWG       sync.WaitGroup

	// acctLocksMu 保护按账号维度的同步互斥闸，确保 SyncAll 与 SyncAccount
	// （或并发的多次 SyncAccount）绝不会在同一账号上竞争 PruneStaleInstances。
	acctLocksMu sync.Mutex
	acctLocks   map[string]chan struct{}

	// imageOS 缓存 imageId → 操作系统名。镜像创建后不可变，进程内缓存一次即可，
	// 不必每轮同步都为每台机器多发一次 GetImage。
	imageMu sync.Mutex
	imageOS map[string]string

	// notifier 可为 nil：通知是旁路能力，没配也不影响任何主流程。
	notifier Notifier

	// syncInterval 存的是 time.Duration 的纳秒值。
	//
	// 用原子量而不是加锁：后台循环每轮读一次，设置接口偶尔写一次，
	// 为这点竞争引入一把锁不划算，而且它和 syncMu 保护的是完全不同的东西，
	// 复用那把锁只会让"这把锁到底管什么"变得含糊。
	syncInterval atomic.Int64
}

// Notifier 是通知分发的最小接口。
//
// 用接口而不是直接依赖 notify.Dispatcher，是为了让测试能塞一个假的进来，
// 不必为了跑一次生命周期测试就去搭一套通知渠道。
type Notifier interface {
	Dispatch(ctx context.Context, msg notify.Message)
}

// SetNotifier 挂上通知分发器。
func (s *Service) SetNotifier(n Notifier) { s.notifier = n }

// notify 在配置了分发器时推送一条通知。
func (s *Service) notify(ctx context.Context, msg notify.Message) {
	if s.notifier == nil {
		return
	}
	s.notifier.Dispatch(ctx, msg)
}

// New 创建实例服务。
func New(st *store.Store, conns *ociconn.Factory, bus *Bus) *Service {
	return &Service{
		st:            st,
		conns:         conns,
		bus:           bus,
		watching:      make(map[string]struct{}),
		watchingVnics: make(map[string]struct{}),
		acctLocks:     make(map[string]chan struct{}),
		imageOS:       make(map[string]string),
	}
}

// Wait 等待所有在途的实例生命周期轮询与网卡状态轮询协程结束。
func (s *Service) Wait() { s.watchWG.Wait() }

func (s *Service) acquireAccount(ctx context.Context, accountID string) (func(), error) {
	s.acctLocksMu.Lock()
	ch, ok := s.acctLocks[accountID]
	if !ok {
		ch = make(chan struct{}, 1)
		s.acctLocks[accountID] = ch
	}
	s.acctLocksMu.Unlock()

	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Bus 返回事件总线，供 HTTP 层挂 SSE。
func (s *Service) Bus() *Bus { return s.bus }

// RegionError 是某个（账号 × 区域）同步失败的记录。
type RegionError struct {
	AccountID    string `json:"accountId"`
	AccountAlias string `json:"accountAlias"`
	Region       string `json:"region"`
	Message      string `json:"message"`
	OciCode      string `json:"ociCode,omitempty"`
	Advice       string `json:"advice,omitempty"`
}

// SyncReport 汇报一轮同步的结果。
type SyncReport struct {
	StartedAt  time.Time     `json:"startedAt"`
	Duration   time.Duration `json:"-"`
	DurationMs int64         `json:"durationMs"`
	Accounts   int           `json:"accounts"`
	// Regions 是去重后的区域数。
	//
	// 曾经直接取 len(jobs)——那是（账号 × 区域）的任务数。两个账号开在同一个
	// 区域时会被算成两个区域，界面上就会出现「5 个账号 · 6 个区域」这种
	// 自相矛盾的数字。
	Regions int `json:"regions"`
	// Instances 只统计未终止的实例，与界面上看到的数量一致。
	//
	// 之前统计的是 Oracle 返回的全部实例。OCI 在实例终止后还会把它列出来
	// 一段时间，于是同步提示说 14 台、列表和总览却都显示 13 台——因为
	// 界面各处一律过滤 TERMINATED。两个数字都没错，但摆在一起就是 bug。
	Instances int `json:"instances"`
	// Terminated 是本轮见到的已终止实例数，单独列出而不是混进 Instances。
	Terminated int   `json:"terminated"`
	Pruned     int64 `json:"pruned"`
	// Errors 按（账号 × 区域）粒度隔离：一个账号认证失效不该让整张列表变空。
	Errors []RegionError `json:"errors"`
}

// Status 是同步器的当前状态。
type Status struct {
	Syncing  bool      `json:"syncing"`
	LastSync time.Time `json:"lastSync"`
}

// Status 返回同步器状态。
func (s *Service) Status() Status {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return Status{Syncing: s.syncing, LastSync: s.lastSync}
}

func (s *Service) setSyncing(v bool) {
	s.statusMu.Lock()
	s.syncing = v
	if !v {
		s.lastSync = time.Now()
	}
	s.statusMu.Unlock()
}

// SyncAll 刷新所有启用账号的实例缓存。
//
// 同一时刻只允许一轮同步：并发同步除了浪费 API 配额，还会让
// PruneStaleInstances 互相误删对方刚写入的行。
func (s *Service) SyncAll(ctx context.Context) (*SyncReport, error) {
	if !s.syncMu.TryLock() {
		return nil, i18n.Err("inst.sync_running")
	}
	defer s.syncMu.Unlock()

	s.setSyncing(true)
	defer s.setSyncing(false)

	report := &SyncReport{StartedAt: time.Now()}
	s.bus.Publish(Event{Type: EventSyncStarted})

	accounts, err := s.st.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}

	type job struct {
		acc    store.Account
		region string
	}
	var jobs []job
	for _, acc := range accounts {
		if !acc.Enabled {
			continue
		}
		regions := acc.EffectiveRegions()
		if len(regions) == 0 {
			continue
		}
		report.Accounts++
		for _, region := range regions {
			jobs = append(jobs, job{acc: acc, region: region})
		}
	}
	// 去重：len(jobs) 是（账号 × 区域）的任务数，不是区域数。
	seenRegions := make(map[string]struct{}, len(jobs))
	for _, j := range jobs {
		seenRegions[j.region] = struct{}{}
	}
	report.Regions = len(seenRegions)

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	sem := make(chan struct{}, syncConcurrency)

	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			jobCtx, cancel := context.WithTimeout(ctx, syncTimeout)
			defer cancel()

			count, terminated, pruned, err := s.syncAccountRegion(jobCtx, &j.acc, j.region)

			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				report.Errors = append(report.Errors, toRegionError(&j.acc, j.region, err))
				return
			}
			report.Instances += count
			report.Terminated += terminated
			report.Pruned += pruned
		}(j)
	}
	wg.Wait()

	// 账号级的致命错误（凭据失效）要写回账号状态，让账号卡片变红。
	s.markFailedAccounts(ctx, report.Errors)

	report.Duration = time.Since(report.StartedAt)
	report.DurationMs = report.Duration.Milliseconds()
	sort.Slice(report.Errors, func(i, j int) bool {
		return report.Errors[i].AccountAlias < report.Errors[j].AccountAlias
	})

	s.bus.Publish(Event{Type: EventSyncFinished, Data: report})
	return report, nil
}

// SyncAccount 只刷新单个账号，用于账号详情页的手动同步。
// 在持有账号级互斥锁的前提下，对已订阅区域做有界并发拉取，避免多区域账号串行叠加超时。
func (s *Service) SyncAccount(ctx context.Context, accountID string) (*SyncReport, error) {
	unlock, err := s.acquireAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	acc, err := s.st.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	regions := acc.EffectiveRegions()
	report := &SyncReport{
		StartedAt: time.Now(),
		Accounts:  1,
		Regions:   len(regions),
	}

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	sem := make(chan struct{}, syncConcurrency)

	for _, region := range regions {
		wg.Add(1)
		go func(region string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				report.Errors = append(report.Errors, toRegionError(acc, region, ctx.Err()))
				mu.Unlock()
				return
			}

			regionCtx, cancel := context.WithTimeout(ctx, syncTimeout)
			count, terminated, pruned, err := s.syncAccountRegionLocked(regionCtx, acc, region)
			cancel()

			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				report.Errors = append(report.Errors, toRegionError(acc, region, err))
				return
			}
			report.Instances += count
			report.Terminated += terminated
			report.Pruned += pruned
		}(region)
	}
	wg.Wait()

	sort.Slice(report.Errors, func(i, j int) bool {
		return report.Errors[i].Region < report.Errors[j].Region
	})
	s.markFailedAccounts(ctx, report.Errors)
	report.Duration = time.Since(report.StartedAt)
	report.DurationMs = report.Duration.Milliseconds()
	s.bus.Publish(Event{Type: EventSyncFinished, AccountID: accountID, Data: report})
	return report, nil
}

// syncAccountRegion 同步一个账号在一个区域内的全部实例。
// syncAccountRegion 返回（未终止实例数, 已终止实例数, 清理掉的陈旧行数, 错误）。
func (s *Service) syncAccountRegion(ctx context.Context, acc *store.Account, region string) (int, int, int64, error) {
	unlock, err := s.acquireAccount(ctx, acc.ID)
	if err != nil {
		return 0, 0, 0, err
	}
	defer unlock()
	return s.syncAccountRegionLocked(ctx, acc, region)
}

func (s *Service) syncAccountRegionLocked(ctx context.Context, acc *store.Account, region string) (int, int, int64, error) {
	client, err := s.conns.For(ctx, acc)
	if err != nil {
		return 0, 0, 0, err
	}

	// 记在拉取之前：本轮没被刷新到的行说明实例已在 Oracle 侧消失。
	startedAt := time.Now()

	instances, err := client.ListInstances(ctx, ociclient.ListInstancesOptions{
		CompartmentID: acc.CompartmentOCID,
		Region:        region,
	})
	if err != nil {
		return 0, 0, 0, err
	}

	// 预读本（账号 × 区域）已有的缓存行：当网卡或引导卷附属查询发生瞬时故障时，
	// 保留上一轮已知的网络与引导卷字段，避免因旁路 429/5xx 把列表里的 IP 与盘容抹空。
	existingRows, _ := s.st.ListInstances(ctx, store.InstanceFilter{
		AccountIDs:        []string{acc.ID},
		Regions:           []string{region},
		IncludeTerminated: true,
	})
	prevByID := make(map[string]store.Instance, len(existingRows))
	for _, ex := range existingRows {
		prevByID[ex.ID] = ex
	}

	// 网络与存储信息按区域批量取一次，避免每台机器都单独查一遍。
	netInfo, netFailedAll, netFailedInst, secNetFailed := s.collectNetworkInfoWithStatus(ctx, client, acc, region, instances)
	bootInfo, bootAttFailed, bootVolFailed := s.collectBootVolumeInfoWithStatus(ctx, client, acc, region, instances)
	imageOS := s.collectImageOS(ctx, client, region, instances)

	saved, terminated := 0, 0
	upsertFailed := false
	for _, inst := range instances {
		row := store.Instance{
			ID:                 inst.ID,
			AccountID:          acc.ID,
			Region:             region,
			CompartmentID:      inst.CompartmentID,
			DisplayName:        inst.DisplayName,
			AvailabilityDomain: inst.AvailabilityDomain,
			FaultDomain:        inst.FaultDomain,
			Shape:              inst.Shape,
			LifecycleState:     inst.LifecycleState,
			ImageID:            inst.ImageID,
			ImageOS:            imageOS[inst.ImageID],
			TimeCreated:        inst.TimeCreated,
		}
		if inst.ShapeConfig != nil {
			row.Ocpus = float64(inst.ShapeConfig.Ocpus)
			row.MemoryGB = float64(inst.ShapeConfig.MemoryInGBs)
			row.BaselineOcpu = inst.ShapeConfig.BaselineOcpuUtilization
		}
		prev, hasPrev := prevByID[inst.ID]
		if n, ok := netInfo[inst.ID]; ok {
			row.PublicIP = n.publicIP
			row.PrivateIP = n.privateIP
			row.IPv6 = n.ipv6
			row.SecondaryIPv4 = n.secondaryIPv4
			row.SecondaryIPv6 = n.secondaryIPv6
			row.VnicID = n.vnicID
			row.SubnetID = n.subnetID
			if hasPrev {
				if row.SecondaryIPv4 == "" && (netFailedInst[inst.ID] || secNetFailed) {
					row.SecondaryIPv4 = prev.SecondaryIPv4
				}
				if row.SecondaryIPv6 == "" && netFailedInst[inst.ID] {
					row.SecondaryIPv6 = prev.SecondaryIPv6
				}
			}
		} else if hasPrev && (netFailedAll || netFailedInst[inst.ID]) {
			row.PublicIP = prev.PublicIP
			row.PrivateIP = prev.PrivateIP
			row.IPv6 = prev.IPv6
			row.SecondaryIPv4 = prev.SecondaryIPv4
			row.SecondaryIPv6 = prev.SecondaryIPv6
			row.VnicID = prev.VnicID
			row.SubnetID = prev.SubnetID
		}
		if b, ok := bootInfo[inst.ID]; ok {
			row.BootVolumeID = b.id
			row.BootVolumeGB = b.sizeGB
			row.BootVolumeVpus = b.vpus
			if hasPrev && row.BootVolumeGB == 0 && bootVolFailed[inst.AvailabilityDomain] && prev.BootVolumeID == b.id {
				row.BootVolumeGB = prev.BootVolumeGB
				row.BootVolumeVpus = prev.BootVolumeVpus
			}
		} else if hasPrev && bootAttFailed[inst.AvailabilityDomain] {
			row.BootVolumeID = prev.BootVolumeID
			row.BootVolumeGB = prev.BootVolumeGB
			row.BootVolumeVpus = prev.BootVolumeVpus
		}

		if err := s.st.UpsertInstance(ctx, row); err != nil {
			upsertFailed = true
			slog.Warn("写入实例缓存失败", "instance", inst.ID, "err", err)
			continue
		}
		// 已终止的实例照常入库（列表里的"已终止"筛选还要用），
		// 但不计进对外报告的台数——界面各处都不显示它们。
		if inst.LifecycleState == ociclient.LifecycleTerminated {
			terminated++
			continue
		}
		saved++
	}

	var pruned int64
	if !upsertFailed {
		pruned, err = s.st.PruneStaleInstances(ctx, acc.ID, region, startedAt)
		if err != nil {
			slog.Warn("清理实例缓存失败", "account", acc.ID, "region", region, "err", err)
		}
	}
	return saved, terminated, pruned, nil
}

type netDetail struct {
	vnicID    string
	subnetID  string
	publicIP  string
	privateIP string
	// ipv6 是逗号分隔的全部地址；一张网卡可以有多个 IPv6。
	ipv6 string
	// 附属网卡上的公网 IPv4 与 IPv6，逗号分隔。
	secondaryIPv4 string
	secondaryIPv6 string
}

// collectNetworkInfo 取回每台实例全部网卡上的 IP。
func (s *Service) collectNetworkInfo(ctx context.Context, client *ociclient.Client,
	acc *store.Account, region string, instances []ociclient.Instance) map[string]netDetail {
	out, _, _, _ := s.collectNetworkInfoWithStatus(ctx, client, acc, region, instances)
	return out
}

// collectNetworkInfoWithStatus 取回每台实例全部网卡上的 IP，并返回各级查询是否发生过瞬时失败。
func (s *Service) collectNetworkInfoWithStatus(ctx context.Context, client *ociclient.Client,
	acc *store.Account, region string, instances []ociclient.Instance) (
	out map[string]netDetail, failedAll bool, failedByInst map[string]bool, secFailed bool) {

	out = make(map[string]netDetail, len(instances))
	failedByInst = make(map[string]bool)
	if len(instances) == 0 {
		return out, false, failedByInst, false
	}

	attachments, err := client.ListVnicAttachments(ctx, region, acc.CompartmentOCID, "")
	if err != nil {
		slog.Warn("读取网卡关联失败", "account", acc.Alias, "region", region, "err", err)
		return out, true, failedByInst, true
	}

	byInstance := make(map[string][]ociclient.VnicAttachment, len(instances))
	for _, att := range attachments {
		byInstance[att.InstanceID] = append(byInstance[att.InstanceID], att)
	}

	// 同一张网卡上的辅助私网 IP 只能绑定预留公网 IP（scope=REGION）。
	// 整个区域拉一次预留 IP 列表；后续只对不在网卡主公网 IP 集合中的已绑预留 IP 反查私网归属，
	// 避免因为存在主槽预留 IP 就对全区网卡做全量 ListPrivateIPs。
	reservedByPrivateID := map[string]string{}
	if pubs, err := client.ListPublicIPs(ctx, region, acc.CompartmentOCID, "REGION", ""); err == nil {
		for _, pub := range pubs {
			if privID := publicIPPrivateID(pub); privID != "" && pub.IPAddress != "" {
				reservedByPrivateID[privID] = pub.IPAddress
			}
		}
	} else {
		secFailed = true
		slog.Debug("读取预留公网 IP 失败", "account", acc.Alias, "region", region, "err", err)
	}

	type instVnicSet struct {
		primary   *ociclient.Vnic
		secondary []ociclient.Vnic
	}

	var (
		mu                   sync.Mutex
		wg                   sync.WaitGroup
		vnicSets             = make(map[string]instVnicSet, len(byInstance))
		vnicPrimaryPublicIPs = make(map[string]bool)
		vnicToInstance       = make(map[string]string)
	)
	for _, att := range attachments {
		if att.LifecycleState == "ATTACHED" && att.VnicID != "" {
			vnicToInstance[att.VnicID] = att.InstanceID
		}
	}
	sem := make(chan struct{}, syncConcurrency)

	for instanceID, atts := range byInstance {
		wg.Add(1)
		go func(instanceID string, atts []ociclient.VnicAttachment) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				failedByInst[instanceID] = true
				mu.Unlock()
				return
			}

			primary, secondary, hadErr := splitVnicsWithStatus(ctx, client, region, atts)
			mu.Lock()
			defer mu.Unlock()
			if hadErr {
				failedByInst[instanceID] = true
			}
			if primary == nil {
				return
			}
			vnicSets[instanceID] = instVnicSet{primary: primary, secondary: secondary}
			if primary.PublicIP != "" {
				vnicPrimaryPublicIPs[primary.PublicIP] = true
			}
			vnicToInstance[primary.ID] = instanceID
			for _, v := range secondary {
				if v.PublicIP != "" {
					vnicPrimaryPublicIPs[v.PublicIP] = true
				}
				vnicToInstance[v.ID] = instanceID
			}
		}(instanceID, atts)
	}
	wg.Wait()

	extraV4ByInst := make(map[string][]string)
	if len(reservedByPrivateID) > 0 {
		var lookupWG sync.WaitGroup
		for privID, ip := range reservedByPrivateID {
			if vnicPrimaryPublicIPs[ip] {
				continue
			}
			lookupWG.Add(1)
			go func(privID, ip string) {
				defer lookupWG.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					mu.Lock()
					secFailed = true
					mu.Unlock()
					return
				}
				priv, err := client.GetPrivateIP(ctx, region, privID)
				if err != nil {
					mu.Lock()
					secFailed = true
					mu.Unlock()
					return
				}
				if priv == nil || priv.IsPrimary || priv.VnicID == "" {
					return
				}
				instanceID, ok := vnicToInstance[priv.VnicID]
				if !ok {
					return
				}
				mu.Lock()
				extraV4ByInst[instanceID] = append(extraV4ByInst[instanceID], ip)
				mu.Unlock()
			}(privID, ip)
		}
		lookupWG.Wait()
	}

	for instanceID, set := range vnicSets {
		extraV4 := extraV4ByInst[instanceID]
		sort.Slice(extraV4, func(i, j int) bool {
			return compareIPAddr(extraV4[i], extraV4[j]) < 0
		})
		d := netDetail{
			vnicID:    set.primary.ID,
			subnetID:  set.primary.SubnetID,
			publicIP:  set.primary.PublicIP,
			privateIP: set.primary.PrivateIP,
			ipv6:      strings.Join(set.primary.Ipv6Addresses, ","),
		}
		d.secondaryIPv4, d.secondaryIPv6 = secondaryIPs(set.primary.PublicIP, set.secondary, extraV4)
		out[instanceID] = d
	}
	return out, false, failedByInst, secFailed
}

// publicIPPrivateID 返回保留公网 IP 当前绑定的私网 IP OCID。
func publicIPPrivateID(pub ociclient.PublicIP) string {
	if pub.PrivateIPID != "" {
		return pub.PrivateIPID
	}
	if strings.HasPrefix(pub.AssignedEntityID, "ocid1.privateip.") {
		return pub.AssignedEntityID
	}
	return ""
}

// secondaryPrivatePublicIPs 查出主网卡与附属网卡上所有辅助私网 IP 绑定的公网 IPv4。
// reservedByPrivateID 非 nil 时直接用区域级映射（同步路径，避免 N+1）；
// 为 nil 时对每个辅助私网 IP 单独查询（单实例刷新路径）。
func secondaryPrivatePublicIPs(ctx context.Context, client *ociclient.Client, region string,
	primary *ociclient.Vnic, secondary []ociclient.Vnic, reservedByPrivateID map[string]string) []string {

	vnics := make([]ociclient.Vnic, 0, 1+len(secondary))
	if primary != nil {
		vnics = append(vnics, *primary)
	}
	vnics = append(vnics, secondary...)

	var out []string
	for _, vnic := range vnics {
		privs, err := client.ListPrivateIPs(ctx, region, vnic.ID)
		if err != nil {
			slog.Debug("读取网卡私网 IP 失败", "vnic", vnic.ID, "err", err)
			continue
		}
		for _, priv := range privs {
			if priv.IsPrimary {
				continue
			}
			if reservedByPrivateID != nil {
				if ip := reservedByPrivateID[priv.ID]; ip != "" {
					out = append(out, ip)
				}
				continue
			}
			if pub, err := client.GetPublicIPByPrivateIP(ctx, region, priv.ID); err == nil && pub != nil && pub.IPAddress != "" {
				out = append(out, pub.IPAddress)
			}
		}
	}
	return out
}

// secondaryIPs 汇总附属网卡及辅助私网 IP 上的公网 IPv4 与附属网卡 IPv6，各自逗号分隔。
func secondaryIPs(primaryPublicIP string, vnics []ociclient.Vnic, extraV4 []string) (v4, v6 string) {
	seenV4 := make(map[string]bool)
	if primaryPublicIP != "" {
		seenV4[primaryPublicIP] = true
	}
	var a, b []string
	addV4 := func(ip string) {
		if ip == "" || seenV4[ip] {
			return
		}
		seenV4[ip] = true
		a = append(a, ip)
	}
	for _, ip := range extraV4 {
		addV4(ip)
	}
	for _, v := range vnics {
		addV4(v.PublicIP)
		b = append(b, v.Ipv6Addresses...)
	}
	return strings.Join(a, ","), strings.Join(b, ",")
}

// splitVnics 读取已挂载的网卡，按 isPrimary 分出主网卡与附属网卡。
//
// 不能按 nicIndex 取最小值：VM 规格只有一块物理网卡，所有 VNIC 的 nicIndex
// 都是 0，那样等于随机挑一张，附属网卡的 IP 会被当成主 IP 显示。
// 读不到 isPrimary 时（理论上不会）退回第一张能读到的网卡。
func splitVnics(ctx context.Context, client *ociclient.Client, region string,
	atts []ociclient.VnicAttachment) (*ociclient.Vnic, []ociclient.Vnic) {
	primary, secondary, _ := splitVnicsWithStatus(ctx, client, region, atts)
	return primary, secondary
}

func splitVnicsWithStatus(ctx context.Context, client *ociclient.Client, region string,
	atts []ociclient.VnicAttachment) (*ociclient.Vnic, []ociclient.Vnic, bool) {

	var all []ociclient.Vnic
	var hadErr bool
	for _, att := range atts {
		if att.LifecycleState != "ATTACHED" || att.VnicID == "" {
			continue
		}
		vnic, err := client.GetVnic(ctx, region, att.VnicID)
		if err != nil {
			hadErr = true
			slog.Debug("读取网卡失败", "vnic", att.VnicID, "err", err)
			continue
		}
		all = append(all, *vnic)
	}
	if len(all) == 0 {
		return nil, nil, hadErr
	}
	idx := 0
	for i, v := range all {
		if v.IsPrimary {
			idx = i
			break
		}
	}
	primary := all[idx]
	secondary := append(all[:idx:idx], all[idx+1:]...)
	return &primary, secondary, hadErr
}

type bootDetail struct {
	id     string
	sizeGB int64
	vpus   int64
}

// collectImageOS 取回每个镜像的操作系统名，前端靠它推断 SSH 默认用户。
// 查不到的镜像映射为空串，不影响同步本身。
func (s *Service) collectImageOS(ctx context.Context, client *ociclient.Client,
	region string, instances []ociclient.Instance) map[string]string {

	out := make(map[string]string)
	for _, inst := range instances {
		if _, done := out[inst.ImageID]; !done && inst.ImageID != "" {
			out[inst.ImageID] = s.ImageOS(ctx, client, region, inst.ImageID)
		}
	}
	return out
}

// ImageOS 返回镜像的操作系统名，带进程内缓存。镜像创建后不可变，查一次就够。
// 查不到时返回空串——它只用来推断 SSH 用户，不值得让调用方处理错误。
func (s *Service) ImageOS(ctx context.Context, client *ociclient.Client, region, imageID string) string {
	s.imageMu.Lock()
	osName, cached := s.imageOS[imageID]
	s.imageMu.Unlock()
	if cached {
		return osName
	}

	img, err := client.GetImage(ctx, region, imageID)
	if err != nil {
		// 自定义镜像删掉后会一直 404，记成空值，免得每轮同步都再撞一次。
		// 其它错误（限流、网络）不缓存，下一轮再试。
		if apiErr, ok := ociclient.AsAPIError(err); ok && apiErr.StatusCode == http.StatusNotFound {
			s.imageMu.Lock()
			s.imageOS[imageID] = ""
			s.imageMu.Unlock()
		} else {
			slog.Debug("读取镜像失败", "image", imageID, "region", region, "err", err)
		}
		return ""
	}
	s.imageMu.Lock()
	s.imageOS[imageID] = img.OperatingSystem
	s.imageMu.Unlock()
	return img.OperatingSystem
}

// collectBootVolumeInfo 取回每台实例的引导卷信息。
func (s *Service) collectBootVolumeInfo(ctx context.Context, client *ociclient.Client,
	acc *store.Account, region string, instances []ociclient.Instance) map[string]bootDetail {
	out, _, _ := s.collectBootVolumeInfoWithStatus(ctx, client, acc, region, instances)
	return out
}

// collectBootVolumeInfoWithStatus 取回每台实例的引导卷信息，并按可用域汇报挂载/卷列表查询是否失败。
func (s *Service) collectBootVolumeInfoWithStatus(ctx context.Context, client *ociclient.Client,
	acc *store.Account, region string, instances []ociclient.Instance) (
	out map[string]bootDetail, attFailed map[string]bool, volFailed map[string]bool) {

	out = make(map[string]bootDetail, len(instances))
	attFailed = make(map[string]bool)
	volFailed = make(map[string]bool)
	if len(instances) == 0 {
		return out, attFailed, volFailed
	}

	// 引导卷相关接口都按可用域查询，先收集本区域实际用到的可用域。
	ads := make(map[string]struct{})
	for _, inst := range instances {
		if inst.AvailabilityDomain != "" {
			ads[inst.AvailabilityDomain] = struct{}{}
		}
	}

	volumes := make(map[string]ociclient.BootVolume)
	attachments := make(map[string]string) // instanceID -> bootVolumeID

	for ad := range ads {
		vols, err := client.ListBootVolumes(ctx, region, acc.CompartmentOCID, ad)
		if err != nil {
			volFailed[ad] = true
			slog.Debug("读取引导卷失败", "region", region, "ad", ad, "err", err)
		} else {
			for _, v := range vols {
				volumes[v.ID] = v
			}
		}

		atts, err := client.ListBootVolumeAttachments(ctx, region, acc.CompartmentOCID, ad, "")
		if err != nil {
			attFailed[ad] = true
			slog.Debug("读取引导卷挂载失败", "region", region, "ad", ad, "err", err)
			continue
		}
		for _, att := range atts {
			if att.LifecycleState == "ATTACHED" {
				attachments[att.InstanceID] = att.BootVolumeID
			}
		}
	}

	for instanceID, volumeID := range attachments {
		if v, ok := volumes[volumeID]; ok {
			out[instanceID] = bootDetail{id: v.ID, sizeGB: v.SizeInGBs, vpus: v.VpusPerGB}
		} else {
			out[instanceID] = bootDetail{id: volumeID}
		}
	}
	return out, attFailed, volFailed
}

// markFailedAccounts 把凭据类失败写回账号状态。
//
// 只处理 AccountFatal 的错误：区域级的临时故障不该把整个账号标红，
// 那会让用户以为密钥出了问题而去做无谓的排查。
func (s *Service) markFailedAccounts(ctx context.Context, errs []RegionError) {
	seen := make(map[string]struct{}, len(errs))
	for _, e := range errs {
		if e.OciCode == "" || e.AccountID == "" {
			continue
		}
		if _, done := seen[e.AccountID]; done {
			continue
		}
		if !isAccountFatalCode(e.OciCode) {
			continue
		}
		seen[e.AccountID] = struct{}{}
		prevStatus := ""
		if prevAcc, err := s.st.GetAccount(ctx, e.AccountID); err == nil && prevAcc != nil {
			prevStatus = prevAcc.Status
		}
		msg := e.OciCode + " " + e.Message
		if err := s.st.SetAccountStatus(ctx, e.AccountID, store.StatusError, msg); err != nil {
			slog.Warn("更新账号状态失败", "account", e.AccountID, "err", err)
			continue
		}
		s.bus.Publish(Event{
			Type: EventAccountStatus, AccountID: e.AccountID,
			State: store.StatusError, Message: msg,
		})
		// 仅在账号首次从非异常态跃迁进入 StatusError 时推送告警，避免每 5 分钟同步都重发一遍。
		if prevStatus != store.StatusError {
			s.notify(ctx, notify.Message{
				Event: notify.EventAccountAuthFail,
				Title: i18n.M("inst.auth_fail_title", e.AccountAlias),
				Body:  e.Advice,
				Fields: map[string]string{
					i18n.M("f.account"):    e.AccountAlias,
					i18n.M("f.error_code"): e.OciCode,
					i18n.M("f.detail"):     e.Message,
				},
			})
		}
	}
}

func isAccountFatalCode(code string) bool {
	switch code {
	case "NotAuthenticated", "NotAuthorizedOrNotFound", "NotAuthorized",
		"InvalidAuthorization", "SignatureDoesNotMatch":
		return true
	}
	return false
}

func toRegionError(acc *store.Account, region string, err error) RegionError {
	re := RegionError{
		AccountID:    acc.ID,
		AccountAlias: acc.Alias,
		Region:       region,
		Message:      err.Error(),
	}
	if apiErr, ok := ociclient.AsAPIError(err); ok {
		re.Message = apiErr.Message
		re.OciCode = apiErr.Code
		re.Advice = apiErr.Advice()
	}
	return re
}

// StartBackgroundSync 每隔 interval 跑一轮全量同步，直到 ctx 取消。
//
// 启动后立刻同步一次，让面板打开时就有数据，不用等第一个周期。
func (s *Service) StartBackgroundSync(ctx context.Context, interval time.Duration) {
	s.SetSyncInterval(interval)

	go func() {
		// 稍等片刻再首次同步，避开服务启动时的其他初始化工作。
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}

		for {
			if report, err := s.SyncAll(ctx); err != nil {
				slog.Warn("后台同步失败", "err", err)
			} else if len(report.Errors) > 0 {
				slog.Info("后台同步完成，部分区域失败",
					"instances", report.Instances, "errors", len(report.Errors))
			}

			// 每轮重新读一次间隔，而不是闭包里捕获一个常量。
			//
			// 捕获常量的话，改设置就必须重启服务才生效——而"改了没反应"
			// 和"改坏了"在用户那里长得一模一样，只能靠一句提示文案打补丁。
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.SyncInterval()):
			}
		}
	}()
}

// SetSyncInterval 调整后台同步间隔，下一轮生效。
func (s *Service) SetSyncInterval(d time.Duration) {
	if d <= 0 {
		d = 5 * time.Minute
	}
	s.syncInterval.Store(int64(d))
}

// SyncInterval 返回当前的后台同步间隔。
func (s *Service) SyncInterval() time.Duration {
	if v := s.syncInterval.Load(); v > 0 {
		return time.Duration(v)
	}
	return 5 * time.Minute
}
