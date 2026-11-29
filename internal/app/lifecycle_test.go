package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/runtime/contextproviders"
)

func TestTransientLLMFailureRetriesSameOpportunityAndAcksOnce(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 26, 18, 0, 0, 0, time.UTC))
	now := clock.Now()
	calls := 0
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Sender: sender,
		Now: clock.Now,
		Script: func(reasoner.Request) (reasoner.Response, error) {
			calls++
			if calls == 1 {
				return reasoner.Response{}, &reasoner.Error{
					Code: "timeout", Retryable: true, Cause: context.DeadlineExceeded,
				}
			}
			return reasoner.Response{Text: "我在。"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "retry-mention", ThreadID: "live:retry", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:retry"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 0 {
		t.Fatalf("首次临时失败不应发送：%+v", sender.Stats())
	}
	waiting, err := a.Stores.Attention.ListOpportunities(ctx, attention.StatusRetryWait, 10)
	if err != nil || len(waiting) != 1 {
		t.Fatalf("机会应进入 retry_wait：%+v %v", waiting, err)
	}
	clock.Advance(3 * time.Second)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 || a.Metrics.Snapshot().ActionsAcked != 1 {
		t.Fatalf("重试后应只送达一次：sender=%+v metrics=%+v", sender.Stats(), a.Metrics.Snapshot())
	}
	clock.Advance(5 * time.Second)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("重复 tick 不得重复回复：%+v", sender.Stats())
	}
}

func TestRetryableSendFailureRetriesWithoutDuplicate(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 26, 18, 10, 0, 0, time.UTC))
	now := clock.Now()
	sender := dryrun.New()
	sender.FailNext(&action.Error{Code: "rate_limit", Retryable: true})
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Sender: sender,
		Now:    clock.Now,
		Script: llm.RuleReplier(nil, "在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "send-retry", ThreadID: "live:send-retry", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:send-retry"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 0 {
		t.Fatalf("可重试发送错误不应 ack：%+v", sender.Stats())
	}
	clock.Advance(3 * time.Second)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 || sender.Stats().Attempts != 2 {
		t.Fatalf("应重试并只送达一次：%+v", sender.Stats())
	}
}

func TestUnknownSendResumeNeverBlindResends(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 26, 18, 20, 0, 0, time.UTC))
	now := clock.Now()
	sender := &unknownSender{}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", ActionSender: sender,
		Now:    clock.Now,
		Script: llm.RuleReplier(nil, "在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "unknown-send", ThreadID: "live:unknown", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if _, err := a.Dispatcher.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.sends != 1 || sender.verifies == 0 {
		t.Fatalf("未知结果只能核验，不能重发：sends=%d verifies=%d", sender.sends, sender.verifies)
	}
	actions, err := a.Stores.Actions.(action.Lister).ListActions(ctx, action.StatusUnknown, 10)
	if err != nil || len(actions) != 1 {
		t.Fatalf("未知动作应可见：%+v %v", actions, err)
	}
}

func TestPermanentExhaustionBecomesVisibleDead(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 26, 18, 30, 0, 0, time.UTC))
	now := clock.Now()
	sender := &alwaysRetrySender{}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", ActionSender: sender,
		Now:    clock.Now,
		Script: llm.RuleReplier(nil, "在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "dead-send", ThreadID: "live:dead", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:dead"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		clock.Advance(10 * time.Minute)
	}
	opps, err := a.Stores.Attention.ListOpportunities(ctx, attention.StatusDead, 10)
	if err != nil || len(opps) != 1 {
		t.Fatalf("机会达到上限应进入 dead：%+v %v", opps, err)
	}
	actions, err := a.Stores.Actions.(action.Lister).ListActions(ctx, action.StatusDead, 10)
	if err != nil || len(actions) != 1 {
		t.Fatalf("动作达到上限应进入 dead：%+v %v", actions, err)
	}
	snaps, err := a.Stores.Contexts.ListSnapshots(ctx, "live:dead", 20)
	if err != nil {
		t.Fatal(err)
	}
	explained := false
	for _, snapshot := range snaps {
		if snapshot.Manifest.Opportunity != opps[0].ID {
			continue
		}
		explanation, explainErr := a.Explain(ctx, snapshot.ID, "")
		if explainErr != nil || explanation.Opportunity == nil ||
			explanation.Opportunity.Status != attention.StatusDead {
			t.Fatalf("explain 未暴露 dead 机会：%+v %v", explanation, explainErr)
		}
		explained = true
		break
	}
	if !explained {
		t.Fatalf("找不到 dead 机会对应快照：%+v", snaps)
	}
}

func TestAppRunResumesSendingAndOnlyRecordsReceipt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock := newMutableClock(time.Date(2026, 11, 26, 18, 40, 0, 0, time.UTC))
	now := clock.Now()
	backend := newTestBackend(now)
	opportunityID := "opp-resume"
	if err := backend.Attention.SaveOpportunity(ctx, attention.Opportunity{
		ID: opportunityID, ThreadID: "live:resume", Channel: event.ChannelLive,
		AddresseeID: "fish", AddresseeName: "鱼", EventIDs: []string{"resume-event"},
		Salience: 1, Deadline: now.Add(time.Minute), Mode: action.ModeFast,
		Status: attention.StatusClaimed, Reason: "重启恢复", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	proposal, err := (action.Proposal{
		ID: "act-resume", IdempotencyKey: "resume-key", ThreadID: "live:resume",
		Channel: event.ChannelLive, OpportunityID: opportunityID,
		ActorID: "fish", Text: "崩溃前可能已发送",
	}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := backend.Actions.Propose(ctx, proposal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Actions.Authorize(ctx, act.ID, action.Decision{
		Allowed: true, Code: "test_allowed",
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := backend.Actions.ClaimSend(ctx, act.ID); err != nil || !ok {
		t.Fatalf("模拟 sending 失败：%v %v", ok, err)
	}
	sender := &verifiedResumeSender{}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend,
		Now: clock.Now, ActionSender: sender,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(ctx, 20*time.Millisecond) }()
	waitFor(t, 2*time.Second, func() bool {
		got, getErr := backend.Actions.Get(ctx, act.ID)
		return getErr == nil && got.Status == action.StatusAcked
	})
	if sender.sends != 0 || sender.verifies == 0 {
		t.Fatalf("重启只能核验，不得重发：sends=%d verifies=%d", sender.sends, sender.verifies)
	}
	resumedOpp, err := backend.Attention.GetOpportunity(ctx, opportunityID)
	if err != nil || resumedOpp.Status != attention.StatusCompleted {
		t.Fatalf("恢复 ack 后机会未完成：%+v %v", resumedOpp, err)
	}
	cancel()
	<-runErr
}

func TestAppRunRecoversOpenOpportunityWithoutDuplicateSend(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 26, 19, 0, 0, 0, time.UTC))
	now := clock.Now()
	backend := newTestBackend(now)
	first, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend, Now: clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, first, event.Event{
		ID: "open-recover-event", ThreadID: "live:open-recover", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := first.Room.Wait(ctx, "live:open-recover"); err != nil {
		t.Fatal(err)
	}
	op := attention.Opportunity{
		ID: "opp-open-recover", ThreadID: "live:open-recover", Channel: event.ChannelLive,
		AddresseeID: "fish", AddresseeName: "鱼", Topic: "greeting",
		EventIDs: []string{"open-recover-event"}, Salience: 1, Deadline: now.Add(time.Minute),
		Mode: action.ModeFast, Status: attention.StatusOpen, Reason: "直接点名",
		Triggers: []attention.Trigger{{
			EventID: "open-recover-event", Text: "鱼你好", ActorID: "u-a",
			ActorName: "甲", OccurredAt: now,
		}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := first.Stores.Attention.SaveOpportunity(ctx, op); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	sender := dryrun.New()
	second, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend, Sender: sender, Now: clock.Now,
		Script: llm.RuleReplier(nil, "我在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	runErr := make(chan error, 1)
	go func() { runErr <- second.Run(runCtx, 10*time.Millisecond) }()
	waitFor(t, 2*time.Second, func() bool {
		return sender.Stats().Sent == 1
	})
	got, err := second.Stores.Attention.GetOpportunity(ctx, op.ID)
	if err != nil || got.Status != attention.StatusCompleted {
		t.Fatalf("恢复机会未完成：%+v %v", got, err)
	}
	if recovered, err := second.Stores.Attention.RecoverPending(ctx, time.Time{}, 10); err != nil || recovered != 0 {
		t.Fatalf("重复恢复不应改回未结状态：%d %v", recovered, err)
	}
	if _, err := second.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("重复恢复不得重复发送：%+v", sender.Stats())
	}
	cancel()
	if err := <-runErr; err != nil {
		t.Fatal(err)
	}
	if err := second.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalRejectAndResumeKeepOpportunityAndPrivateScopeConsistent(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC))
	now := clock.Now()
	backend := newTestBackend(now)
	autoLive := false
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend, Sender: sender,
		Now: clock.Now, AutoApproveLive: &autoLive,
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if strings.Contains(req.User, "只在这里") {
				return reasoner.Response{Text: "私密回复。"}, nil
			}
			return reasoner.Response{Text: "公开回复。"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "approve-live", ThreadID: "live:approve", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:approve"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	lister := a.Stores.Actions.(action.Lister)
	pending, err := lister.ListActions(ctx, action.StatusWaitingApproval, 10)
	if err != nil || len(pending) == 0 {
		t.Fatalf("直播动作应等待审批：%+v %v", pending, err)
	}
	liveAct := pending[0]
	if _, _, err := a.Operator.Approve(ctx, liveAct.ID, "owner", "测试通过"); err != nil {
		t.Fatal(err)
	}
	liveOpp, err := a.Stores.Attention.GetOpportunity(ctx, liveAct.OpportunityID)
	if err != nil || liveOpp.Status != attention.StatusCompleted {
		t.Fatalf("直播审批后机会未完成：%+v %v", liveOpp, err)
	}
	if liveAct.EventScope() != event.ScopeRoom {
		t.Fatalf("直播动作事件 scope 错误：%s", liveAct.EventScope())
	}

	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "reject-dm", ThreadID: "dm:reject", Channel: event.ChannelDM,
		ActorID: "u-dm", ActorName: "私信", AddresseeID: "u-dm", Kind: event.KindMessage,
		Text: "私下问一句可以吗？", Scope: event.ScopeUserPrivate, OccurredAt: now,
	}, "fish", "u-dm", "reject-dm"))
	if err := a.Room.Wait(ctx, "dm:reject"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err = lister.ListActions(ctx, action.StatusWaitingApproval, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("私信动作应等待审批：%+v %v", pending, err)
	}
	dmAct := pending[0]
	if _, _, err := a.Operator.Reject(ctx, dmAct.ID, "owner", "不回复私信"); err != nil {
		t.Fatal(err)
	}
	dmOpp, err := a.Stores.Attention.GetOpportunity(ctx, dmAct.OpportunityID)
	if err != nil || dmOpp.Status != attention.StatusRejected || dmOpp.LastError != "不回复私信" {
		t.Fatalf("私信拒绝后机会未收口：%+v %v", dmOpp, err)
	}

	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "approve-dm", ThreadID: "dm:approve", Channel: event.ChannelDM,
		ActorID: "u-dm2", ActorName: "另一个私信", AddresseeID: "u-dm2", Kind: event.KindMessage,
		Text: "只在这里说可以吗？", Scope: event.ScopeUserPrivate, OccurredAt: now,
	}, "fish", "u-dm2", "approve-dm"))
	if err := a.Room.Wait(ctx, "dm:approve"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err = lister.ListActions(ctx, action.StatusWaitingApproval, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("第二个私信动作应等待审批：%+v %v", pending, err)
	}
	dmAct = pending[0]
	if _, _, err := a.Operator.Approve(ctx, dmAct.ID, "owner", "同意私信"); err != nil {
		t.Fatal(err)
	}
	events, err := a.Stores.Events.List(ctx, event.Query{ThreadIDs: []string{"dm:approve"}, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundPrivate := false
	for _, item := range events {
		if item.Kind == event.KindActionSent && item.Scope == event.ScopeUserPrivate &&
			item.Text == "私密回复。" {
			foundPrivate = true
		}
		if item.Kind == event.KindActionSent && item.Scope == event.ScopeRoom {
			t.Fatalf("私信动作事件泄漏为公开 scope：%+v", item)
		}
	}
	if !foundPrivate {
		t.Fatalf("私信动作事件未按 ScopeUserPrivate 落库：%+v", events)
	}
	ingest(t, ctx, a, event.Event{
		ID: "live-after-dm", ThreadID: "live:approval-leak", Channel: event.ChannelLive,
		ActorID: "u-live", ActorName: "直播观众", AddresseeID: "fish",
		Kind: event.KindMessage, Text: "鱼你好", Salience: 1, OccurredAt: now.Add(time.Second),
	})
	if err := a.Room.Wait(ctx, "live:approval-leak"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	liveSnaps, err := a.Stores.Contexts.ListSnapshots(ctx, "live:approval-leak", 5)
	if err != nil || len(liveSnaps) == 0 {
		t.Fatalf("缺少直播上下文：%v", err)
	}
	if strings.Contains(liveSnaps[0].Rendered, "私密回复。") {
		t.Fatalf("DM 动作正文进入直播上下文：\n%s", liveSnaps[0].Rendered)
	}
}

func TestSnapshotTemporaryFailureRetriesSameOpportunity(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 26, 18, 50, 0, 0, time.UTC))
	now := clock.Now()
	backend := newTestBackend(now)
	contexts := &failOnceContexts{Store: backend.Contexts}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend, Contexts: contexts,
		Now: clock.Now, Script: llm.RuleReplier(nil, "在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "snapshot-fail", ThreadID: "live:snapshot-fail", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:snapshot-fail"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Sender.(*dryrun.Sender).Stats().Sent != 0 {
		t.Fatalf("快照临时失败不应发送")
	}
	clock.Advance(3 * time.Second)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Sender.(*dryrun.Sender).Stats().Sent != 1 {
		t.Fatalf("快照恢复后应只回复一次：%+v", a.Sender.(*dryrun.Sender).Stats())
	}
}

func TestContextCompileTemporaryFailureRetriesSameOpportunity(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 26, 18, 55, 0, 0, time.UTC))
	now := clock.Now()
	backend := newTestBackend(now)
	providers := contextproviders.All(contextproviders.Deps{
		Persona: demoPersona(), SelfID: "fish", Self: backend.Self, Memory: backend.Memory,
		Profiles: backend.Viewer, Perception: backend.Perception, Now: clock.Now,
	})
	for i := range providers {
		if providers[i].Section() == corecontext.SectionScene {
			providers[i] = &failOnceProvider{Provider: providers[i]}
		}
	}
	compiler, err := corecontext.NewCompiler(providers, nil, 3000, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend, Compiler: compiler,
		Now: clock.Now, Script: llm.RuleReplier(nil, "在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "compile-fail", ThreadID: "live:compile-fail", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:compile-fail"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Sender.(*dryrun.Sender).Stats().Sent != 0 {
		t.Fatalf("上下文编译临时失败不应发送")
	}
	clock.Advance(3 * time.Second)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Sender.(*dryrun.Sender).Stats().Sent != 1 {
		t.Fatalf("上下文恢复后应只回复一次：%+v", a.Sender.(*dryrun.Sender).Stats())
	}
}

type failOnceProvider struct {
	corecontext.Provider
	failed bool
}

func (f *failOnceProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	if !f.failed {
		f.failed = true
		return corecontext.SectionData{}, errors.New("temporary context failure")
	}
	return f.Provider.Provide(ctx, req)
}

type failOnceContexts struct {
	corecontext.Store
	failed bool
}

func (f *failOnceContexts) SaveSnapshot(ctx context.Context, snapshot corecontext.Snapshot) error {
	if !f.failed {
		f.failed = true
		return errors.New("temporary snapshot failure")
	}
	return f.Store.SaveSnapshot(ctx, snapshot)
}

type unknownSender struct {
	sends    int
	verifies int
}

func (s *unknownSender) Send(context.Context, action.Action) (action.Receipt, error) {
	s.sends++
	return action.Receipt{}, &action.Error{Code: "uncertain", Unknown: true}
}

func (s *unknownSender) Verify(context.Context, action.Action) (action.Receipt, error) {
	s.verifies++
	return action.Receipt{Verified: false}, nil
}

type alwaysRetrySender struct{}

func (*alwaysRetrySender) Send(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{}, &action.Error{Code: "rate_limit", Retryable: true}
}

func (*alwaysRetrySender) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{Verified: false}, nil
}

type verifiedResumeSender struct {
	sends    int
	verifies int
}

func (s *verifiedResumeSender) Send(context.Context, action.Action) (action.Receipt, error) {
	s.sends++
	return action.Receipt{}, errors.New("不应重发")
}

func (s *verifiedResumeSender) Verify(_ context.Context, act action.Action) (action.Receipt, error) {
	s.verifies++
	return action.Receipt{
		ActionID: act.ID, PlatformMsgID: "verified-before-crash",
		Verified: true, Evidence: "history_id", ReceivedAt: time.Now().UTC(),
	}, nil
}
