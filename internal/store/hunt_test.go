package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
)

func TestSetHuntStateMachineAndActiveUniqueness(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	acc, err := st.CreateAccount(ctx, testAccount(t, "东京", "TYO", "tyo"))
	if err != nil {
		t.Fatal(err)
	}

	t1, err := st.CreateHuntTask(ctx, HuntTask{
		AccountID:       acc.ID,
		Region:          "ap-tokyo-1",
		Name:            "arm-1",
		Spec:            `{"shape":"VM.Standard.A1.Flex"}`,
		State:           HuntRunning,
		IntervalSeconds: 60,
	})
	if err != nil {
		t.Fatalf("创建首个守候任务失败: %v", err)
	}

	// 同账号已有 running 任务时，再创建第二个活动任务必须被部分唯一索引拦截。
	if _, err := st.CreateHuntTask(ctx, HuntTask{
		AccountID:       acc.ID,
		Region:          "ap-tokyo-1",
		Name:            "arm-dup",
		Spec:            `{"shape":"VM.Standard.A1.Flex"}`,
		State:           HuntRunning,
		IntervalSeconds: 60,
	}); !errors.Is(err, ErrHuntAlreadyRunning) {
		t.Fatalf("重复创建同账号活动任务应返回 ErrHuntAlreadyRunning，实际 %v", err)
	}

	// running 上直接调 resume 属于非法状态转换。
	if _, err := st.SetHuntState(ctx, t1.ID, HuntRunning); !errors.Is(err, ErrHuntInvalidState) {
		t.Errorf("对 running 任务调 resume 应返回 ErrHuntInvalidState，实际 %v", err)
	}

	// 暂停 t1 后再重复暂停应拒绝。
	paused, err := st.SetHuntState(ctx, t1.ID, HuntPaused)
	if err != nil || paused.State != HuntPaused {
		t.Fatalf("暂停任务失败: task=%+v err=%v", paused, err)
	}
	if _, err := st.SetHuntState(ctx, t1.ID, HuntPaused); !errors.Is(err, ErrHuntInvalidState) {
		t.Errorf("对 paused 任务再次调 pause 应返回 ErrHuntInvalidState，实际 %v", err)
	}

	// t1 暂停期间可以为同一账号新建运行中的 t2；此时恢复 t1 必须因单账号互斥被拒绝。
	t2, err := st.CreateHuntTask(ctx, HuntTask{
		AccountID:       acc.ID,
		Region:          "ap-tokyo-1",
		Name:            "arm-2",
		Spec:            `{"shape":"VM.Standard.A1.Flex"}`,
		State:           HuntRunning,
		IntervalSeconds: 60,
	})
	if err != nil {
		t.Fatalf("暂停旧任务后创建新任务应成功: %v", err)
	}
	if _, err := st.SetHuntState(ctx, t1.ID, HuntRunning); !errors.Is(err, ErrHuntAlreadyRunning) {
		t.Fatalf("同账号已有运行中任务时恢复旧任务应返回 ErrHuntAlreadyRunning，实际 %v", err)
	}

	// t2 终态结束后（failed/succeeded），不能再被 pause 或 resume；而 t1 可以正常恢复。
	if err := st.RecordHuntAttempt(ctx, t2.ID, HuntAttempt{
		Class: "QuotaExceeded", Error: "full", State: HuntFailed,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetHuntState(ctx, t2.ID, HuntRunning); !errors.Is(err, ErrHuntInvalidState) {
		t.Errorf("对 failed 任务调 resume 应返回 ErrHuntInvalidState，实际 %v", err)
	}
	if _, err := st.SetHuntState(ctx, t2.ID, HuntPaused); !errors.Is(err, ErrHuntInvalidState) {
		t.Errorf("对 failed 任务调 pause 应返回 ErrHuntInvalidState，实际 %v", err)
	}

	resumed, err := st.SetHuntState(ctx, t1.ID, HuntRunning)
	if err != nil || resumed.State != HuntRunning {
		t.Fatalf("t2 终态后恢复 t1 应成功: task=%+v err=%v", resumed, err)
	}
}

func TestRecordHuntAttemptGuardsRunningState(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	acc, err := st.CreateAccount(ctx, testAccount(t, "大阪", "OSA", "osa"))
	if err != nil {
		t.Fatal(err)
	}
	task, err := st.CreateHuntTask(ctx, HuntTask{
		AccountID:       acc.ID,
		Region:          "ap-osaka-1",
		Name:            "arm-osa",
		Spec:            `{}`,
		State:           HuntRunning,
		IntervalSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.SetHuntState(ctx, task.ID, HuntPaused); err != nil {
		t.Fatal(err)
	}

	// 已暂停的任务收到迟到的非终态或失败写回时，不应篡改 paused 状态或累加次数。
	if err := st.RecordHuntAttempt(ctx, task.ID, HuntAttempt{
		Class:  "OutOfCapacity",
		Error:  "late precheck",
		AD:     "AD-1",
		NextAt: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatalf("对已暂停任务的迟到写回应静默忽略，实际报错: %v", err)
	}
	if err := st.RecordHuntAttempt(ctx, task.ID, HuntAttempt{
		Class: "AuthFailed",
		Error: "late fail",
		State: HuntFailed,
	}); err != nil {
		t.Fatalf("对已暂停任务的迟到失败写回应静默忽略，实际报错: %v", err)
	}

	after, err := st.GetHuntTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != HuntPaused || after.Attempts != 0 || after.LastError != "" {
		t.Errorf("已暂停任务被迟到写回污染: %+v", after)
	}

	if err := st.RecordHuntAttempt(ctx, "no-such-task", HuntAttempt{Class: "Transient"}); !errors.Is(err, ErrHuntNotFound) {
		t.Errorf("不存在的任务仍应返回 ErrHuntNotFound，实际 %v", err)
	}
}

func TestDueHuntTasksExcludesInflightIDs(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	ids := make([]string, 0, 5)
	for i, code := range []string{"AC1", "AC2", "AC3", "AC4", "AC5"} {
		acc, err := st.CreateAccount(ctx, testAccount(t, code, code, code))
		if err != nil {
			t.Fatal(err)
		}
		task, err := st.CreateHuntTask(ctx, HuntTask{
			AccountID:       acc.ID,
			Region:          "ap-tokyo-1",
			Name:            code,
			Spec:            `{}`,
			State:           HuntRunning,
			IntervalSeconds: 60,
		})
		if err != nil {
			t.Fatal(err)
		}
		// 显式拉开 next_at 排序，验证队首 3 个在途任务被排除后能取到第 4 个到期任务。
		if _, err := st.DB().Exec(`UPDATE hunt_tasks SET next_at = ? WHERE id = ?`, int64(10+i), task.ID); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, task.ID)
	}

	due, err := st.DueHuntTasks(ctx, time.Unix(100, 0), 1, ids[0], ids[1], ids[2])
	if err != nil {
		t.Fatalf("DueHuntTasks 失败: %v", err)
	}
	if len(due) != 1 || due[0].ID != ids[3] {
		t.Fatalf("排除前 3 个在途任务后应选出第 4 个任务 %s，实际 %+v", ids[3], due)
	}
}

func TestMigrateDeduplicatesActiveHuntsAndEnforcesUniqueIndex(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-hunt.db")
	box, err := cryptobox.New(make([]byte, cryptobox.KeySize))
	if err != nil {
		t.Fatal(err)
	}

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(schema); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`
		INSERT INTO accounts (id, alias, code, color_index, tenancy_ocid, user_ocid, fingerprint,
			key_ciphertext, key_nonce, default_region, enabled, status, created_at, updated_at)
		VALUES ('a1', '一号', 'ONE', 1, 'ocid1.tenancy.oc1..one', 'u1', 'fp1', X'00', X'00', 'ap-tokyo-1', 1, 'ok', 1, 1);
		INSERT INTO hunt_tasks (id, account_id, region, name, spec, state, created_at, updated_at)
		VALUES
			('h1', 'a1', 'ap-tokyo-1', 'first', '{}', 'running', 1, 1),
			('h2', 'a1', 'ap-tokyo-1', 'second', '{}', 'running', 2, 2);
	`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	st, err := Open(dbPath, box)
	if err != nil {
		t.Fatalf("旧库含同账号多条活动任务时 Open 应自动降级并成功启动，实际失败: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	h1, err := st.GetHuntTask(ctx, "h1")
	if err != nil {
		t.Fatal(err)
	}
	h2, err := st.GetHuntTask(ctx, "h2")
	if err != nil {
		t.Fatal(err)
	}
	if h1.State != HuntRunning || h2.State != HuntPaused {
		t.Errorf("迁移后期望 h1=running、h2=paused，实际 h1=%s h2=%s", h1.State, h2.State)
	}
	if _, err := st.DB().Exec(`UPDATE hunt_tasks SET state = 'running' WHERE id = 'h2'`); !isUniqueViolation(err) {
		t.Errorf("idx_hunt_active_account 应在数据库层阻止同账号双活动任务，实际 err=%v", err)
	}
}
