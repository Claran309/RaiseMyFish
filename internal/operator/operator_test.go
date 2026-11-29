package operator_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/operator"
)

func TestGrowthPendingApproveRejectWithAudit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	backend.Now = func() time.Time { return now }
	actionPolicy := policy.DefaultActionPolicy()
	dispatcher, err := action.NewDispatcher(backend.Actions, dryrun.New(), actionPolicy, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	service, err := operator.New(operator.Deps{
		SelfID: "fish", Store: backend.Operator, Self: backend.Self,
		Growth: backend.Self, Actions: backend.Actions, Dispatcher: dispatcher,
		Contexts: backend.Contexts, Audit: backend.Audit, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"growth-a", "growth-b"} {
		if err := backend.Self.SaveGrowth(ctx, self.GrowthLog{
			ID: id, Kind: "belief", Candidate: "更愿意聊游戏", Evidence: []string{"e1", "e2", "e3"},
			Gate: "等待主人审批", Status: "pending", CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := service.PendingGrowth(ctx, 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("待审批列表错误：%+v %v", pending, err)
	}
	approved, err := service.ApproveGrowth(ctx, "growth-a", "owner", "证据充分")
	if err != nil || approved.Status != "approved" || approved.ApprovedBy != "owner" ||
		approved.DecisionReason != "证据充分" || approved.DecidedAt == nil {
		t.Fatalf("批准结果错误：%+v %v", approved, err)
	}
	rejected, err := service.RejectGrowth(ctx, "growth-b", "owner", "还没跨天")
	if err != nil || rejected.Status != "rejected" || rejected.DecisionReason != "还没跨天" {
		t.Fatalf("拒绝结果错误：%+v %v", rejected, err)
	}
	if _, err := service.ApproveGrowth(ctx, "growth-a", "owner", "重复"); !errors.Is(err, self.ErrGrowthNotPending) {
		t.Fatalf("重复审批应拒绝：%v", err)
	}
	pending, err = service.PendingGrowth(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("决策后不应再有 pending：%+v %v", pending, err)
	}
	audits, err := backend.Audit.ListAudit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	var approvedAudit, rejectedAudit bool
	for _, entry := range audits {
		approvedAudit = approvedAudit || entry.Action == "growth_approved" && entry.Subject == "growth-a"
		rejectedAudit = rejectedAudit || entry.Action == "growth_rejected" && entry.Subject == "growth-b"
	}
	if !approvedAudit || !rejectedAudit {
		t.Fatalf("成长审批必须写审计：%+v", audits)
	}
}

func TestPauseResumeAndModeAudit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 10, 0, 0, time.UTC)
	backend := inmem.New()
	dispatcher, err := action.NewDispatcher(backend.Actions, dryrun.New(), policy.DefaultActionPolicy(), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	service, err := operator.New(operator.Deps{
		SelfID: "fish", Store: backend.Operator, Self: backend.Self, Growth: backend.Self,
		Actions: backend.Actions, Dispatcher: dispatcher, Contexts: backend.Contexts,
		Audit: backend.Audit, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Pause(ctx, "owner", "手动暂停"); err != nil {
		t.Fatal(err)
	}
	if !service.Paused() || service.AllowReply() {
		t.Fatal("暂停后不应允许自动回复")
	}
	if err := service.Resume(ctx, "owner", "恢复"); err != nil {
		t.Fatal(err)
	}
	if service.Paused() || !service.AllowReply() {
		t.Fatal("恢复后应允许回复")
	}
	if err := service.SetMode(ctx, "owner", operator.ModeBusy); err != nil {
		t.Fatal(err)
	}
	if service.Mode() != operator.ModeBusy || !service.AllowReply() {
		t.Fatalf("busy 模式状态错误：%s", service.Mode())
	}
	audits, err := backend.Audit.ListAudit(ctx, 20)
	if err != nil || len(audits) < 3 {
		t.Fatalf("控制面操作应写审计：%+v %v", audits, err)
	}
}
