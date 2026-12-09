package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
	"ocicore/internal/i18n"
)

func newTestBox(t *testing.T) *cryptobox.Box {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

// TestDualPoolConcurrentReadsAndWritesDuringOpenAuditStream 验证读写双连接池：
//   - 文件库下 ReadDB 与 DB 分离，且 ReadDB 启用了 query_only(1) 拒绝写语句；
//   - 流式 EachAudit 长时间占住一条读连接时，既不阻塞并发读，也不阻塞写操作；
//   - 含空格与特殊字符（#）的数据目录路径，以及 :memory: 内存库均可正常打开与关闭。
func TestDualPoolConcurrentReadsAndWritesDuringOpenAuditStream(t *testing.T) {
	box := newTestBox(t)
	ctx := context.Background()

	// 1. :memory: 内存库应共享同一个底层 *sql.DB，且 Close 不会重复关闭报错。
	memStore, err := Open(":memory:", box)
	if err != nil {
		t.Fatalf("打开 :memory: 库失败: %v", err)
	}
	if memStore.ReadDB() != memStore.DB() {
		t.Fatal(":memory: 模式下 ReadDB 应当复用写连接池以共享同一内存库")
	}
	if _, err := memStore.CreateUser(ctx, "mem-admin", "hash"); err != nil {
		t.Fatalf(":memory: 库写入失败: %v", err)
	}
	if n, err := memStore.CountUsers(ctx); err != nil || n != 1 {
		t.Fatalf(":memory: 库读取失败: n=%d err=%v", n, err)
	}
	if err := memStore.Close(); err != nil {
		t.Fatalf("关闭 :memory: 库失败: %v", err)
	}

	// 2. 带空格与 # 的文件路径（验证 URI 编码）。
	specialPath := filepath.Join(t.TempDir(), "dir with space #1", "oci#core test.db")
	st, err := Open(specialPath, box)
	if err != nil {
		t.Fatalf("打开含特殊字符路径的数据库失败: %v", err)
	}
	defer st.Close()

	if st.ReadDB() == st.DB() {
		t.Fatal("文件库模式下 ReadDB 必须与写连接池分离")
	}
	// 只读池必须开启 query_only(1)，任何误路由到读池的写语句都应立即报错。
	if _, err := st.ReadDB().ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES ('ro_probe', '1', 1)`); err == nil {
		t.Fatal("ReadDB 未生效 query_only(1)，竟然允许执行写操作")
	}

	for i := 0; i < 5; i++ {
		if err := st.Audit(ctx, AuditEntry{UserID: "u1", Action: "seed"}); err != nil {
			t.Fatal(err)
		}
	}

	inStream := make(chan struct{})
	releaseStream := make(chan struct{})
	streamDone := make(chan error, 1)

	go func() {
		first := true
		streamDone <- st.EachAudit(ctx, AuditFilter{}, func(e AuditEntry) error {
			if first {
				first = false
				close(inStream)
				<-releaseStream
			}
			return nil
		})
	}()

	<-inStream

	// EachAudit 持游标暂停期间，并发的读请求和写请求都必须在短超时内顺利完成（旧单连接池会在此死锁超时）。
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	if _, err := st.ListAccounts(opCtx); err != nil {
		t.Fatalf("流式导出期间并发 ListAccounts 被阻塞或失败: %v", err)
	}
	if err := st.Audit(opCtx, AuditEntry{UserID: "u2", Action: "concurrent_write"}); err != nil {
		t.Fatalf("流式导出期间并发 Audit 写入被阻塞或失败: %v", err)
	}
	job := &Job{Kind: "test", Title: "并发写任务", Status: JobQueued, Steps: []JobStep{}, CreatedAt: time.Now()}
	if err := st.SaveJob(opCtx, job); err != nil {
		t.Fatalf("流式导出期间并发 SaveJob 被阻塞或失败: %v", err)
	}

	close(releaseStream)
	if err := <-streamDone; err != nil {
		t.Fatalf("EachAudit 返回错误: %v", err)
	}
}

// TestHuntSpecSealedAtRestAndLegacyMigratedWithLastErrorScrub 验证：
//   - 新建守候任务的 spec（可能含 cloudInit 私密脚本）在库中以 enc:v1: 密文存储且绑定行 ID AAD；
//   - 升级前明文 hunt_tasks.spec 在 Open 时被自动加密且仍能正常解密读取；
//   - 升级前 notification_channels.last_error 中的明文或 i18n 信封 URL 在 Open 时被清洗脱敏。
func TestHuntSpecSealedAtRestAndLegacyMigratedWithLastErrorScrub(t *testing.T) {
	st, reopen := reopenableStore(t)
	ctx := context.Background()

	acc, err := st.CreateAccount(ctx, testAccount(t, "守候加密", "HNT", "hunt-sec"))
	if err != nil {
		t.Fatal(err)
	}

	const secretSpec = `{"shape":"VM.Standard.A1.Flex","cloudInit":"#cloud-config\nruncmd: [curl -H 'Authorization: Bearer SUPER_SECRET_TOKEN' https://internal.invalid]"}`
	created, err := st.CreateHuntTask(ctx, HuntTask{
		AccountID:       acc.ID,
		Region:          "ap-tokyo-1",
		Name:            "arm-hunt",
		Spec:            secretSpec,
		State:           HuntPaused,
		IntervalSeconds: 60,
	})
	if err != nil {
		t.Fatalf("创建守候任务失败: %v", err)
	}
	if created.Spec != secretSpec {
		t.Fatalf("CreateHuntTask 返回的 Spec 解密不匹配: %q", created.Spec)
	}

	var rawStored string
	if err := st.DB().QueryRow(`SELECT spec FROM hunt_tasks WHERE id = ?`, created.ID).Scan(&rawStored); err != nil {
		t.Fatal(err)
	}
	if !isSealed(rawStored) || strings.Contains(rawStored, "SUPER_SECRET_TOKEN") {
		t.Fatalf("hunt_tasks.spec 未加密存储: %q", rawStored)
	}

	// 造一条旧版明文 spec 的守候任务，以及两条带敏感 URL 的历史渠道 last_error（纯文本 + i18n 信封）。
	const legacyPlainSpec = `{"shape":"VM.Standard.E2.1.Micro","cloudInit":"plain-legacy-secret"}`
	now := time.Now().Unix()
	if _, err := st.DB().Exec(`
		INSERT INTO hunt_tasks (id, account_id, region, name, spec, ads, state, attempts,
			interval_seconds, precheck_capacity, next_at, created_at, updated_at)
		VALUES ('legacy-hunt', ?, 'ap-tokyo-1', 'old-hunt', ?, '', 'running', 0, 60, 1, ?, ?, ?)`,
		acc.ID, legacyPlainSpec, now, now, now); err != nil {
		t.Fatal(err)
	}

	// 迁移前也必须能兼容读出旧版明文 spec。
	if pre, err := st.GetHuntTask(ctx, "legacy-hunt"); err != nil || pre.Spec != legacyPlainSpec {
		t.Fatalf("迁移前兼容读取明文 spec 失败: err=%v spec=%q", err, pre.Spec)
	}

	ch1, err := st.CreateChannel(ctx, NewChannel{Kind: "telegram", Name: "tg", Config: map[string]string{"token": "tok"}})
	if err != nil {
		t.Fatal(err)
	}
	ch2, err := st.CreateChannel(ctx, NewChannel{Kind: "webhook", Name: "wh", Config: map[string]string{"url": "https://a.example/hook"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordChannelSend(ctx, ch1.ID, `Post "https://api.telegram.org/bot123456:SECRET_BOT_KEY/sendMessage": context deadline exceeded`); err != nil {
		t.Fatal(err)
	}
	envErr := i18n.M("store.proxy_exists") + " " + i18n.M("conn.proxy_disabled", "https://hooks.slack.com/services/T00/B00/SECRET_HOOK")
	if err := st.RecordChannelSend(ctx, ch2.ID, envErr); err != nil {
		t.Fatal(err)
	}

	st.Close()
	st = reopen()

	// 1. 验证旧版明文 hunt_tasks.spec 已被迁移为密文，且读取正常。
	var migratedSpec string
	if err := st.DB().QueryRow(`SELECT spec FROM hunt_tasks WHERE id = 'legacy-hunt'`).Scan(&migratedSpec); err != nil {
		t.Fatal(err)
	}
	if !isSealed(migratedSpec) || strings.Contains(migratedSpec, "plain-legacy-secret") {
		t.Fatalf("旧版明文 hunt_tasks.spec 未被迁移成密文: %q", migratedSpec)
	}
	due, err := st.DueHuntTasks(ctx, time.Now().Add(time.Minute), 10)
	if err != nil || len(due) != 1 || due[0].Spec != legacyPlainSpec {
		t.Fatalf("迁移后 DueHuntTasks 读取解密失败: err=%v due=%+v", err, due)
	}

	// 2. 验证两个渠道的 last_error 中的 http(s):// URL 均已被脱敏清洗。
	gotCh1, err := st.GetChannel(ctx, ch1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotCh1.LastError, "http") || strings.Contains(gotCh1.LastError, "SECRET_BOT_KEY") || !strings.Contains(gotCh1.LastError, "[REDACTED]") {
		t.Fatalf("渠道 1 历史明文 URL 未被清洗: %q", gotCh1.LastError)
	}

	gotCh2, err := st.GetChannel(ctx, ch2.ID)
	if err != nil {
		t.Fatal(err)
	}
	renderedCh2 := i18n.Render(i18n.ZH, gotCh2.LastError)
	if strings.Contains(gotCh2.LastError, "SECRET_HOOK") || strings.Contains(renderedCh2, "http") || !strings.Contains(renderedCh2, "[REDACTED]") {
		t.Fatalf("渠道 2 i18n 信封内的 URL 未被清洗: raw=%q rendered=%q", gotCh2.LastError, renderedCh2)
	}
}

// TestInstanceNotesSurvivePruneStaleAndLegacyMigration 验证独立 instance_notes 表：
//   - 旧版 instances.note 非空值在启动迁移中平滑迁入 instance_notes 并清空旧列；
//   - PruneStaleInstances 或 DeleteInstance 清掉缓存行后重新同步入库，用户手写备注绝不丢失；
//   - 清除备注（空串）后重开数据库，旧备注不会死灰复燃。
func TestInstanceNotesSurvivePruneStaleAndLegacyMigration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "notes.db")
	box := newTestBox(t)
	ctx := context.Background()

	// 先搭一份旧结构写入 instances.note，模拟升级前数据库。
	st, err := Open(dbPath, box)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := st.CreateAccount(ctx, testAccount(t, "大阪备注", "OSA", "osa-note"))
	if err != nil {
		t.Fatal(err)
	}
	inst := Instance{
		ID: "ocid1.instance.oc1..durable-note", AccountID: acc.ID, Region: "ap-osaka-1",
		DisplayName: "db-vm", LifecycleState: "RUNNING", TimeCreated: time.Now(),
	}
	if err := st.UpsertInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	// 直接往旧列 instances.note 塞数据并删除 instance_notes 行，模拟升级前状态。
	if _, err := st.DB().Exec(`DELETE FROM instance_notes; UPDATE instances SET note = '旧版遗留备注' WHERE id = ?`, inst.ID); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// 重新打开：启动迁移应将旧列迁入 instance_notes 并清空旧列。
	st, err = Open(dbPath, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	got, err := st.GetInstance(ctx, inst.ID)
	if err != nil || got.Note != "旧版遗留备注" {
		t.Fatalf("升级后未能读回旧版备注: err=%v note=%q", err, got.Note)
	}

	// 更新备注，然后模拟后台同步瞬时异常触发 PruneStaleInstances 删掉了整行缓存。
	if err := st.SetInstanceNote(ctx, inst.ID, "核心节点 · 禁删"); err != nil {
		t.Fatal(err)
	}
	pruned, err := st.PruneStaleInstances(ctx, acc.ID, "ap-osaka-1", time.Now().Add(time.Hour))
	if err != nil || pruned != 1 {
		t.Fatalf("预期清理 1 条实例缓存，实际 pruned=%d err=%v", pruned, err)
	}

	// 下一轮同步重新从 OCI 拉回该实例（OCI 不带备注，inst.Note 为空），原备注必须完好如初。
	if err := st.UpsertInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetInstance(ctx, inst.ID)
	if err != nil || got.Note != "核心节点 · 禁删" {
		t.Fatalf("PruneStaleInstances 后重同步丢失了用户备注: err=%v note=%q", err, got.Note)
	}
	list, err := st.ListInstances(ctx, InstanceFilter{AccountIDs: []string{acc.ID}})
	if err != nil || len(list) != 1 || list[0].Note != "核心节点 · 禁删" {
		t.Fatalf("ListInstances 未联表带出持久化备注: err=%v list=%+v", err, list)
	}

	// 显式清空备注后重开数据库，旧备注不应复活。
	if err := st.SetInstanceNote(ctx, inst.ID, ""); err != nil {
		t.Fatal(err)
	}
	st.Close()

	st, err = Open(dbPath, box)
	if err != nil {
		t.Fatal(err)
	}
	got, err = st.GetInstance(ctx, inst.ID)
	if err != nil || got.Note != "" {
		t.Fatalf("清空备注并重启后备注不应复辟: err=%v note=%q", err, got.Note)
	}
}

// TestAccountUpdatedAtStableOnStatusAndIdentityWrites 验证仅写连通性状态或探测身份信息时
// 不推进 accounts.updated_at（避免 ociconn 客户端连接池被周期性同步无故作废），
// 而真正的账号属性更新会推进 updated_at。
func TestAccountUpdatedAtStableOnStatusAndIdentityWrites(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	acc, err := st.CreateAccount(ctx, testAccount(t, "缓存稳定", "STB", "stable-1"))
	if err != nil {
		t.Fatal(err)
	}
	initialUpdated := acc.UpdatedAt

	if err := st.SetAccountStatus(ctx, acc.ID, StatusOK, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAccountIdentity(ctx, acc.ID, AccountIdentity{
		Regions:     []string{"ap-tokyo-1"},
		HomeRegion:  "ap-tokyo-1",
		TenancyName: "stable-tenancy",
	}); err != nil {
		t.Fatal(err)
	}

	afterPoll, err := st.GetAccount(ctx, acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !afterPoll.UpdatedAt.Equal(initialUpdated) {
		t.Fatalf("SetAccountStatus/SetAccountIdentity 不应推进 updated_at: initial=%v after=%v",
			initialUpdated, afterPoll.UpdatedAt)
	}

	newAlias := "改名后应推进"
	afterEdit, err := st.UpdateAccount(ctx, acc.ID, AccountUpdate{Alias: &newAlias})
	if err != nil {
		t.Fatal(err)
	}
	if !afterEdit.UpdatedAt.After(initialUpdated) {
		t.Fatalf("UpdateAccount 应推进 updated_at（含同秒内单调递增）: initial=%v after=%v",
			initialUpdated, afterEdit.UpdatedAt)
	}
}

// TestSettingJSONErrorPropagationCountAuditUserFilterAndAtomicDeleteJob 验证第 4 项持久化修复。
func TestSettingJSONErrorPropagationCountAuditUserFilterAndAtomicDeleteJob(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	// 1. GetSettingJSON：键不存在返回 (false, nil)，ctx 已取消时必须返回非 nil 错误而非伪装成"未配置"。
	var dst map[string]string
	ok, err := st.GetSettingJSON(ctx, "missing.key", &dst)
	if err != nil || ok {
		t.Fatalf("未设置键应返回 (false, nil)，实际 ok=%v err=%v", ok, err)
	}
	if err := st.SetSettingJSON(ctx, "custom.json", map[string]string{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.GetSettingJSON(canceledCtx, "custom.json", &dst); err == nil {
		t.Fatal("ctx 已取消时 GetSettingJSON 不应吞掉数据库/上下文错误")
	}
	if ok, err := st.GetSettingJSON(ctx, "custom.json", &dst); err != nil || !ok || dst["k"] != "v" {
		t.Fatalf("正常读取 JSON 设置失败: ok=%v err=%v dst=%v", ok, err, dst)
	}

	// 2. CountAudit 必须支持按 UserID 过滤，与 ListAudit / EachAudit 对齐。
	_ = st.Audit(ctx, AuditEntry{UserID: "u-alice", Action: "login"})
	_ = st.Audit(ctx, AuditEntry{UserID: "u-alice", Action: "logout"})
	_ = st.Audit(ctx, AuditEntry{UserID: "u-bob", Action: "login"})

	aliceCount, err := st.CountAudit(ctx, AuditFilter{UserID: "u-alice"})
	if err != nil || aliceCount != 2 {
		t.Fatalf("CountAudit 按 UserID=u-alice 统计应得 2，实际 %d (err=%v)", aliceCount, err)
	}
	bobLoginCount, err := st.CountAudit(ctx, AuditFilter{UserID: "u-bob", Action: "login"})
	if err != nil || bobLoginCount != 1 {
		t.Fatalf("CountAudit 按 UserID+Action 统计应得 1，实际 %d (err=%v)", bobLoginCount, err)
	}

	// 3. DeleteJob 原子删除已结束任务，拒绝 queued / running，缺失返回 ErrJobNotFound。
	if err := st.DeleteJob(ctx, "no-such-job"); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("删除不存在的任务应返回 ErrJobNotFound，实际: %v", err)
	}
	running := &Job{Kind: "test", Title: "running", Status: JobRunning, Steps: []JobStep{}, CreatedAt: time.Now()}
	if err := st.SaveJob(ctx, running); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteJob(ctx, running.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("删除执行中任务应返回 ErrConflict，实际: %v", err)
	}
	now := time.Now()
	running.Status = JobSucceeded
	running.FinishedAt = &now
	if err := st.SaveJob(ctx, running); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteJob(ctx, running.ID); err != nil {
		t.Fatalf("删除已结束任务失败: %v", err)
	}
	if _, err := st.GetJob(ctx, running.ID); !errors.Is(err, ErrJobNotFound) && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("任务删除后仍可查到: %v", err)
	}
}
