package inmem_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/runtime/jobs"
)

func TestJobStoreExpiredLeaseTakeover(t *testing.T) {
	ctx := context.Background()
	store := inmem.New().Jobs
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	j, err := store.Enqueue(ctx, "audit", json.RawMessage(`{"k":"v"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if j.Generation != 0 {
		t.Fatalf("入队初始代次应为 0：got=%d", j.Generation)
	}

	first, err := store.Claim(ctx, "worker-old", 1, now.Add(time.Second))
	if err != nil || len(first) != 1 || first[0].ID != j.ID {
		t.Fatalf("首次领取失败：got=%+v err=%v", first, err)
	}
	if first[0].Generation != 1 || first[0].LeaseOwner != "worker-old" || first[0].Attempts != 1 {
		t.Fatalf("首次领取元数据异常：%+v", first[0])
	}

	// 租约未过期时不得被其他执行者抢占
	notYet, err := store.Claim(ctx, "worker-early", 1, now.Add(30*time.Second))
	if err != nil || len(notYet) != 0 {
		t.Fatalf("租约未到期不应被抢占：got=%+v err=%v", notYet, err)
	}

	// 旧执行者退出，时钟快进 5 分钟超过 1 分钟租约
	second, err := store.Claim(ctx, "worker-new", 1, now.Add(5*time.Minute))
	if err != nil || len(second) != 1 || second[0].ID != j.ID {
		t.Fatalf("过期租约应被新执行者接管：reclaimed=%d want=1 err=%v", len(second), err)
	}
	if second[0].Generation != 2 || second[0].LeaseOwner != "worker-new" || second[0].Attempts != 2 {
		t.Fatalf("接管后元数据异常：%+v", second[0])
	}
}

func TestJobStoreStaleGenerationRejected(t *testing.T) {
	ctx := context.Background()
	store := inmem.New().Jobs
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	j, err := store.Enqueue(ctx, "audit", json.RawMessage(`{"step":1}`), now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Claim(ctx, "worker-old", 1, now)
	if err != nil || len(first) != 1 {
		t.Fatalf("首次领取失败：%v", err)
	}
	oldJob := first[0]

	// 过期后被新执行者接管，代次推进为 2
	second, err := store.Claim(ctx, "worker-new", 1, now.Add(2*time.Minute))
	if err != nil || len(second) != 1 {
		t.Fatalf("接管失败：%v", err)
	}
	newJob := second[0]

	// 旧执行者迟到 Renew / Complete / Retry / Dead 均须返回 ErrLeaseLost 且不破坏新状态
	if err := store.Renew(ctx, oldJob.ID, oldJob.Generation, now.Add(3*time.Minute)); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧代次 Renew 应返回 ErrLeaseLost：got=%v", err)
	}
	if err := store.Complete(ctx, oldJob.ID, oldJob.Generation); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧代次 Complete 应返回 ErrLeaseLost：got=%v", err)
	}
	if err := store.Retry(ctx, oldJob.ID, oldJob.Generation, "stale_err", now.Add(3*time.Minute)); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧代次 Retry 应返回 ErrLeaseLost：got=%v", err)
	}
	if err := store.Dead(ctx, oldJob, "stale_dead"); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧代次 Dead 应返回 ErrLeaseLost：got=%v", err)
	}
	dead, err := store.ListDead(ctx, 10)
	if err != nil || len(dead) != 0 {
		t.Fatalf("旧代次 Dead 不得写入死信：got=%+v err=%v", dead, err)
	}

	// 新执行者仍可正常续租并完成
	if err := store.Renew(ctx, newJob.ID, newJob.Generation, now.Add(4*time.Minute)); err != nil {
		t.Fatalf("新代次 Renew 失败：%v", err)
	}
	if err := store.Complete(ctx, newJob.ID, newJob.Generation); err != nil {
		t.Fatalf("新代次 Complete 失败：%v", err)
	}
	// 完成后再次提交应被拒绝且任务不再可领取
	if err := store.Complete(ctx, newJob.ID, newJob.Generation); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("重复 Complete 应返回 ErrLeaseLost：got=%v", err)
	}
	after, err := store.Claim(ctx, "worker-after", 1, now.Add(10*time.Minute))
	if err != nil || len(after) != 0 {
		t.Fatalf("已完成任务不得再被领取：got=%+v err=%v", after, err)
	}
	_ = j
}
