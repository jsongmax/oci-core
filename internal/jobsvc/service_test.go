package jobsvc

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ocicore/internal/cryptobox"
	"ocicore/internal/store"
)

func newTestService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	key := make([]byte, cryptobox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := cryptobox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	svc := New(Deps{Store: st})
	t.Cleanup(svc.Wait)
	return svc, st
}

func waitFinished(t *testing.T, st *store.Store, id string) *store.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err := st.GetJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if store.JobFinished(job.Status) {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("任务 %s 没有在期限内结束", id)
	return nil
}

func TestSubmitSucceeds(t *testing.T) {
	svc, st := newTestService(t)

	job, err := svc.Submit(Spec{Kind: "test", Title: "成功"}, func(ctx context.Context, p *Progress) (Outcome, error) {
		p.Step("第一步")
		p.Set(50)
		return Outcome{Summary: "完成", Result: map[string]string{"ip": "1.2.3.4"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != store.JobQueued {
		t.Fatalf("刚提交的状态 = %s，期望 queued", job.Status)
	}

	got := waitFinished(t, st, job.ID)
	if got.Status != store.JobSucceeded || got.Progress != 100 || got.Summary != "完成" {
		t.Fatalf("结果不对：%+v", got)
	}
	if len(got.Steps) != 1 || got.Steps[0].Text != "第一步" {
		t.Fatalf("步骤不对：%+v", got.Steps)
	}
	if string(got.Result) != `{"ip":"1.2.3.4"}` {
		t.Fatalf("result = %s", got.Result)
	}
	if got.StartedAt == nil || got.FinishedAt == nil {
		t.Fatal("开始与结束时间应当都有值")
	}
}

func TestSubmitFailsAndRecoversPanic(t *testing.T) {
	svc, st := newTestService(t)

	failed, _ := svc.Submit(Spec{Kind: "test", Title: "失败"}, func(ctx context.Context, p *Progress) (Outcome, error) {
		return Outcome{}, errors.New("出错了")
	})
	panicked, _ := svc.Submit(Spec{Kind: "test", Title: "崩溃"}, func(ctx context.Context, p *Progress) (Outcome, error) {
		panic("boom")
	})

	if got := waitFinished(t, st, failed.ID); got.Status != store.JobFailed || got.Error != "出错了" {
		t.Fatalf("失败任务：%+v", got)
	}
	if got := waitFinished(t, st, panicked.ID); got.Status != store.JobFailed || got.Error == "" {
		t.Fatalf("崩溃任务应记为失败：%+v", got)
	}
}

func TestSameInstanceRunsSerially(t *testing.T) {
	svc, st := newTestService(t)

	var (
		mu      sync.Mutex
		running int
		overlap bool
	)
	body := func(ctx context.Context, p *Progress) (Outcome, error) {
		mu.Lock()
		running++
		if running > 1 {
			overlap = true
		}
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return Outcome{}, nil
	}

	var ids []string
	for i := 0; i < 3; i++ {
		job, err := svc.Submit(Spec{Kind: "test", Title: "同一台", InstanceID: "inst-1"}, body)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, job.ID)
	}
	for _, id := range ids {
		waitFinished(t, st, id)
	}
	if overlap {
		t.Fatal("同一实例上的任务不应并发执行")
	}
}

func TestCancelQueuedOnly(t *testing.T) {
	svc, st := newTestService(t)

	release := make(chan struct{})
	started := make(chan struct{})
	first, _ := svc.Submit(Spec{Kind: "test", Title: "占位", InstanceID: "inst-1"}, func(ctx context.Context, p *Progress) (Outcome, error) {
		close(started)
		<-release
		return Outcome{}, nil
	})
	<-started
	second, _ := svc.Submit(Spec{Kind: "test", Title: "排队", InstanceID: "inst-1"}, func(ctx context.Context, p *Progress) (Outcome, error) {
		t.Error("被取消的任务不应执行")
		return Outcome{}, nil
	})

	if err := svc.Cancel(context.Background(), second.ID); err != nil {
		t.Fatalf("取消排队任务失败：%v", err)
	}
	if got := waitFinished(t, st, second.ID); got.Status != store.JobCanceled {
		t.Fatalf("状态 = %s，期望 canceled", got.Status)
	}

	if err := svc.Cancel(context.Background(), first.ID); !errors.Is(err, ErrNotCancelable) {
		t.Fatalf("执行中的任务应拒绝取消，得到 %v", err)
	}
	close(release)
	waitFinished(t, st, first.ID)
}

func TestRecoverMarksInterrupted(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	now := time.Now()
	stale := &store.Job{Kind: "test", Title: "重启前", Status: store.JobRunning,
		Steps: []store.JobStep{}, CreatedAt: now, StartedAt: &now}
	if err := st.SaveJob(ctx, stale); err != nil {
		t.Fatal(err)
	}

	svc.Recover(ctx)

	got, err := st.GetJob(ctx, stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.JobInterrupted || got.FinishedAt == nil {
		t.Fatalf("重启前的任务应标为中断：%+v", got)
	}
	if err := st.DeleteJob(ctx, stale.ID); err != nil {
		t.Fatalf("已中断的任务应可删除：%v", err)
	}
}

// TestCancelRaceWithEmptyInstanceKeyNeverRunsCanceledJob 验证空 InstanceID 任务（如创建实例、同步、批量操作）
// 在并发名额充足时并发调用 Cancel，绝不会出现「Cancel 返回成功但任务体依然被执行」的竞态。
func TestCancelRaceWithEmptyInstanceKeyNeverRunsCanceledJob(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	// 1. 先占满全部并发槽位，随后提交无 InstanceID 的排队任务，在释放槽位的同时取消。
	blockers := make(chan struct{})
	allStarted := make(chan struct{})
	var startedCount atomic.Int32
	var blockerIDs []string
	for i := 0; i < maxConcurrent; i++ {
		j, err := svc.Submit(Spec{Kind: "blocker", Title: "占位"}, func(ctx context.Context, p *Progress) (Outcome, error) {
			if int(startedCount.Add(1)) == maxConcurrent {
				close(allStarted)
			}
			<-blockers
			return Outcome{}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		blockerIDs = append(blockerIDs, j.ID)
	}
	<-allStarted

	var victimRan atomic.Bool
	victim, err := svc.Submit(Spec{Kind: "launch", Title: "待取消创建"}, func(ctx context.Context, p *Progress) (Outcome, error) {
		victimRan.Store(true)
		return Outcome{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.Cancel(ctx, victim.ID); err != nil {
		t.Fatalf("取消排队中的无键任务失败: %v", err)
	}
	// 重复调用 Cancel 应当幂等成功，不会在落库窗口报 ErrNotCancelable。
	if err := svc.Cancel(ctx, victim.ID); err != nil {
		t.Fatalf("重复取消同一任务应幂等返回 nil，实际: %v", err)
	}
	close(blockers)

	got := waitFinished(t, st, victim.ID)
	if got.Status != store.JobCanceled {
		t.Fatalf("被取消任务终态 = %s，期望 canceled", got.Status)
	}
	if victimRan.Load() {
		t.Fatal("已成功取消的任务体被错误执行了")
	}
	for _, id := range blockerIDs {
		waitFinished(t, st, id)
	}

	// 2. 高频并发压力校验：槽位空闲时紧接着 Submit 立即 Cancel，若终态为 canceled 则任务体绝不能跑过。
	for i := 0; i < 60; i++ {
		var ran atomic.Bool
		gate := make(chan struct{})
		j, err := svc.Submit(Spec{Kind: "race", Title: "竞态"}, func(ctx context.Context, p *Progress) (Outcome, error) {
			ran.Store(true)
			<-gate
			return Outcome{}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		cancelErr := svc.Cancel(ctx, j.ID)
		close(gate)

		final := waitFinished(t, st, j.ID)
		if final.Status == store.JobCanceled && ran.Load() {
			t.Fatalf("第 %d 轮：终态为 canceled 但任务体实际执行了", i)
		}
		if cancelErr != nil && !errors.Is(cancelErr, ErrNotCancelable) {
			t.Fatalf("第 %d 轮：Cancel 返回非预期错误 %v", i, cancelErr)
		}
		if errors.Is(cancelErr, ErrNotCancelable) && final.Status == store.JobCanceled {
			t.Fatalf("第 %d 轮：Cancel 报不可取消但任务最终却是 canceled", i)
		}
	}
}

// TestPeriodicRuntimePruneJobs 验证长驻运行期每满 pruneEvery (32) 个完成任务会自动清理旧记录，
// 不依赖进程重启时的 Recover。
func TestPeriodicRuntimePruneJobs(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	// 先在库里快速预置超过 keepFinished (300) 条历史已完成记录。
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix() - 1000
	for i := 0; i < keepFinished+20; i++ {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO jobs (id, kind, title, status, progress, steps, created_at, finished_at)
			VALUES (?, 'seed', 'old', ?, 100, '[]', ?, ?)`,
			fmt.Sprintf("seed-%04d", i), store.JobSucceeded, now+int64(i), now+int64(i)); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// 运行恰好 pruneEvery 个轻量任务触发一次自动 PruneJobs。
	var ids []string
	for i := 0; i < pruneEvery; i++ {
		j, err := svc.Submit(Spec{Kind: "live", Title: "触发清理"}, func(ctx context.Context, p *Progress) (Outcome, error) {
			return Outcome{Summary: "ok"}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, j.ID)
	}
	for _, id := range ids {
		waitFinished(t, st, id)
	}
	svc.Wait()

	jobs, err := st.ListJobs(ctx, false, keepFinished+100)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) > keepFinished {
		t.Fatalf("运行期自动清理后残留任务数 = %d，期望不超过 %d", len(jobs), keepFinished)
	}
}
