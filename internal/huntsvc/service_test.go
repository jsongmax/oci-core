package huntsvc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
	"ocicore/internal/ociclient"
	"ocicore/internal/ociconn"
	"ocicore/internal/store"
)

// TestNormalizeIntervalEnforcesFloor 锁住间隔下限。
//
// 这是整个功能里唯一一个"用户填得越激进、风险越大"的参数。下限必须是硬的：
// 一旦能通过接口传 1 秒进来，UI 上的警告就成了摆设。
func TestNormalizeIntervalEnforcesFloor(t *testing.T) {
	cases := []struct {
		in, want int
		why      string
	}{
		{0, DefaultIntervalSeconds, "未指定时用默认值"},
		{-5, DefaultIntervalSeconds, "负数当未指定"},
		{1, MinIntervalSeconds, "1 秒必须被抬到下限"},
		{29, MinIntervalSeconds, "刚好低于下限也要抬"},
		{30, 30, "等于下限原样放行"},
		{120, 120, "正常值不动"},
		{99999, 3600, "上限封顶一小时"},
	}
	for _, c := range cases {
		if got := NormalizeInterval(c.in); got != c.want {
			t.Errorf("NormalizeInterval(%d) = %d，期望 %d（%s）", c.in, got, c.want, c.why)
		}
	}
}

// TestNextDelayGrowsWithAttempts 确认撞得越久退避越长。
//
// 一个已经试了几百次的任务说明这个组合近期确实没容量，继续保持初始频率
// 只是徒增被限流的概率。这里只校验量级关系，不校验具体数值——中间有 ±20%
// 抖动，写死数值的测试会随机失败。
func TestNextDelayGrowsWithAttempts(t *testing.T) {
	base := &store.HuntTask{IntervalSeconds: 60, Attempts: 0}
	mid := &store.HuntTask{IntervalSeconds: 60, Attempts: slowdownAfter}
	slow := &store.HuntTask{IntervalSeconds: 60, Attempts: crawlAfter}

	// 抖动是 ±20%，取多次的最小/最大值来比较量级，避免单次采样撞上边界。
	minOf := func(t *store.HuntTask) time.Duration {
		d := time.Hour
		for i := 0; i < 50; i++ {
			if v := nextDelay(t); v < d {
				d = v
			}
		}
		return d
	}
	maxOf := func(t *store.HuntTask) time.Duration {
		var d time.Duration
		for i := 0; i < 50; i++ {
			if v := nextDelay(t); v > d {
				d = v
			}
		}
		return d
	}

	if maxOf(base) >= minOf(mid) {
		t.Errorf("撞了 %d 次之后间隔应当明显变长：base 最大 %v，mid 最小 %v",
			slowdownAfter, maxOf(base), minOf(mid))
	}
	if maxOf(mid) >= minOf(slow) {
		t.Errorf("撞了 %d 次之后间隔应当再次变长：mid 最大 %v，slow 最小 %v",
			crawlAfter, maxOf(mid), minOf(slow))
	}
}

// TestNextDelayRespectsCeiling 确认退避不会无限增长。
//
// 没有上限的话，一个跑了很久的任务会退到几小时，用户看着"运行中"却
// 半天不动一次，和卡死没有区别。
func TestNextDelayRespectsCeiling(t *testing.T) {
	t2 := &store.HuntTask{IntervalSeconds: 3600, Attempts: 10_000}
	for i := 0; i < 50; i++ {
		// 上限之上还叠了 ±20% 抖动，所以按 1.2 倍留余量。
		if d := nextDelay(t2); d > time.Duration(float64(maxBackoff)*1.25) {
			t.Fatalf("退避 %v 超过了上限 %v", d, maxBackoff)
		}
	}
}

// TestNextDelayHasJitter 确认抖动确实存在。
//
// 多个任务如果都在整分钟同时开火，会形成一个尖峰——正是风控最容易注意到
// 的形状。抖动被误删掉时这个测试会失败。
func TestNextDelayHasJitter(t *testing.T) {
	task := &store.HuntTask{IntervalSeconds: 60}
	seen := map[time.Duration]bool{}
	for i := 0; i < 30; i++ {
		seen[nextDelay(task)] = true
	}
	if len(seen) < 5 {
		t.Errorf("30 次取样只得到 %d 个不同的间隔，抖动可能失效了", len(seen))
	}
}

// TestSpecRoundTrip 确认参数快照能原样取回。
//
// 任务在创建时快照一次、之后每轮重放。字段丢失的话表现是"抢到的机器
// 配置不对"，而且要等到抢到那一刻才暴露。
func TestSpecRoundTrip(t *testing.T) {
	in := Spec{
		DisplayName: "arm-1", Shape: "VM.Standard.A1.Flex",
		Ocpus: 2, MemoryInGBs: 12, ImageID: "ocid1.image.x",
		BootVolumeGB: 50, SubnetID: "ocid1.subnet.x",
		AutoCreateNetwork: true, AssignPublicIP: true, EnableIPv6: true,
		SSHPublicKey: "ssh-ed25519 AAAA", CloudInit: "#!/bin/sh\necho hi",
	}
	raw, err := EncodeSpec(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Errorf("往返之后不一致：\n得到 %+v\n期望 %+v", out, in)
	}
}

// TestBuildLaunchRequestAlwaysTagsTask 锁住防重复创建的依据。
//
// LaunchInstance 非幂等：请求实际成功而响应在网络上丢了的话，重试就会创建
// 出第二台，直接吃掉 ARM 免费额度而用户毫不知情。查重完全依赖这个标签——
// 标签没打上，防线就是不存在的，而且不会有任何报错。
func TestBuildLaunchRequestAlwaysTagsTask(t *testing.T) {
	req := buildLaunchRequest("ocid1.compartment.x", "AD-1", "ocid1.subnet.x", "task-abc",
		Spec{Shape: "VM.Standard.A1.Flex", Ocpus: 2, MemoryInGBs: 12})

	if got := req.FreeformTags[tagKey]; got != "task-abc" {
		t.Fatalf("任务标签是 %q，期望 %q——查重靠它，丢了会静默多创建实例", got, "task-abc")
	}
	if req.ShapeConfig == nil || req.ShapeConfig.Ocpus != 2 {
		t.Error("弹性规格的 ShapeConfig 没有带上")
	}
	if req.FaultDomain != "" {
		t.Error("故障域应当留空——指定它只会缩小可调度范围")
	}
}

// TestBuildLaunchRequestOmitsShapeConfigForFixedShapes 确认固定规格不带 ShapeConfig。
//
// E2.1.Micro 这类固定规格带上 ShapeConfig 会被 OCI 拒绝，而错误信息
// 指向的是参数格式，很难联想到是这里多塞了一个字段。
func TestBuildLaunchRequestOmitsShapeConfigForFixedShapes(t *testing.T) {
	req := buildLaunchRequest("c", "AD-1", "s", "t", Spec{Shape: "VM.Standard.E2.1.Micro"})
	if req.ShapeConfig != nil {
		t.Errorf("固定规格不该带 ShapeConfig，实际 %+v", req.ShapeConfig)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(status int, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newTestHunter(t *testing.T, rt http.RoundTripper) (*store.Store, *Service) {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "hunt.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	conns := ociconn.New(st, ociconn.WithTransport(rt))
	svc := New(Deps{Store: st, Conns: conns})
	return st, svc
}

func createHunterAccount(t *testing.T, st *store.Store, code string) *store.Account {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey),
	})
	tenancy := "ocid1.tenancy.oc1..aaaa" + strings.ToLower(code)
	acc, err := st.CreateAccount(context.Background(), store.NewAccount{
		Alias:           code,
		Code:            code,
		TenancyOCID:     tenancy,
		UserOCID:        "ocid1.user.oc1..aaaauser",
		Fingerprint:     ociclient.FingerprintOf(&rsaKey.PublicKey),
		PrivateKeyPEM:   string(keyPEM),
		DefaultRegion:   "ap-tokyo-1",
		CompartmentOCID: tenancy,
	})
	if err != nil {
		t.Fatal(err)
	}
	return acc
}

func createReadyTask(t *testing.T, st *store.Store, accID string, precheck bool) *store.HuntTask {
	t.Helper()
	spec, err := EncodeSpec(Spec{
		DisplayName:    "arm-1",
		Shape:          "VM.Standard.A1.Flex",
		Ocpus:          2,
		MemoryInGBs:    12,
		ImageID:        "ocid1.image.oc1..aaaaimg",
		SubnetID:       "ocid1.subnet.oc1..aaaasub",
		AssignPublicIP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := st.CreateHuntTask(context.Background(), store.HuntTask{
		AccountID:        accID,
		Region:           "ap-tokyo-1",
		Name:             "arm-hunt",
		Spec:             spec,
		ADs:              "Uocm:AP-TOKYO-1-AD-1",
		State:            store.HuntRunning,
		IntervalSeconds:  60,
		PrecheckCapacity: precheck,
		ExpiresAt:        time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestAttemptSkipsDisabledAccountWithoutOCICall(t *testing.T) {
	var ociCalls atomic.Int32
	st, svc := newTestHunter(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		ociCalls.Add(1)
		return jsonResp(http.StatusOK, `{}`), nil
	}))
	ctx := context.Background()

	acc := createHunterAccount(t, st, "TYO")
	task := createReadyTask(t, st, acc.ID, true)

	off := false
	if _, err := st.UpdateAccount(ctx, acc.ID, store.AccountUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}

	before := time.Now()
	svc.attempt(ctx, task)

	if ociCalls.Load() != 0 {
		t.Fatalf("已停用账号不得发起任何 OCI 请求，实际 %d 次", ociCalls.Load())
	}
	fresh, err := st.GetHuntTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Attempts != 0 || fresh.State != store.HuntRunning {
		t.Errorf("停用账号跳过时不应改动状态或尝试次数: %+v", fresh)
	}
	if !fresh.NextAt.After(before.Add(20 * time.Second)) {
		t.Errorf("停用账号跳过后应推后 NextAt，实际 NextAt=%v (before=%v)", fresh.NextAt, before)
	}
}

func TestNoCapacityRoutesThrottleAndAccountFatalWithoutLaunching(t *testing.T) {
	t.Run("预检429直接进退避且绝不调LaunchInstance", func(t *testing.T) {
		var precheckCalls, launchCalls atomic.Int32
		st, svc := newTestHunter(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/computeCapacityReports") {
				precheckCalls.Add(1)
				return jsonResp(http.StatusTooManyRequests, `{"code":"TooManyRequests","message":"throttled"}`), nil
			}
			if strings.HasSuffix(r.URL.Path, "/instances") && r.Method == http.MethodPost {
				launchCalls.Add(1)
			}
			return jsonResp(http.StatusInternalServerError, `{"code":"InternalError","message":"unexpected"}`), nil
		}))
		ctx := context.Background()
		acc := createHunterAccount(t, st, "TYO")
		task := createReadyTask(t, st, acc.ID, true)

		start := time.Now()
		svc.attempt(ctx, task)
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("预检 429 不应在底层阻塞睡眠，实际耗时 %v", elapsed)
		}
		if precheckCalls.Load() != 1 || launchCalls.Load() != 0 {
			t.Fatalf("预检 429 后应停止本轮，实际 precheck=%d launch=%d", precheckCalls.Load(), launchCalls.Load())
		}
		fresh, err := st.GetHuntTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if fresh.State != store.HuntRunning || fresh.LastClass != "Throttled" {
			t.Errorf("任务应保持 running 并记录 Throttled，实际 %+v", fresh)
		}
		if !fresh.NextAt.After(start.Add(4 * time.Minute)) {
			t.Errorf("429 后 NextAt 应至少退避 5 分钟量级，实际 %v", fresh.NextAt.Sub(start))
		}
	})

	t.Run("预检401致命认证错误直接终止任务且不调LaunchInstance", func(t *testing.T) {
		var launchCalls atomic.Int32
		st, svc := newTestHunter(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/computeCapacityReports") {
				return jsonResp(http.StatusUnauthorized, `{"code":"NotAuthenticated","message":"bad key"}`), nil
			}
			if strings.HasSuffix(r.URL.Path, "/instances") && r.Method == http.MethodPost {
				launchCalls.Add(1)
			}
			return jsonResp(http.StatusOK, `{}`), nil
		}))
		ctx := context.Background()
		acc := createHunterAccount(t, st, "OSA")
		task := createReadyTask(t, st, acc.ID, true)

		svc.attempt(ctx, task)
		if launchCalls.Load() != 0 {
			t.Fatalf("预检 401 后不得再调用 LaunchInstance，实际 %d 次", launchCalls.Load())
		}
		fresh, err := st.GetHuntTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if fresh.State != store.HuntFailed || fresh.LastClass != "AuthFailed" {
			t.Errorf("预检 401 应把任务置为 failed/AuthFailed，实际 %+v", fresh)
		}
	})
}

func TestPreLaunchStateCheckAndCancelTaskAndRunDrain(t *testing.T) {
	t.Run("预检期间任务被暂停则发起创建前必须拦截", func(t *testing.T) {
		var launchCalls atomic.Int32
		var st *store.Store
		var taskID string
		st, svc := newTestHunter(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/computeCapacityReports") {
				// 模拟用户在预检返回 AVAILABLE 的同一刻点击了暂停（但未取消 context）。
				if _, err := st.SetHuntState(context.Background(), taskID, store.HuntPaused); err != nil {
					t.Errorf("模拟暂停失败: %v", err)
				}
				return jsonResp(http.StatusOK, `{"shapeAvailabilities":[{"instanceShape":"VM.Standard.A1.Flex","availabilityStatus":"AVAILABLE"}]}`), nil
			}
			if strings.HasSuffix(r.URL.Path, "/instances") && r.Method == http.MethodPost {
				launchCalls.Add(1)
				return jsonResp(http.StatusOK, `{"id":"ocid1.instance.oc1..created"}`), nil
			}
			return jsonResp(http.StatusOK, `{}`), nil
		}))
		acc := createHunterAccount(t, st, "TYO")
		task := createReadyTask(t, st, acc.ID, true)
		taskID = task.ID

		svc.attempt(context.Background(), task)

		if launchCalls.Load() != 0 {
			t.Fatalf("任务已暂停时绝不能再发出 LaunchInstance，实际调用 %d 次", launchCalls.Load())
		}
		fresh, err := st.GetHuntTask(context.Background(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if fresh.State != store.HuntPaused || fresh.InstanceID != "" {
			t.Errorf("任务状态应保持 paused 且无实例 ID，实际 %+v", fresh)
		}
	})

	t.Run("CancelTask与Run关停会取消在途尝试并等待WaitGroup排空", func(t *testing.T) {
		inFlight := make(chan struct{}, 2)
		st, svc := newTestHunter(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			inFlight <- struct{}{}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}))
		ctx := context.Background()

		acc1 := createHunterAccount(t, st, "AC1")
		t1 := createReadyTask(t, st, acc1.ID, true)

		// 先验证 CancelTask 能主动打断单轮 tick 派发的在途请求。
		svc.tick(ctx)
		select {
		case <-inFlight:
		case <-time.After(3 * time.Second):
			t.Fatal("等待 t1 进入在途请求超时")
		}
		if _, err := st.SetHuntState(ctx, t1.ID, store.HuntPaused); err != nil {
			t.Fatal(err)
		}
		svc.CancelTask(t1.ID)
		svc.wg.Wait()

		afterCancel, err := st.GetHuntTask(ctx, t1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterCancel.State != store.HuntPaused || afterCancel.Attempts != 0 {
			t.Errorf("CancelTask 中止的尝试不应污染已暂停任务: %+v", afterCancel)
		}

		// 再验证 Run(runCtx) 在 runCtx 取消时会取消所有在途尝试并等 wg 排空后才返回。
		acc2 := createHunterAccount(t, st, "AC2")
		_ = createReadyTask(t, st, acc2.ID, true)

		runCtx, cancelRun := context.WithCancel(context.Background())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			svc.Run(runCtx)
		}()
		svc.tick(runCtx)
		select {
		case <-inFlight:
		case <-time.After(3 * time.Second):
			t.Fatal("等待 t2 进入在途请求超时")
		}

		cancelRun()
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
			t.Fatal("Run(ctx) 在 ctx 取消后未能及时排空在途 goroutine 返回")
		}

		svc.mu.Lock()
		remaining := len(svc.inflight)
		svc.mu.Unlock()
		if remaining != 0 {
			t.Errorf("Run 返回后不应残留任何在途任务，实际 %d", remaining)
		}
	})
}

func TestTickEnforcesMaxConcurrencyAndPreventsHeadOfLineStarvation(t *testing.T) {
	blockSlow := make(chan struct{})
	slowStarted := make(chan string, 10)
	fastDone := make(chan string, 10)
	var activeCount, peakCount atomic.Int32

	var slowAccountIDs syncMapSet
	st, svc := newTestHunter(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		cur := activeCount.Add(1)
		for {
			prev := peakCount.Load()
			if cur <= prev || peakCount.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer activeCount.Add(-1)

		// 读取请求体判断是慢账号还是快账号（CreateCapacityReport 带 compartmentId = tenancyOCID）。
		body, _ := io.ReadAll(r.Body)
		if slowAccountIDs.matches(string(body)) {
			slowStarted <- string(body)
			select {
			case <-blockSlow:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		} else {
			fastDone <- string(body)
		}
		return jsonResp(http.StatusOK, `{"shapeAvailabilities":[{"instanceShape":"VM.Standard.A1.Flex","availabilityStatus":"OUT_OF_HOST_CAPACITY"}]}`), nil
	}))
	ctx := context.Background()

	// 先创建 3 个 next_at 最早的慢任务（占住 3 个槽位，还留 1 个空闲并发槽）。
	for i := 1; i <= 3; i++ {
		code := fmt.Sprintf("SL%d", i)
		acc := createHunterAccount(t, st, code)
		slowAccountIDs.add(acc.TenancyOCID)
		task := createReadyTask(t, st, acc.ID, true)
		if _, err := st.DB().Exec(`UPDATE hunt_tasks SET next_at = ? WHERE id = ?`, int64(i), task.ID); err != nil {
			t.Fatal(err)
		}
	}

	// 第一轮 tick 启动这 3 个慢任务并阻塞在网络层。
	svc.tick(ctx)
	for i := 0; i < 3; i++ {
		select {
		case <-slowStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("慢任务启动超时")
		}
	}

	// 再新增 3 个排在后面的快任务（总共 6 个到期任务 > MaxConcurrentAttempts=4）。
	for i := 1; i <= 3; i++ {
		code := fmt.Sprintf("FS%d", i)
		acc := createHunterAccount(t, st, code)
		task := createReadyTask(t, st, acc.ID, true)
		if _, err := st.DB().Exec(`UPDATE hunt_tasks SET next_at = ? WHERE id = ?`, int64(100+i), task.ID); err != nil {
			t.Fatal(err)
		}
	}

	// 第二轮 tick：虽然前 3 个慢任务在数据库里的 next_at 仍然是 1..3（排在最前），
	// DueHuntTasks 必须排除这 3 个 inflight ID，把仅剩的 1 个并发槽位分给快任务（防队头饥饿），
	// 同时总并发绝不能超过 MaxConcurrentAttempts (4)。
	svc.tick(ctx)
	select {
	case <-fastDone:
	case <-time.After(3 * time.Second):
		t.Fatal("剩余槽位被队头在途任务饿死，快任务未获得调度")
	}

	if peak := peakCount.Load(); peak > MaxConcurrentAttempts {
		t.Errorf("并发峰值 = %d，超过了上限 MaxConcurrentAttempts=%d", peak, MaxConcurrentAttempts)
	}

	close(blockSlow)
	svc.wg.Wait()
}

type syncMapSet struct {
	items []string
}

func (s *syncMapSet) add(v string) { s.items = append(s.items, v) }
func (s *syncMapSet) matches(body string) bool {
	for _, it := range s.items {
		if strings.Contains(body, it) {
			return true
		}
	}
	return false
}

func TestPrecheckRunsBeforeAutoCreateNetworkAndPropagatesResolvedSubnet(t *testing.T) {
	var capacityAvailable atomic.Bool
	var vcnCalls, subnetCalls, launchCalls atomic.Int32

	var st *store.Store
	var launchedSubnetID string

	key := make([]byte, cryptobox.KeySize)
	_, _ = rand.Read(key)
	box, _ := cryptobox.New(key)
	var err error
	st, err = store.Open(filepath.Join(t.TempDir(), "hunt_order.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/computeCapacityReports"):
			if !capacityAvailable.Load() {
				return jsonResp(http.StatusOK, `{"shapeAvailabilities":[{"instanceShape":"VM.Standard.A1.Flex","availabilityStatus":"OUT_OF_HOST_CAPACITY"}]}`), nil
			}
			return jsonResp(http.StatusOK, `{"shapeAvailabilities":[{"instanceShape":"VM.Standard.A1.Flex","availabilityStatus":"AVAILABLE"}]}`), nil
		case strings.HasSuffix(r.URL.Path, "/vcns") && r.Method == http.MethodGet:
			vcnCalls.Add(1)
			return jsonResp(http.StatusOK, `[{"id":"ocid1.vcn.oc1..auto","compartmentId":"ocid1.tenancy.oc1..aaaaty1","displayName":"ocicore-vcn","defaultRouteTableId":"ocid1.routetable.oc1..rt","defaultSecurityListId":"ocid1.securitylist.oc1..sl","ipv6CidrBlocks":["2603:c020:4015:8e00::/56"],"lifecycleState":"AVAILABLE"}]`), nil
		case strings.HasSuffix(r.URL.Path, "/subnets") && r.Method == http.MethodGet:
			subnetCalls.Add(1)
			return jsonResp(http.StatusOK, `[{"id":"ocid1.subnet.oc1..resolved","compartmentId":"ocid1.tenancy.oc1..aaaaty1","vcnId":"ocid1.vcn.oc1..auto","routeTableId":"ocid1.routetable.oc1..rt","securityListIds":["ocid1.securitylist.oc1..sl"],"ipv6CidrBlock":"2603:c020:4015:8e00::/64","prohibitPublicIpOnVnic":false,"lifecycleState":"AVAILABLE"}]`), nil
		case strings.Contains(r.URL.Path, "/subnets/") && r.Method == http.MethodGet:
			return jsonResp(http.StatusOK, `{"id":"ocid1.subnet.oc1..resolved","compartmentId":"ocid1.tenancy.oc1..aaaaty1","vcnId":"ocid1.vcn.oc1..auto","routeTableId":"ocid1.routetable.oc1..rt","securityListIds":["ocid1.securitylist.oc1..sl"],"ipv6CidrBlock":"2603:c020:4015:8e00::/64","lifecycleState":"AVAILABLE"}`), nil
		case strings.Contains(r.URL.Path, "/routeTables/") && r.Method == http.MethodGet:
			return jsonResp(http.StatusOK, `{"id":"ocid1.routetable.oc1..rt","routeRules":[{"destination":"::/0","networkEntityId":"ocid1.internetgateway.oc1..igw"}]}`), nil
		case strings.Contains(r.URL.Path, "/securityLists/") && r.Method == http.MethodGet:
			return jsonResp(http.StatusOK, `{"id":"ocid1.securitylist.oc1..sl","egressSecurityRules":[{"protocol":"all","destination":"::/0"}]}`), nil
		case strings.HasSuffix(r.URL.Path, "/instances") && r.Method == http.MethodGet:
			return jsonResp(http.StatusOK, `[]`), nil
		case strings.HasSuffix(r.URL.Path, "/instances") && r.Method == http.MethodPost:
			launchCalls.Add(1)
			return jsonResp(http.StatusOK, `{"id":"ocid1.instance.oc1..won","displayName":"arm-1"}`), nil
		default:
			return jsonResp(http.StatusOK, `{}`), nil
		}
	})

	conns := ociconn.New(st, ociconn.WithTransport(rt))
	svc := New(Deps{
		Store: st,
		Conns: conns,
		OnLaunch: func(_ context.Context, _ *store.HuntTask, _ *ociclient.Instance, _, subnetID, _ string) {
			launchedSubnetID = subnetID
		},
	})

	ctx := context.Background()
	acc := createHunterAccount(t, st, "TY1")
	specRaw, err := EncodeSpec(Spec{
		DisplayName:       "arm-1",
		Shape:             "VM.Standard.A1.Flex",
		Ocpus:             2,
		MemoryInGBs:       12,
		ImageID:           "ocid1.image.oc1..img",
		SubnetID:          "",
		AutoCreateNetwork: true,
		AssignPublicIP:    true,
		EnableIPv6:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := st.CreateHuntTask(ctx, store.HuntTask{
		AccountID:        acc.ID,
		Region:           "ap-tokyo-1",
		Name:             "auto-net-hunt",
		Spec:             specRaw,
		ADs:              "Uocm:AP-TOKYO-1-AD-1",
		State:            store.HuntRunning,
		IntervalSeconds:  60,
		PrecheckCapacity: true,
		ExpiresAt:        time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 第 1 轮：预检返回 OUT_OF_HOST_CAPACITY，绝不能提前调用 EnsureNetwork（ListVcns/ListSubnets）。
	svc.attempt(ctx, task)
	if vcnCalls.Load() != 0 || subnetCalls.Load() != 0 || launchCalls.Load() != 0 {
		t.Fatalf("预检无容量时不得触碰 VCN/Subnet/Launch，实际 vcn=%d subnet=%d launch=%d",
			vcnCalls.Load(), subnetCalls.Load(), launchCalls.Load())
	}

	// 第 2 轮：容量变为 AVAILABLE，才执行建网/复用子网并把解析后的 subnetID 传给 OnLaunch，成功后清理 ipv6Ready。
	capacityAvailable.Store(true)
	fresh, err := st.GetHuntTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	svc.attempt(ctx, fresh)

	if launchCalls.Load() != 1 {
		t.Fatalf("容量放行后应调用 1 次 LaunchInstance，实际 %d", launchCalls.Load())
	}
	if launchedSubnetID != "ocid1.subnet.oc1..resolved" {
		t.Errorf("OnLaunch 收到的 subnetID = %q，期望解析后的 ocid1.subnet.oc1..resolved", launchedSubnetID)
	}
	svc.mu.Lock()
	_, leakedIPv6 := svc.ipv6Ready[task.ID]
	svc.mu.Unlock()
	if leakedIPv6 {
		t.Error("任务成功后应清理 s.ipv6Ready[taskID]")
	}
}

func TestHardwareNotSupportedPrunesADAndFailsWhenZeroViableADsRemain(t *testing.T) {
	t.Run("多AD中部分不支持硬件时永久跳过该AD继续轮询其余AD", func(t *testing.T) {
		var queriedADs []string
		st, svc := newTestHunter(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/computeCapacityReports") {
				body, _ := io.ReadAll(r.Body)
				raw := string(body)
				if strings.Contains(raw, "AD-1") {
					queriedADs = append(queriedADs, "AD-1")
					return jsonResp(http.StatusOK, `{"shapeAvailabilities":[{"instanceShape":"VM.Standard.A1.Flex","availabilityStatus":"HARDWARE_NOT_SUPPORTED"}]}`), nil
				}
				queriedADs = append(queriedADs, "AD-2")
				return jsonResp(http.StatusOK, `{"shapeAvailabilities":[{"instanceShape":"VM.Standard.A1.Flex","availabilityStatus":"OUT_OF_HOST_CAPACITY"}]}`), nil
			}
			return jsonResp(http.StatusOK, `[]`), nil
		}))
		ctx := context.Background()
		acc := createHunterAccount(t, st, "MUL")
		specRaw, _ := EncodeSpec(Spec{
			DisplayName: "arm", Shape: "VM.Standard.A1.Flex", Ocpus: 1, MemoryInGBs: 6,
			ImageID: "ocid1.image.oc1..img", SubnetID: "ocid1.subnet.oc1..sub",
		})
		task, err := st.CreateHuntTask(ctx, store.HuntTask{
			AccountID: acc.ID, Region: "ap-tokyo-1", Name: "multi-ad",
			Spec: specRaw, ADs: "AD-1,AD-2", State: store.HuntRunning,
			IntervalSeconds: 60, PrecheckCapacity: true, ExpiresAt: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}

		for round := 0; round < 3; round++ {
			cur, err := st.GetHuntTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			svc.attempt(ctx, cur)
		}

		if strings.Join(queriedADs, ",") != "AD-1,AD-2,AD-2" {
			t.Fatalf("AD-1 返回 HARDWARE_NOT_SUPPORTED 后后续轮次应跳过 AD-1，实际序列: %v", queriedADs)
		}

		svc.CancelTask(task.ID)
		svc.mu.Lock()
		_, hasUnsupported := svc.unsupportedADs[task.ID]
		svc.mu.Unlock()
		if hasUnsupported {
			t.Error("CancelTask 应清理 unsupportedADs[taskID]")
		}
	})

	t.Run("全部候选AD均返回HARDWARE_NOT_SUPPORTED时立即失败终止", func(t *testing.T) {
		st, svc := newTestHunter(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/computeCapacityReports") {
				return jsonResp(http.StatusOK, `{"shapeAvailabilities":[{"instanceShape":"VM.Standard.A1.Flex","availabilityStatus":"HARDWARE_NOT_SUPPORTED"}]}`), nil
			}
			return jsonResp(http.StatusOK, `[]`), nil
		}))
		ctx := context.Background()
		acc := createHunterAccount(t, st, "NOH")
		task := createReadyTask(t, st, acc.ID, true)

		svc.attempt(ctx, task)

		fresh, err := st.GetHuntTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if fresh.State != store.HuntFailed {
			t.Fatalf("唯一候选 AD 返回 HARDWARE_NOT_SUPPORTED 时应立即置为 HuntFailed，实际 %+v", fresh)
		}
		svc.mu.Lock()
		_, hasUnsupported := svc.unsupportedADs[task.ID]
		svc.mu.Unlock()
		if hasUnsupported {
			t.Error("finish 终止任务后应清理 unsupportedADs[taskID]")
		}
	})
}
