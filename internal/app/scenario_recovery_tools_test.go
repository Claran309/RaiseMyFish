package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/operator"
)

func TestScenarioRestartRebuildsWithoutDuplicateSend(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backend := newTestBackend(now)
	sender := dryrun.New()
	script := llm.RuleReplier([]llm.Rule{{Contains: "为什么叫他 A", Reply: "因为他自己让我这么叫。"}}, "嗯。")
	opts := DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock, Backend: backend,
		Sender: sender, Script: script, AutoApproveDM: true, AutoApproveComment: true}
	first, err := NewDemo(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, first, event.Event{ID: "r1", ThreadID: "room-1", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now})
	ingest(t, ctx, first, event.Event{ID: "r2", ThreadID: "room-1", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "为什么叫他 A？", OccurredAt: now.Add(time.Second)})
	if err := first.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("首轮应发送一条：%+v", sender.Stats())
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}

	second, err := NewDemo(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(ctx)
	if err := second.Room.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	sc, err := second.Room.Snapshot(ctx, "room-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Aliases) == 0 {
		t.Fatal("重启后场景未从事件日志重建称呼")
	}
	if _, err := second.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("重启后不得重复发送：%+v", sender.Stats())
	}
}

func TestAppRunWarmsSceneBeforeAttention(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backend := newTestBackend(now)
	opts := DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock, Backend: backend,
		Script: llm.RuleReplier(nil, "嗯。")}
	first, err := NewDemo(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, first, event.Event{ID: "warm-1", ThreadID: "room-warm", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now})
	ingest(t, ctx, first, event.Event{ID: "warm-2", ThreadID: "room-warm", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "为什么叫他 A？", OccurredAt: now.Add(time.Second)})
	if err := first.Room.Wait(ctx, "room-warm"); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}

	second, err := NewDemo(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- second.Run(runCtx, time.Hour) }()
	waitFor(t, 2*time.Second, func() bool {
		if second.Room.ActorCount() == 0 {
			return false
		}
		sc, err := second.Room.Snapshot(ctx, "room-warm")
		return err == nil && len(sc.Aliases) > 0 && len(scene.OpenQuestionsFor(sc)) > 0
	})
	select {
	case <-second.WarmDone():
	case <-time.After(2 * time.Second):
		t.Fatal("Run 未完成启动恢复")
	}
	select {
	case <-second.Started():
	case <-time.After(2 * time.Second):
		t.Fatal("Run 未完成启动")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run 退出错误：%v", err)
	}
	if err := second.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestScenarioToolApprovalAndAudit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock, Backend: backend,
		Script: llm.RuleReplier(nil, "嗯。"), ToolWhitelist: []string{"read_memes"}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	executed := 0
	if err := a.Tools.Register(operator.Tool{Name: "send_dm", Risk: policy.RiskExternal,
		Executor: func(context.Context, string) (string, error) { executed++; return "sent", nil }}); err != nil {
		t.Fatal(err)
	}
	if err := a.Tools.Register(operator.Tool{Name: "read_memes", Risk: policy.RiskRead,
		Executor: func(context.Context, string) (string, error) { executed++; return "梗", nil }}); err != nil {
		t.Fatal(err)
	}
	read, err := a.Tools.Execute(ctx, operator.ToolCall{Tool: "read_memes", Actor: "owner", IdempotencyKey: "read-1"})
	if err != nil || read.Status != "ok" {
		t.Fatalf("白名单只读工具应直接执行：%+v %v", read, err)
	}
	required, err := a.Tools.Execute(ctx, operator.ToolCall{Tool: "send_dm", Actor: "owner",
		Payload: "私信内容", IdempotencyKey: "dm-1"})
	if err != nil || required.Status != "approval_required" || required.ApprovalID == "" {
		t.Fatalf("外发工具必须要求审批：%+v %v", required, err)
	}
	if executed != 1 {
		t.Fatalf("审批前不得执行外发：%d", executed)
	}
	approved, err := a.Tools.Approve(ctx, required.ApprovalID, "owner")
	if err != nil || approved.Status != "ok" || executed != 2 {
		t.Fatalf("批准后应执行一次：%+v executed=%d err=%v", approved, executed, err)
	}
	again, err := a.Tools.Execute(ctx, operator.ToolCall{Tool: "send_dm", Actor: "owner",
		Payload: "私信内容", IdempotencyKey: "dm-1"})
	if err != nil || again.Status != "ok" || executed != 2 {
		t.Fatalf("幂等键应抑制重复外发：%+v executed=%d err=%v", again, executed, err)
	}
	audits, err := a.Stores.Audit.ListAudit(ctx, 20)
	if err != nil || len(audits) < 3 {
		t.Fatalf("工具外发必须全程审计：%v %+v", err, audits)
	}
	approvals, err := a.Stores.Operator.ListApprovals(ctx, "approved", 10)
	if err != nil || len(approvals) != 1 {
		t.Fatalf("审批未落库：%v %+v", err, approvals)
	}
}

func newTestBackend(now time.Time) *inmem.Backend {
	b := inmem.New()
	b.DB.SetNow(func() time.Time { return now })
	b.Now = func() time.Time { return now }
	return b
}

func ingest(t *testing.T, ctx context.Context, a *App, e event.Event) {
	t.Helper()
	if e.ReceivedAt.IsZero() {
		e.ReceivedAt = e.OccurredAt
	}
	if _, err := a.Ingest(ctx, e); err != nil {
		t.Fatalf("写入事件失败：%v", err)
	}
}

func inmemDryrun() *dryrun.Sender { return dryrun.New() }

func NewFactGuardForTest(backend *inmem.Backend, now time.Time) *operator.FactGuard {
	return &operator.FactGuard{SelfID: "fish", Presence: backend.Self, Events: backend.EventLog,
		Now: func() time.Time { return now }}
}

var _ = strings.Contains
