package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func openTestStoreWithAccount(t *testing.T) (*Store, *Account) {
	t.Helper()
	st := newTestStore(t)
	acc, err := st.CreateAccount(context.Background(), testAccount(t, "东京", "TYO", "tyo"))
	if err != nil {
		t.Fatal(err)
	}
	return st, acc
}

func TestConfirmForceRestartDefaultAndJSONPrepopulation(t *testing.T) {
	st, err := Open(":memory:", newTestBox(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	// 1. 新库默认 ConfirmForceRestart == true。
	got, err := st.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings() failed: %v", err)
	}
	if !got.ConfirmForceRestart {
		t.Fatal("DefaultSettings / empty DB should have ConfirmForceRestart == true")
	}

	// 2. 已有旧配置行（未写 policy.confirm_force_restart）时仍保持默认 true。
	allowTerm := false
	got, err = st.UpdateSettings(ctx, SettingsUpdate{AllowTerminate: &allowTerm})
	if err != nil {
		t.Fatalf("UpdateSettings(AllowTerminate) failed: %v", err)
	}
	if got.AllowTerminate || !got.ConfirmForceRestart {
		t.Fatalf("expected AllowTerminate=false & ConfirmForceRestart=true, got %+v", got)
	}

	// 3. 显式改为 false 可持久化，再改回 true 也生效。
	confirmOff := false
	got, err = st.UpdateSettings(ctx, SettingsUpdate{ConfirmForceRestart: &confirmOff})
	if err != nil {
		t.Fatalf("UpdateSettings(ConfirmForceRestart=false) failed: %v", err)
	}
	if got.ConfirmForceRestart {
		t.Fatal("ConfirmForceRestart should persist as false")
	}
	confirmOn := true
	got, err = st.UpdateSettings(ctx, SettingsUpdate{ConfirmForceRestart: &confirmOn})
	if err != nil {
		t.Fatalf("UpdateSettings(ConfirmForceRestart=true) failed: %v", err)
	}
	if !got.ConfirmForceRestart {
		t.Fatal("ConfirmForceRestart should persist as true")
	}

	// 4. GetSettingJSON 解码不含 confirmForceRestart 的旧 JSON 时，零值 *Settings 自动预填默认 true；
	//    显式含 "confirmForceRestart": false 时精确还原为 false。
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES ('legacy.json', '{"allowTerminate":false}', 1)`); err != nil {
		t.Fatal(err)
	}
	var decoded Settings
	ok, err := st.GetSettingJSON(ctx, "legacy.json", &decoded)
	if err != nil || !ok {
		t.Fatalf("GetSettingJSON legacy failed: ok=%v err=%v", ok, err)
	}
	if decoded.AllowTerminate || !decoded.ConfirmForceRestart {
		t.Fatalf("legacy JSON should pre-populate ConfirmForceRestart=true, got %+v", decoded)
	}

	if _, err := st.DB().ExecContext(ctx,
		`UPDATE settings SET value = '{"confirmForceRestart":false}' WHERE key = 'legacy.json'`); err != nil {
		t.Fatal(err)
	}
	var decodedFalse Settings
	ok, err = st.GetSettingJSON(ctx, "legacy.json", &decodedFalse)
	if err != nil || !ok {
		t.Fatalf("GetSettingJSON explicit false failed: ok=%v err=%v", ok, err)
	}
	if decodedFalse.ConfirmForceRestart {
		t.Fatal("explicit confirmForceRestart:false in JSON must unmarshal as false")
	}
}

func TestStoreIndexesAndBootVolumeTargetedUpdate(t *testing.T) {
	st, acc := openTestStoreWithAccount(t)
	ctx := context.Background()

	// 1. 校验索引均已建立。
	for _, idxName := range []string{"idx_audit_action_id", "idx_accounts_proxy", "idx_instances_boot_volume"} {
		var found string
		if err := st.ReadDB().QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type = 'index' AND name = ?`, idxName).Scan(&found); err != nil {
			t.Errorf("missing expected SQLite index %s: %v", idxName, err)
		}
	}

	rows, err := st.ReadDB().QueryContext(ctx,
		`EXPLAIN QUERY PLAN SELECT id FROM audit_logs WHERE action = 'login' ORDER BY id DESC LIMIT 20`)
	if err != nil {
		t.Fatal(err)
	}
	var planDetails []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		planDetails = append(planDetails, detail)
	}
	rows.Close()
	if joined := strings.Join(planDetails, " | "); !strings.Contains(joined, "idx_audit_action_id") {
		t.Errorf("expected query plan to use idx_audit_action_id, got %q", joined)
	}

	// 2. UpdateInstanceBootVolume 定向更新且不冲刷 synced_at 或备注。
	if err := st.UpsertInstance(ctx, Instance{
		ID:             "inst-bv-1",
		AccountID:      acc.ID,
		Region:         "ap-tokyo-1",
		DisplayName:    "vm-1",
		LifecycleState: "RUNNING",
		BootVolumeID:   "bv-target",
		BootVolumeGB:   50,
		BootVolumeVpus: 10,
		TimeCreated:    time.Unix(1700000000, 0),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetInstanceNote(ctx, "inst-bv-1", "keep-my-note"); err != nil {
		t.Fatal(err)
	}
	oldSynced := int64(1700000123)
	if _, err := st.DB().ExecContext(ctx, `UPDATE instances SET synced_at = ? WHERE id = 'inst-bv-1'`, oldSynced); err != nil {
		t.Fatal(err)
	}

	none, err := st.UpdateInstanceBootVolume(ctx, "bv-nonexistent", 100, 20)
	if err != nil || len(none) != 0 {
		t.Fatalf("unmatched bootVolumeID expected empty result, got %v err=%v", none, err)
	}

	updated, err := st.UpdateInstanceBootVolume(ctx, "bv-target", 120, 30)
	if err != nil {
		t.Fatalf("UpdateInstanceBootVolume failed: %v", err)
	}
	if len(updated) != 1 || updated[0].BootVolumeGB != 120 || updated[0].BootVolumeVpus != 30 {
		t.Fatalf("unexpected updated slice: %+v", updated)
	}
	if updated[0].Note != "keep-my-note" {
		t.Errorf("note lost after UpdateInstanceBootVolume: %q", updated[0].Note)
	}
	if updated[0].SyncedAt.Unix() != oldSynced {
		t.Errorf("synced_at changed from %d to %d", oldSynced, updated[0].SyncedAt.Unix())
	}
}

func TestPruneHuntTasksRetainsRecentTerminalAndPreservesActiveAndPaused(t *testing.T) {
	st, acc := openTestStoreWithAccount(t)
	ctx := context.Background()

	// 创建 5 条已结束（succeeded / failed）任务 + 1 条 paused + 1 条 running。
	terminalIDs := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		state := HuntFailed
		if i%2 == 0 {
			state = HuntSucceeded
		}
		task, err := st.CreateHuntTask(ctx, HuntTask{
			AccountID:       acc.ID,
			Region:          "ap-tokyo-1",
			Name:            "done",
			Spec:            `{"shape":"VM.Standard.A1.Flex"}`,
			State:           state,
			IntervalSeconds: 60,
		})
		if err != nil {
			t.Fatal(err)
		}
		terminalIDs = append(terminalIDs, task.ID)
		ts := int64(1700000000 + i*10)
		if _, err := st.DB().ExecContext(ctx,
			`UPDATE hunt_tasks SET created_at = ?, updated_at = ? WHERE id = ?`, ts, ts, task.ID); err != nil {
			t.Fatal(err)
		}
	}

	pausedTask, err := st.CreateHuntTask(ctx, HuntTask{
		AccountID:       acc.ID,
		Region:          "ap-tokyo-1",
		Name:            "paused-keep",
		Spec:            `{}`,
		State:           HuntPaused,
		IntervalSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	runningTask, err := st.CreateHuntTask(ctx, HuntTask{
		AccountID:       acc.ID,
		Region:          "ap-tokyo-1",
		Name:            "running-keep",
		Spec:            `{}`,
		State:           HuntRunning,
		IntervalSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}

	deleted, err := st.PruneHuntTasks(ctx, 2)
	if err != nil {
		t.Fatalf("PruneHuntTasks failed: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("deleted = %d, want 3", deleted)
	}

	remaining, err := st.ListHuntTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	have := make(map[string]bool, len(remaining))
	for _, item := range remaining {
		have[item.ID] = true
	}
	for _, mustKeep := range []string{pausedTask.ID, runningTask.ID, terminalIDs[3], terminalIDs[4]} {
		if !have[mustKeep] {
			t.Errorf("expected task %s to be retained, remaining=%v", mustKeep, have)
		}
	}
	for _, mustPrune := range terminalIDs[:3] {
		if have[mustPrune] {
			t.Errorf("expected older terminal task %s to be pruned", mustPrune)
		}
	}
}
