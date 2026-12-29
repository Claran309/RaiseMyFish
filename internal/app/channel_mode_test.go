package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/adapters/postgres"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
)

type controllableChannel struct {
	name       event.Channel
	startCount atomic.Int32
	stopCount  atomic.Int32
	running    atomic.Bool
	startedCh  chan struct{}
	stoppedCh  chan struct{}
	mu         sync.Mutex
	sent       []action.Action
}

func newControllableChannel(name event.Channel) *controllableChannel {
	return &controllableChannel{
		name:      name,
		startedCh: make(chan struct{}, 16),
		stoppedCh: make(chan struct{}, 16),
	}
}

func (c *controllableChannel) Name() event.Channel { return c.name }

func (c *controllableChannel) Start(ctx context.Context, _ event.Ingestor) error {
	c.startCount.Add(1)
	c.running.Store(true)
	select {
	case c.startedCh <- struct{}{}:
	default:
	}
	<-ctx.Done()
	c.running.Store(false)
	c.stopCount.Add(1)
	select {
	case c.stoppedCh <- struct{}{}:
	default:
	}
	return nil
}

func (c *controllableChannel) Send(_ context.Context, act action.Action) (action.Receipt, error) {
	c.mu.Lock()
	c.sent = append(c.sent, act)
	c.mu.Unlock()
	return action.Receipt{ActionID: act.ID, PlatformMsgID: "fake-" + act.ID, Verified: true, Evidence: "fake_ack"}, nil
}

func (c *controllableChannel) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{Verified: false, Evidence: "not_supported"}, nil
}

func (c *controllableChannel) Health() channel.Health {
	running := c.running.Load()
	return channel.Health{OK: running, Running: running}
}

func (c *controllableChannel) Close() error { return nil }

type spyChannelSender struct {
	mu          sync.Mutex
	sent        []action.Action
	failOnceKey map[string]bool
}

func (s *spyChannelSender) Send(_ context.Context, act action.Action) (action.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failOnceKey != nil && s.failOnceKey[act.IdempotencyKey] {
		delete(s.failOnceKey, act.IdempotencyKey)
		return action.Receipt{}, &action.Error{Code: "transient_timeout", Retryable: true}
	}
	s.sent = append(s.sent, act)
	return action.Receipt{
		ActionID:      act.ID,
		PlatformMsgID: "spy-ack-" + act.ID,
		Verified:      true,
		Evidence:      "spy_ack",
		ReceivedAt:    time.Now().UTC(),
	}, nil
}

func (s *spyChannelSender) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{Verified: false, Evidence: "not_supported"}, nil
}

func (s *spyChannelSender) countByChannel(ch event.Channel) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, act := range s.sent {
		if act.Channel == ch {
			n++
		}
	}
	return n
}

func (s *spyChannelSender) listByChannel(ch event.Channel) []action.Action {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []action.Action
	for _, act := range s.sent {
		if act.Channel == ch {
			out = append(out, act)
		}
	}
	return out
}

type testClock struct {
	mu  sync.RWMutex
	now time.Time
}

func newTestClock(t time.Time) *testClock { return &testClock{now: t.UTC()} }

func (c *testClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *testClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t.UTC()
	c.mu.Unlock()
}

func (c *testClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	c.now = c.now.Add(d)
	out := c.now
	c.mu.Unlock()
	return out
}

func eligibleDMEvent(id, selfID, peerID, msgKey, text string, occurredAt, receivedAt time.Time) event.Event {
	return event.AttachDMProvenance(event.Event{
		ID:          id,
		DedupeKey:   id,
		Source:      "bilibili-dm",
		Channel:     event.ChannelDM,
		ThreadID:    "dm:" + selfID + ":" + peerID,
		ActorID:     peerID,
		ActorName:   "观众" + peerID,
		AddresseeID: selfID + ":" + peerID,
		Kind:        event.KindMessage,
		Text:        text,
		Scope:       event.ScopeUserPrivate,
		OccurredAt:  occurredAt,
		ReceivedAt:  receivedAt,
	}, event.NewEligibleDMProvenance(selfID, peerID, msgKey, occurredAt))
}

func waitSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("等待 %s 超时", label)
	}
}

// TestChannelModeDMOffAllowsLiveReplyAndStopsCollector 验证：
// 1. 关闭私信会即时停止私信采集并阻止私信回复，同时直播弹幕仍能正常采集与回复，且写入审计；
// 2. 切换为「仅采集」会恢复私信入站采集，但禁止自动生成和发送回复。
func TestChannelModeDMOffAllowsLiveReplyAndStopsCollector(t *testing.T) {
	ctx := context.Background()
	clk := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))

	liveCh := newControllableChannel(event.ChannelLive)
	dmCh := newControllableChannel(event.ChannelDM)
	spy := &spyChannelSender{}
	autoTrue := true
	a, err := NewDemo(ctx, DemoOptions{
		SelfID:          "1000",
		SelfName:        "肥鱼",
		Now:             clk.Now,
		ActionSender:    spy,
		AutoApproveLive: &autoTrue,
		AutoApproveDM:   true,
		Channels:        []channel.Channel{liveCh, dmCh},
		Script:          llm.RuleReplier(nil, "收到啦，我在！"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	a.ChannelHealthEvery = 20 * time.Millisecond
	a.ChannelRetryMin = 20 * time.Millisecond

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- a.Run(runCtx, 5*time.Second) }()
	defer func() {
		cancelRun()
		<-runDone
	}()

	waitSignal(t, liveCh.startedCh, "直播通道启动")
	waitSignal(t, dmCh.startedCh, "私信通道启动")

	// 关闭私信通道：私信采集应即时停止，直播通道保持运行。
	updated, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "先停私信")
	if err != nil {
		t.Fatalf("关闭私信失败：%v", err)
	}
	if updated.RunMode != string(channel.ModeOff) {
		t.Fatalf("期望私信模式为 off，实际 %s", updated.RunMode)
	}
	waitSignal(t, dmCh.stoppedCh, "私信通道停止")
	if dmCh.running.Load() {
		t.Fatal("关闭私信后，私信采集器仍在运行")
	}
	if !liveCh.running.Load() {
		t.Fatal("关闭私信不应停止直播采集器")
	}

	// 同轮投递合成私信与直播弹幕：直播正常回复，私信不回复。
	tNow := clk.Now()
	if _, err := a.Ingest(ctx, eligibleDMEvent("dm-off-1", "1000", "2001", "mk-off-1", "私信你好呀？", tNow, tNow)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ingest(ctx, event.Event{
		ID: "live-on-1", DedupeKey: "live-on-1", Source: "bilibili-live",
		Channel: event.ChannelLive, ThreadID: "live:100001",
		ActorID: "3001", ActorName: "观众甲", AddresseeID: "1000",
		Kind: event.KindMessage, Text: "@肥鱼 今天精神怎么样？",
		Scope: event.ScopeRoom, OccurredAt: tNow, ReceivedAt: tNow,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "dm:1000:2001"); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "live:100001"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy.countByChannel(event.ChannelLive) != 1 {
		t.Fatalf("关闭私信时直播应正常回复 1 条，实际 %d", spy.countByChannel(event.ChannelLive))
	}
	if spy.countByChannel(event.ChannelDM) != 0 {
		t.Fatalf("关闭私信时私信不得发送回复，实际 %d", spy.countByChannel(event.ChannelDM))
	}

	// 切换私信为「仅采集」：采集器重启，入站入库，但仍不自动回复。
	tNow = clk.Advance(30 * time.Second)
	if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeCollectOnly, "operator", "观察私信入站"); err != nil {
		t.Fatalf("切换私信仅采集失败：%v", err)
	}
	waitSignal(t, dmCh.startedCh, "私信通道仅采集重启")
	if !dmCh.running.Load() || dmCh.startCount.Load() != 2 {
		t.Fatalf("仅采集应重新启动私信采集器，running=%v starts=%d", dmCh.running.Load(), dmCh.startCount.Load())
	}
	if _, err := a.Ingest(ctx, eligibleDMEvent("dm-collect-1", "1000", "2002", "mk-col-1", "仅采集期间发来一条私信？", tNow, tNow)); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "dm:1000:2002"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Stores.Events.Get(ctx, "dm-collect-1"); err != nil {
		t.Fatalf("仅采集应保留入站事件：%v", err)
	}
	if spy.countByChannel(event.ChannelDM) != 0 {
		t.Fatalf("仅采集禁止自动回复，实际发送 %d", spy.countByChannel(event.ChannelDM))
	}

	// 验证审计记录已写入。
	audits, err := a.Stores.Audit.ListAudit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	modeAudits := 0
	for _, entry := range audits {
		if entry.Action == "channel_mode_change" && entry.Subject == string(event.ChannelDM) {
			modeAudits++
		}
	}
	if modeAudits < 2 {
		t.Fatalf("期望至少 2 条私信通道模式切换审计，实际 %d", modeAudits)
	}
}

// TestChannelModeQueuedDMBlockedBeforeSend 验证切换前已排队的私信动作（待审批 / 重试排队 / 待生成机会）
// 在切换到「关闭」或「仅采集」后，实际发送前复核必拦截，绝不漏发。
func TestChannelModeQueuedDMBlockedBeforeSend(t *testing.T) {
	ctx := context.Background()
	clk := newTestClock(time.Date(2026, 11, 29, 10, 10, 0, 0, time.UTC))

	t.Run("waiting_approval_blocked_after_dm_off", func(t *testing.T) {
		spy := &spyChannelSender{}
		a, err := NewDemo(ctx, DemoOptions{
			SelfID:        "1000",
			SelfName:      "肥鱼",
			Now:           clk.Now,
			ActionSender:  spy,
			AutoApproveDM: false, // 先进人工待审队列
			Script:        llm.RuleReplier(nil, "这是一条待审私信回复。"),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)

		tNow := clk.Now()
		if _, err := a.Ingest(ctx, eligibleDMEvent("dm-q-1", "1000", "2010", "mk-q-1", "你好呀，在吗？", tNow, tNow)); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, "dm:1000:2010"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		waiting, err := a.Stores.Actions.(action.Lister).ListActions(ctx, action.StatusWaitingApproval, 10)
		if err != nil || len(waiting) != 1 {
			t.Fatalf("期望产生 1 条待审私信动作，实际 %d err=%v", len(waiting), err)
		}

		// 在批准前关闭私信通道
		if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "紧急关闭私信"); err != nil {
			t.Fatal(err)
		}
		approved, _, err := a.Operator.Approve(ctx, waiting[0].ID, "operator", "误点批准")
		if err != nil {
			t.Fatalf("Approve 应由发送前门禁收口为 dead 而非崩溃：%v", err)
		}
		if approved.Status != action.StatusDead || !strings.Contains(approved.LastError, "channel_mode_blocked:off") {
			t.Fatalf("关闭私信后已排队待审动作应被发送前复核拦截为 dead，实际 status=%s err=%s", approved.Status, approved.LastError)
		}
		if spy.countByChannel(event.ChannelDM) != 0 {
			t.Fatalf("已排队私信不得漏发，实际发送 %d", spy.countByChannel(event.ChannelDM))
		}
	})

	t.Run("retry_wait_blocked_after_dm_collect_only", func(t *testing.T) {
		tNow := clk.Now()
		dmEv := eligibleDMEvent("dm-q-2", "1000", "2011", "mk-q-2", "排队重试私信？", tNow, tNow)
		idemKey, ok := event.DMReplyIdempotencyKey(dmEv)
		if !ok {
			t.Fatal("无法生成标准私信幂等键")
		}
		spy := &spyChannelSender{failOnceKey: map[string]bool{idemKey: true}}
		a, err := NewDemo(ctx, DemoOptions{
			SelfID:        "1000",
			SelfName:      "肥鱼",
			Now:           clk.Now,
			ActionSender:  spy,
			AutoApproveDM: true,
			Script:        llm.RuleReplier(nil, "第一次超时进重试，切换模式后不准发。"),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)

		if _, err := a.Ingest(ctx, dmEv); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, "dm:1000:2011"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		retrying, err := a.Stores.Actions.(action.Lister).ListActions(ctx, action.StatusRetryWait, 10)
		if err != nil || len(retrying) != 1 {
			t.Fatalf("期望 1 条 retry_wait 私信动作，实际 %d err=%v", len(retrying), err)
		}

		// 切到「仅采集」后再恢复发送账本：重试动作必须被发送前复核拦截！
		if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeCollectOnly, "operator", "切为仅采集"); err != nil {
			t.Fatal(err)
		}
		clk.Advance(15 * time.Second)
		resumed, err := a.Dispatcher.Resume(ctx)
		if err != nil {
			t.Fatalf("Dispatcher.Resume 失败：%v", err)
		}
		if len(resumed) != 1 || resumed[0].Status != action.StatusDead || !strings.Contains(resumed[0].LastError, "channel_mode_blocked:collect_only") {
			t.Fatalf("切换为仅采集后重试中的私信必须被拦截为 dead，实际 %+v", resumed)
		}
		if spy.countByChannel(event.ChannelDM) != 0 {
			t.Fatalf("已排队重试私信不得漏发，实际发送 %d", spy.countByChannel(event.ChannelDM))
		}
	})

	t.Run("queued_open_opportunity_blocked_without_llm", func(t *testing.T) {
		llmCalls := 0
		spy := &spyChannelSender{}
		a, err := NewDemo(ctx, DemoOptions{
			SelfID:        "1000",
			SelfName:      "肥鱼",
			Now:           clk.Now,
			ActionSender:  spy,
			AutoApproveDM: true,
			Script: func(reasoner.Request) (reasoner.Response, error) {
				llmCalls++
				return reasoner.Response{Text: "不应调用模型"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)

		tNow := clk.Now()
		dmEv := eligibleDMEvent("dm-q-3", "1000", "2012", "mk-q-3", "提前排队机会？", tNow, tNow)
		if _, err := a.Ingest(ctx, dmEv); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, dmEv.ThreadID); err != nil {
			t.Fatal(err)
		}
		if err := a.Stores.Attention.SaveOpportunity(ctx, attention.Opportunity{
			ID: "opp-prequeued-dm", ThreadID: dmEv.ThreadID, Channel: event.ChannelDM,
			AddresseeID: dmEv.ActorID, AddresseeName: dmEv.ActorName, Topic: "general",
			EventIDs: []string{dmEv.ID}, Salience: 0.95, Deadline: tNow.Add(30 * time.Second),
			Mode: action.ModeDeep, Status: attention.StatusOpen, Reason: "预排队私信",
			Triggers:  []attention.Trigger{{EventID: dmEv.ID, Text: dmEv.Text, ActorID: dmEv.ActorID, ActorName: dmEv.ActorName, OccurredAt: tNow}},
			CreatedAt: tNow, UpdatedAt: tNow,
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "关闭私信"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		op, err := a.Stores.Attention.GetOpportunity(ctx, "opp-prequeued-dm")
		if err != nil {
			t.Fatal(err)
		}
		if op.Status != attention.StatusExpired || !strings.Contains(op.LastError, "channel_mode_blocked:off") {
			t.Fatalf("已排队私信机会应直接过期，实际 status=%s err=%s", op.Status, op.LastError)
		}
		if llmCalls != 0 || spy.countByChannel(event.ChannelDM) != 0 {
			t.Fatalf("关闭私信后不应调用模型或发送，llm=%d sent=%d", llmCalls, spy.countByChannel(event.ChannelDM))
		}
	})
}

func TestChannelModePersistsAcrossRestartAndNoBackfillOnReenable(t *testing.T) {
	ctx := context.Background()
	clk := newTestClock(time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC))
	shared := inmem.New()

	// 实例 1：把私信设为关闭、评论设为仅采集、直播保持自动回复。
	spy1 := &spyChannelSender{}
	autoTrue := true
	a1, err := NewDemo(ctx, DemoOptions{
		SelfID:             "1000",
		SelfName:           "肥鱼",
		Now:                clk.Now,
		Backend:            shared,
		ActionSender:       spy1,
		AutoApproveLive:    &autoTrue,
		AutoApproveDM:      true,
		AutoApproveComment: true,
		Script:             llm.RuleReplier(nil, "第一轮回复"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a1.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "先停私信"); err != nil {
		t.Fatal(err)
	}
	if _, err := a1.SetChannelMode(ctx, event.ChannelComment, channel.ModeCollectOnly, "operator", "评论仅采集"); err != nil {
		t.Fatal(err)
	}
	if err := a1.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// 在实例 2 重启前，模拟关闭期间曾有一条历史私信（T0+1m）与一条评论（T0+1m）。
	backlogTime := clk.Advance(time.Minute)

	// 实例 2：基于同一存储重启，挂载假采集器验证私信保持关闭不启动。
	liveCh2 := newControllableChannel(event.ChannelLive)
	dmCh2 := newControllableChannel(event.ChannelDM)
	spy2 := &spyChannelSender{}
	a2, err := NewDemo(ctx, DemoOptions{
		SelfID:             "1000",
		SelfName:           "肥鱼",
		Now:                clk.Now,
		Backend:            shared,
		ActionSender:       spy2,
		AutoApproveLive:    &autoTrue,
		AutoApproveDM:      true,
		AutoApproveComment: true,
		Channels:           []channel.Channel{liveCh2, dmCh2},
		Script:             llm.RuleReplier(nil, "新消息回复"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Close(ctx)
	a2.ChannelHealthEvery = 20 * time.Millisecond
	a2.ChannelRetryMin = 20 * time.Millisecond

	if a2.ChannelMode(event.ChannelDM) != channel.ModeOff {
		t.Fatalf("重启后私信应保留 off，实际 %s", a2.ChannelMode(event.ChannelDM))
	}
	if a2.ChannelMode(event.ChannelComment) != channel.ModeCollectOnly {
		t.Fatalf("重启后评论应保留 collect_only，实际 %s", a2.ChannelMode(event.ChannelComment))
	}
	if a2.ChannelMode(event.ChannelLive) != channel.ModeAutoReply {
		t.Fatalf("重启后直播应保留 auto_reply，实际 %s", a2.ChannelMode(event.ChannelLive))
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- a2.Run(runCtx, 5*time.Second) }()
	defer func() {
		cancelRun()
		<-runDone
	}()
	waitSignal(t, liveCh2.startedCh, "重启后直播采集启动")
	time.Sleep(60 * time.Millisecond)
	if dmCh2.startCount.Load() != 0 || dmCh2.running.Load() {
		t.Fatalf("重启后保持关闭的私信不得启动采集器，starts=%d running=%v", dmCh2.startCount.Load(), dmCh2.running.Load())
	}

	// 关闭/仅采集期间的入站记录：评论入站（T0+1m）。
	if _, err := a2.Ingest(ctx, event.Event{
		ID: "comment-backlog-1", DedupeKey: "comment-backlog-1", Source: "bilibili-comment",
		Channel: event.ChannelComment, ThreadID: "comment:oid-1",
		ActorID: "4001", ActorName: "评论观众", AddresseeID: "1000",
		Kind: event.KindMessage, Text: "@肥鱼 仅采集期间的评论？",
		Scope: event.ScopePublic, OccurredAt: backlogTime, ReceivedAt: backlogTime,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a2.Room.Wait(ctx, "comment:oid-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy2.countByChannel(event.ChannelComment) != 0 {
		t.Fatalf("评论仅采集期间不得回复，实际 %d", spy2.countByChannel(event.ChannelComment))
	}

	// T0+2m：重新开启私信与评论为「自动回复」；记下 auto_reply_since = T0+2m。
	enableTime := clk.Advance(time.Minute)
	if _, err := a2.SetChannelMode(ctx, event.ChannelDM, channel.ModeAutoReply, "operator", "重新开启私信"); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.SetChannelMode(ctx, event.ChannelComment, channel.ModeAutoReply, "operator", "重新开启评论"); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, dmCh2.startedCh, "重新开启后私信采集启动")

	// T0+2m10s：模拟关闭期间发生的私信（OccurredAt = backlogTime < enableTime）被重新开启后的轮询补拉到！
	tFetch := clk.Advance(10 * time.Second)
	if _, err := a2.Ingest(ctx, eligibleDMEvent("dm-backlog-fetched", "1000", "2020", "mk-back-1", "关闭期间发来的历史私信？", backlogTime, tFetch)); err != nil {
		t.Fatal(err)
	}
	if err := a2.Room.Wait(ctx, "dm:1000:2020"); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy2.countByChannel(event.ChannelDM) != 0 {
		t.Fatalf("重新开启私信不得补发关闭期间积压的历史私信，实际 %d", spy2.countByChannel(event.ChannelDM))
	}
	if spy2.countByChannel(event.ChannelComment) != 0 {
		t.Fatalf("重新开启评论不得补发仅采集期间积压的评论，实际 %d", spy2.countByChannel(event.ChannelComment))
	}

	// T0+2m20s：新到达且符合资格的私信与评论应正常回复！
	tFresh := clk.Advance(10 * time.Second)
	if _, err := a2.Ingest(ctx, eligibleDMEvent("dm-fresh-after-enable", "1000", "2021", "mk-fresh-1", "开启后的新私信你好！", tFresh, tFresh)); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.Ingest(ctx, event.Event{
		ID: "comment-fresh-after-enable", DedupeKey: "comment-fresh-after-enable", Source: "bilibili-comment",
		Channel: event.ChannelComment, ThreadID: "comment:oid-2",
		ActorID: "4002", ActorName: "新评论观众", AddresseeID: "1000",
		Kind: event.KindMessage, Text: "@肥鱼 开启后的新评论？",
		Scope: event.ScopePublic, OccurredAt: tFresh, ReceivedAt: tFresh,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a2.Room.Wait(ctx, "dm:1000:2021"); err != nil {
		t.Fatal(err)
	}
	if err := a2.Room.Wait(ctx, "comment:oid-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy2.countByChannel(event.ChannelDM) != 1 || spy2.listByChannel(event.ChannelDM)[0].ReplyToEventID != "dm-fresh-after-enable" {
		t.Fatalf("重新开启后应只回复 1 条新私信，实际 %+v", spy2.listByChannel(event.ChannelDM))
	}
	if spy2.countByChannel(event.ChannelComment) != 1 || spy2.listByChannel(event.ChannelComment)[0].ReplyToEventID != "comment-fresh-after-enable" {
		t.Fatalf("重新开启后应只回复 1 条新评论，实际 %+v", spy2.listByChannel(event.ChannelComment))
	}

	// 全局暂停优先于各通道「自动回复」设置。
	if err := a2.Operator.Pause(ctx, "operator", "全局暂停演练"); err != nil {
		t.Fatal(err)
	}
	tPause := clk.Advance(15 * time.Second)
	if _, err := a2.Ingest(ctx, eligibleDMEvent("dm-during-pause", "1000", "2022", "mk-pause-1", "暂停时发来的新私信？", tPause, tPause)); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.Ingest(ctx, event.Event{
		ID: "live-during-pause", DedupeKey: "live-during-pause", Source: "bilibili-live",
		Channel: event.ChannelLive, ThreadID: "live:100001",
		ActorID: "3002", ActorName: "暂停观众", AddresseeID: "1000",
		Kind: event.KindMessage, Text: "@肥鱼 暂停时发弹幕？",
		Scope: event.ScopeRoom, OccurredAt: tPause, ReceivedAt: tPause,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a2.Room.Wait(ctx, "dm:1000:2022"); err != nil {
		t.Fatal(err)
	}
	if err := a2.Room.Wait(ctx, "live:100001"); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy2.countByChannel(event.ChannelDM) != 1 || spy2.countByChannel(event.ChannelLive) != 0 {
		t.Fatalf("全局暂停应优先拦截所有通道回复，dm=%d live=%d", spy2.countByChannel(event.ChannelDM), spy2.countByChannel(event.ChannelLive))
	}
	_ = enableTime
}

// TestChannelModeRoomOnlyForbidsDMAndUnconfiguredShowsReason 验证房间专用入口（live_direct_only=true 且 channels.dm.enabled=false）
// 即使数据库存在历史开启记录也强制锁定私信关闭，并拒绝 API 切换，同时未配置通道给出明确原因。
func TestChannelModeRoomOnlyForbidsDMAndUnconfiguredShowsReason(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	shared := inmem.New()

	// 预先在存储里写一条历史私信开启记录，模拟此前跑过全量模式。
	if err := shared.ChannelModes.SaveChannelMode(ctx, channel.ModeSetting{
		Channel: event.ChannelDM, Mode: channel.ModeAutoReply, UpdatedBy: "operator", UpdatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := configv2.Default()
	cfg.Identity = configv2.Identity{SelfID: "1000", SelfName: "肥鱼"}
	cfg.Attention.LiveDirectOnly = true
	cfg.Channels.Live.Enabled = true
	cfg.Channels.Live.RoomID = "100001"
	cfg.Channels.DM.Enabled = false
	cfg.Channels.Comment.Enabled = false

	liveCh := newControllableChannel(event.ChannelLive)
	ctrl, err := newChannelModeController(ctx, cfg, []channel.Channel{liveCh}, shared.ChannelModes, func() time.Time { return now }, false)
	if err != nil {
		t.Fatal(err)
	}
	if ctrl.modeOf(event.ChannelDM) != channel.ModeOff {
		t.Fatalf("房间专用入口必须强制锁定私信为 off，实际 %s", ctrl.modeOf(event.ChannelDM))
	}
	if ctrl.modeOf(event.ChannelLive) != channel.ModeAutoReply {
		t.Fatalf("已配置直播通道应默认 auto_reply，实际 %s", ctrl.modeOf(event.ChannelLive))
	}
	if _, _, err := ctrl.set(ctx, event.ChannelDM, channel.ModeAutoReply, "operator", "尝试开启"); !errors.Is(err, channel.ErrModeLocked) || !strings.Contains(err.Error(), "房间专用入口") {
		t.Fatalf("房间专用入口应拒绝启用私信并说明原因，实际 %v", err)
	}
	if _, _, err := ctrl.set(ctx, event.ChannelDM, channel.ModeCollectOnly, "operator", "尝试仅采集"); !errors.Is(err, channel.ErrModeLocked) {
		t.Fatalf("房间专用入口应拒绝私信仅采集，实际 %v", err)
	}
	if _, _, err := ctrl.set(ctx, event.ChannelComment, channel.ModeCollectOnly, "operator", "尝试开启未配置评论"); !errors.Is(err, channel.ErrModeLocked) {
		t.Fatalf("未配置评论通道应拒绝切换，实际 %v", err)
	}

	accounts, err := (channelAccounts{
		channels: []channel.Channel{liveCh},
		runtime:  newChannelRuntime([]channel.Channel{liveCh}),
		modes:    ctrl,
		cfg:      cfg,
	}).ListAccounts(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 4 {
		t.Fatalf("账号页应始终展示弹幕/私信/评论/QQ 4 个通道，实际 %d", len(accounts))
	}
	byID := map[string]struct {
		configured bool
		canControl bool
		mode       string
		reason     string
	}{}
	for _, item := range accounts {
		byID[item.ID] = struct {
			configured bool
			canControl bool
			mode       string
			reason     string
		}{item.Configured, item.CanControl, item.RunMode, item.ModeLockedReason}
	}
	if !byID["live"].configured || !byID["live"].canControl || byID["live"].mode != "auto_reply" {
		t.Fatalf("直播通道状态异常：%+v", byID["live"])
	}
	if byID["dm"].configured || byID["dm"].canControl || byID["dm"].mode != "off" || !strings.Contains(byID["dm"].reason, "房间专用入口") {
		t.Fatalf("私信通道应标记房间专用锁定原因：%+v", byID["dm"])
	}
	if byID["comment"].configured || byID["comment"].canControl || byID["comment"].mode != "off" || !strings.Contains(byID["comment"].reason, "channels.comment.enabled=false") {
		t.Fatalf("未配置评论通道应给出明确未配置原因：%+v", byID["comment"])
	}
}

// TestPostgresChannelModePersistRestartAndNoBackfill 在隔离 PostgreSQL 17 上验证
// 迁移 0005、通道开关持久化、重启保留、已排队拦截与重开防补发。
func TestPostgresChannelModePersistRestartAndNoBackfill(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		dsn = os.Getenv("FISH_TEST_PG_DSN")
	}
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN/FISH_TEST_PG_DSN，跳过 PostgreSQL 通道运行开关集成测试")
	}
	ctx := context.Background()
	store, err := postgres.Open(ctx, dsn, 5*time.Second, postgres.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := postgres.Migrate(ctx, store.DB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = store.DB.Exec("DELETE FROM channel_runtime_mode WHERE channel = ?", string(event.ChannelDM)).Error
	})

	now := time.Date(2026, 11, 29, 12, 30, 0, 0, time.UTC)
	if err := store.ChannelModes.SaveChannelMode(ctx, channel.ModeSetting{
		Channel:   event.ChannelDM,
		Mode:      channel.ModeOff,
		UpdatedBy: "operator",
		Reason:    "PG持久化关闭私信",
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("保存 PG 通道开关失败：%v", err)
	}
	saved, err := store.ChannelModes.ListChannelModes(ctx)
	if err != nil {
		t.Fatalf("读取 PG 通道开关失败：%v", err)
	}
	foundOff := false
	for _, s := range saved {
		if s.Channel == event.ChannelDM && s.Mode == channel.ModeOff && s.Reason == "PG持久化关闭私信" {
			foundOff = true
		}
	}
	if !foundOff {
		t.Fatalf("未在 PG 中读回已保存的私信 off 模式：%+v", saved)
	}

	// 模拟重启后以同一个 PG ChannelModeStore 启动控制器，校验保留 off、重开后写入 auto_reply_since 并阻止旧消息。
	cfg := configv2.Default()
	cfg.Channels.Live.Enabled = true
	cfg.Channels.DM.Enabled = true
	liveCh := newControllableChannel(event.ChannelLive)
	dmCh := newControllableChannel(event.ChannelDM)
	clock := func() time.Time { return now }
	ctrl1, err := newChannelModeController(ctx, cfg, []channel.Channel{liveCh, dmCh}, store.ChannelModes, clock, false)
	if err != nil {
		t.Fatal(err)
	}
	if ctrl1.modeOf(event.ChannelDM) != channel.ModeOff {
		t.Fatalf("重启后从 PG 恢复应保持私信 off，实际 %s", ctrl1.modeOf(event.ChannelDM))
	}

	backlogAt := now.Add(30 * time.Second)
	now = now.Add(2 * time.Minute)
	enableAt := now
	if _, setting, err := ctrl1.set(ctx, event.ChannelDM, channel.ModeAutoReply, "operator", "PG重开私信"); err != nil {
		t.Fatalf("重开私信失败：%v", err)
	} else if setting.AutoReplySince == nil || !setting.AutoReplySince.Equal(enableAt) {
		t.Fatalf("重开私信应写入 auto_reply_since=%v，实际 %+v", enableAt, setting.AutoReplySince)
	}

	// 再次模拟重启，确认 auto_reply_since 也跨重启保留，旧积压事件依然被门禁拦截，新事件放行。
	ctrl2, err := newChannelModeController(ctx, cfg, []channel.Channel{liveCh, dmCh}, store.ChannelModes, clock, false)
	if err != nil {
		t.Fatal(err)
	}
	if ctrl2.modeOf(event.ChannelDM) != channel.ModeAutoReply {
		t.Fatalf("二次重启后私信应保留 auto_reply，实际 %s", ctrl2.modeOf(event.ChannelDM))
	}
	backlogEv := eligibleDMEvent("pg-dm-backlog", "1000", "2099", "mk-pg-1", "关闭期间积压", backlogAt, enableAt.Add(5*time.Second))
	if _, err := store.Events.Append(ctx, backlogEv); err != nil {
		t.Fatal(err)
	}
	err = ctrl2.checkBeforeSend(ctx, action.Action{
		Proposal:  action.Proposal{ID: "act-pg-backlog", Channel: event.ChannelDM, ReplyToEventID: backlogEv.ID},
		CreatedAt: enableAt.Add(6 * time.Second),
	}, store.Events)
	var aerr *action.Error
	if !errors.As(err, &aerr) || aerr.Code != "channel_backlog_before_enable" || !aerr.Permanent {
		t.Fatalf("二次重启后旧积压消息仍应被 auto_reply_since 永久拦截，实际 %v", err)
	}

	freshAt := enableAt.Add(15 * time.Second)
	freshEv := eligibleDMEvent("pg-dm-fresh", "1000", "2099", "mk-pg-2", "重开后的新私信", freshAt, freshAt)
	if _, err := store.Events.Append(ctx, freshEv); err != nil {
		t.Fatal(err)
	}
	if err := ctrl2.checkBeforeSend(ctx, action.Action{
		Proposal:  action.Proposal{ID: "act-pg-fresh", Channel: event.ChannelDM, ReplyToEventID: freshEv.ID},
		CreatedAt: freshAt,
	}, store.Events); err != nil {
		t.Fatalf("重开后的新私信应放行，实际 %v", err)
	}
}

type hookModeStore struct {
	inner    channel.ModeStore
	beforeFn func(channel.ModeSetting)
	afterFn  func(channel.ModeSetting)
}

func (h *hookModeStore) ListChannelModes(ctx context.Context) ([]channel.ModeSetting, error) {
	return h.inner.ListChannelModes(ctx)
}

func (h *hookModeStore) SaveChannelMode(ctx context.Context, setting channel.ModeSetting) error {
	if h.beforeFn != nil {
		h.beforeFn(setting)
	}
	err := h.inner.SaveChannelMode(ctx, setting)
	if h.afterFn != nil {
		h.afterFn(setting)
	}
	return err
}

type blockingEventLog struct {
	event.Log
	targetID string
	entered  chan struct{}
	release  chan struct{}
	once     sync.Once
}

func (b *blockingEventLog) Get(ctx context.Context, id string) (event.Event, error) {
	if id == b.targetID {
		b.once.Do(func() {
			close(b.entered)
			<-b.release
		})
	}
	return b.Log.Get(ctx, id)
}

func buildConcurrencyTestApp(
	t *testing.T,
	ctx context.Context,
	shared *inmem.Backend,
	modeStore channel.ModeStore,
	eventLog event.Log,
	channels []channel.Channel,
	clk *testClock,
) *App {
	t.Helper()
	if modeStore == nil {
		modeStore = shared.ChannelModes
	}
	if eventLog == nil {
		eventLog = shared.EventLog
	}
	shared.DB.SetNow(clk.Now)
	shared.Now = clk.Now

	cfg := configv2.Default()
	cfg.Identity = configv2.Identity{SelfID: "1000", SelfName: "肥鱼"}
	cfg.Channels.Live.Enabled = true
	cfg.Channels.Live.RoomID = "100001"
	cfg.Channels.DM.Enabled = true
	cfg.Channels.DM.SelfID = "1000"
	cfg.Action.DryRun = false
	cfg.Action.AutoApproveLive = true
	cfg.Action.AutoApproveDM = true
	cfg.Web.Enabled = false

	a, err := NewDemo(ctx, DemoOptions{
		SelfID:        "1000",
		SelfName:      "肥鱼",
		Now:           clk.Now,
		Backend:       shared,
		AutoApproveDM: true,
		Channels:      channels,
		Script:        llm.RuleReplier(nil, "测试回复"),
	})
	if err != nil {
		t.Fatal(err)
	}
	// 用带注入 modeStore / eventLog 与正式路由守卫的配置替换，精准复现生产装配行为。
	ctrl, err := newChannelModeController(ctx, cfg, channels, modeStore, clk.Now, false)
	if err != nil {
		_ = a.Close(ctx)
		t.Fatal(err)
	}
	a.Config = cfg
	a.Stores.ChannelModes = modeStore
	a.Stores.Events = eventLog
	a.channelModes = ctrl
	a.ChannelHealthEvery = 20 * time.Millisecond
	a.ChannelRetryMin = 20 * time.Millisecond

	allowGlobal := func() bool { return a.Operator.AllowReply() }
	router := newChannelRouterWithLedger(channels, eventLog, shared.Actions, "1000", clk.Now)
	router.guard.allowGlobal = allowGlobal
	router.guard.channelModes = ctrl
	sendGuard := newDMSendGuard(router, eventLog, shared.Actions, "1000", clk.Now)
	sendGuard.allowGlobal = allowGlobal
	sendGuard.channelModes = ctrl
	a.Sender = router
	actionPolicy := policy.DefaultActionPolicy()
	actionPolicy.AutoApproveLive = true
	actionPolicy.AutoApproveDM = true
	disp, err := action.NewDispatcher(shared.Actions, sendGuard, actionPolicy, clk.Now)
	if err != nil {
		_ = a.Close(ctx)
		t.Fatal(err)
	}
	a.Dispatcher = disp
	return a
}

// TestChannelModeConcurrentSwitchInterleavingKeepsRuntimeDBAndRestartConsistent 验证阻塞 1：
// 同一通道并发交错切换时，持久化存储、内存面板状态、auto_reply_since 水位、采集启停与重启后恢复保持完全一致。
func TestChannelModeConcurrentSwitchInterleavingKeepsRuntimeDBAndRestartConsistent(t *testing.T) {
	ctx := context.Background()

	t.Run("off_delayed_after_persist_while_auto_reply_wins", func(t *testing.T) {
		clk := newTestClock(time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC))
		shared := inmem.New()
		offSaved := make(chan struct{})
		releaseOff := make(chan struct{})
		var offOnce sync.Once
		hooked := &hookModeStore{
			inner: shared.ChannelModes,
			afterFn: func(s channel.ModeSetting) {
				if s.Channel == event.ChannelDM && s.Mode == channel.ModeOff {
					offOnce.Do(func() {
						close(offSaved)
						<-releaseOff
					})
				}
			},
		}

		liveCh := newControllableChannel(event.ChannelLive)
		dmCh := newControllableChannel(event.ChannelDM)
		a := buildConcurrencyTestApp(t, ctx, shared, hooked, nil, []channel.Channel{liveCh, dmCh}, clk)
		defer a.Close(ctx)

		runCtx, cancelRun := context.WithCancel(ctx)
		runDone := make(chan error, 1)
		go func() { runDone <- a.Run(runCtx, 5*time.Second) }()
		defer func() {
			cancelRun()
			<-runDone
		}()
		waitSignal(t, liveCh.startedCh, "直播启动")
		waitSignal(t, dmCh.startedCh, "私信启动")

		offErrCh := make(chan error, 1)
		go func() {
			_, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "先关闭私信")
			offErrCh <- err
		}()
		<-offSaved

		// 在「关闭」落库后、发布内存状态前，同步执行「自动回复」：既不得死锁，也不得被旧请求反向覆盖。
		clk.Advance(10 * time.Second)
		reEnableAt := clk.Now()
		if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeAutoReply, "operator", "随后切回自动回复"); err != nil {
			t.Fatalf("交错切回自动回复失败：%v", err)
		}
		close(releaseOff)
		if err := <-offErrCh; err != nil {
			t.Fatalf("先发的关闭请求返回错误：%v", err)
		}

		// 运行态、面板态、水位与采集器必须一致为 auto_reply 且采集保持运行。
		if a.ChannelMode(event.ChannelDM) != channel.ModeAutoReply {
			t.Fatalf("运行态不得被旧 off 请求覆盖，实际 %s", a.ChannelMode(event.ChannelDM))
		}
		if !dmCh.running.Load() {
			t.Fatal("旧 off 请求不得反向停止新开启的私信采集器")
		}
		accounts, err := a.listAccountsSnapshot(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		var dmAccAutoReply bool
		var dmSince *time.Time
		for _, item := range accounts {
			if item.ID == "dm" {
				dmAccAutoReply = item.RunMode == string(channel.ModeAutoReply)
				dmSince = item.AutoReplySince
			}
		}
		if !dmAccAutoReply || dmSince == nil || !dmSince.Equal(reEnableAt) {
			t.Fatalf("面板状态或防补发水位异常：auto=%v since=%v want=%v", dmAccAutoReply, dmSince, reEnableAt)
		}

		// 同库重启新实例，恢复态必须与当前运行态一致为 auto_reply。
		restarted, err := newChannelModeController(ctx, a.Config, []channel.Channel{liveCh, dmCh}, shared.ChannelModes, clk.Now, false)
		if err != nil {
			t.Fatal(err)
		}
		if restarted.modeOf(event.ChannelDM) != channel.ModeAutoReply {
			t.Fatalf("同库重启恢复态与运行态分叉：runtime=%s restarted=%s", a.ChannelMode(event.ChannelDM), restarted.modeOf(event.ChannelDM))
		}
	})

	t.Run("auto_reply_delayed_after_persist_while_off_wins", func(t *testing.T) {
		clk := newTestClock(time.Date(2026, 11, 29, 15, 5, 0, 0, time.UTC))
		shared := inmem.New()
		autoSaved := make(chan struct{})
		releaseAuto := make(chan struct{})
		var autoOnce sync.Once
		hooked := &hookModeStore{
			inner: shared.ChannelModes,
			afterFn: func(s channel.ModeSetting) {
				if s.Channel == event.ChannelDM && s.Mode == channel.ModeAutoReply {
					autoOnce.Do(func() {
						close(autoSaved)
						<-releaseAuto
					})
				}
			},
		}

		liveCh := newControllableChannel(event.ChannelLive)
		dmCh := newControllableChannel(event.ChannelDM)
		a := buildConcurrencyTestApp(t, ctx, shared, hooked, nil, []channel.Channel{liveCh, dmCh}, clk)
		defer a.Close(ctx)
		if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "初始关闭"); err != nil {
			t.Fatal(err)
		}

		runCtx, cancelRun := context.WithCancel(ctx)
		runDone := make(chan error, 1)
		go func() { runDone <- a.Run(runCtx, 5*time.Second) }()
		defer func() {
			cancelRun()
			<-runDone
		}()
		waitSignal(t, liveCh.startedCh, "直播启动")

		autoErrCh := make(chan error, 1)
		go func() {
			_, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeAutoReply, "operator", "尝试开启")
			autoErrCh <- err
		}()
		<-autoSaved

		clk.Advance(5 * time.Second)
		if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "最终确认关闭"); err != nil {
			t.Fatalf("后发关闭失败：%v", err)
		}
		close(releaseAuto)
		if err := <-autoErrCh; err != nil {
			t.Fatalf("先发开启返回错误：%v", err)
		}

		if a.ChannelMode(event.ChannelDM) != channel.ModeOff {
			t.Fatalf("旧 auto_reply 请求不得覆盖最终 off 状态，实际 %s", a.ChannelMode(event.ChannelDM))
		}
		if dmCh.running.Load() {
			t.Fatal("旧 auto_reply 请求不得启动已被最终关闭的私信采集器")
		}
		restarted, err := newChannelModeController(ctx, a.Config, []channel.Channel{liveCh, dmCh}, shared.ChannelModes, clk.Now, false)
		if err != nil {
			t.Fatal(err)
		}
		if restarted.modeOf(event.ChannelDM) != channel.ModeOff {
			t.Fatalf("重启后应一致保持 off，实际 %s", restarted.modeOf(event.ChannelDM))
		}
	})

	t.Run("stale_request_delayed_before_persist_cannot_overwrite_db", func(t *testing.T) {
		clk := newTestClock(time.Date(2026, 11, 29, 15, 10, 0, 0, time.UTC))
		shared := inmem.New()
		offEntered := make(chan struct{})
		releaseOff := make(chan struct{})
		var offOnce sync.Once
		hooked := &hookModeStore{
			inner: shared.ChannelModes,
			beforeFn: func(s channel.ModeSetting) {
				if s.Channel == event.ChannelDM && s.Mode == channel.ModeOff {
					offOnce.Do(func() {
						close(offEntered)
						<-releaseOff
					})
				}
			},
		}

		liveCh := newControllableChannel(event.ChannelLive)
		dmCh := newControllableChannel(event.ChannelDM)
		a := buildConcurrencyTestApp(t, ctx, shared, hooked, nil, []channel.Channel{liveCh, dmCh}, clk)
		defer a.Close(ctx)

		offErrCh := make(chan error, 1)
		go func() {
			_, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "落库前阻塞的关闭")
			offErrCh <- err
		}()
		<-offEntered

		clk.Advance(5 * time.Second)
		if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeAutoReply, "operator", "较新的自动回复"); err != nil {
			t.Fatal(err)
		}
		close(releaseOff)
		if err := <-offErrCh; err != nil {
			t.Fatal(err)
		}

		restarted, err := newChannelModeController(ctx, a.Config, []channel.Channel{liveCh, dmCh}, shared.ChannelModes, clk.Now, false)
		if err != nil {
			t.Fatal(err)
		}
		if a.ChannelMode(event.ChannelDM) != channel.ModeAutoReply || restarted.modeOf(event.ChannelDM) != channel.ModeAutoReply {
			t.Fatalf("落库前滞后的旧请求不得覆盖较新数据库版本：runtime=%s restarted=%s", a.ChannelMode(event.ChannelDM), restarted.modeOf(event.ChannelDM))
		}
	})
}

// TestChannelModePauseOrCloseWhileCheckingSourceStopsBeforeSender 验证阻塞 2：
// 待发私信通过初次开关检查后阻塞在来源查询时，若期间关闭私信、切为仅采集、重开刷新水位或触发全局暂停，
// 释放查询后必须在进入底层发送器前被拦下，假发送器调用次数严格为 0。
func TestChannelModePauseOrCloseWhileCheckingSourceStopsBeforeSender(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name     string
		wantCode string
		trigger  func(t *testing.T, a *App, clk *testClock)
	}{
		{
			name:     "close_dm_while_blocked_in_source_lookup",
			wantCode: "channel_mode_blocked:off",
			trigger: func(t *testing.T, a *App, _ *testClock) {
				if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "查询期间关闭私信"); err != nil {
					t.Fatalf("关闭私信失败：%v", err)
				}
			},
		},
		{
			name:     "collect_only_while_blocked_in_source_lookup",
			wantCode: "channel_mode_blocked:collect_only",
			trigger: func(t *testing.T, a *App, _ *testClock) {
				if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeCollectOnly, "operator", "查询期间切仅采集"); err != nil {
					t.Fatalf("切换仅采集失败：%v", err)
				}
			},
		},
		{
			name:     "global_pause_while_blocked_in_source_lookup",
			wantCode: "global_paused",
			trigger: func(t *testing.T, a *App, _ *testClock) {
				if err := a.Operator.Pause(ctx, "operator", "查询期间全局暂停"); err != nil {
					t.Fatalf("全局暂停失败：%v", err)
				}
			},
		},
		{
			name:     "off_then_reenable_while_blocked_blocks_backlog",
			wantCode: "channel_backlog_before_enable",
			trigger: func(t *testing.T, a *App, clk *testClock) {
				if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "operator", "先关"); err != nil {
					t.Fatalf("关闭私信失败：%v", err)
				}
				clk.Advance(5 * time.Second)
				if _, err := a.SetChannelMode(ctx, event.ChannelDM, channel.ModeAutoReply, "operator", "再开刷新水位"); err != nil {
					t.Fatalf("重开私信失败：%v", err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := newTestClock(time.Date(2026, 11, 29, 15, 20, 0, 0, time.UTC))
			shared := inmem.New()
			evID := "dm:1000:2088:mk-block-" + tc.name
			dmEv := eligibleDMEvent(evID, "1000", "2088", "mk-block-"+tc.name, "阻塞来源查询私信？", clk.Now(), clk.Now())
			if _, err := shared.EventLog.Append(ctx, dmEv); err != nil {
				t.Fatal(err)
			}

			blocker := &blockingEventLog{
				Log:      shared.EventLog,
				targetID: evID,
				entered:  make(chan struct{}),
				release:  make(chan struct{}),
			}
			liveCh := newControllableChannel(event.ChannelLive)
			dmCh := newControllableChannel(event.ChannelDM)
			a := buildConcurrencyTestApp(t, ctx, shared, nil, blocker, []channel.Channel{liveCh, dmCh}, clk)
			defer a.Close(ctx)

			type submitRes struct {
				act action.Action
				err error
			}
			done := make(chan submitRes, 1)
			go func() {
				act, err := a.Dispatcher.Submit(ctx, action.Proposal{
					IdempotencyKey: "dm-reply:1000:2088:mk-block-" + tc.name,
					ThreadID:       dmEv.ThreadID,
					Channel:        event.ChannelDM,
					ActorID:        "1000",
					AddresseeID:    "2088",
					ReplyToEventID: evID,
					Text:           "不应进入底层发送器的回复",
				})
				done <- submitRes{act: act, err: err}
			}()

			// 等动作通过初次开关检查并阻塞在来源查询中，再触发关闭或全局暂停，随后释放查询。
			waitSignal(t, blocker.entered, "动作阻塞于来源查询")
			tc.trigger(t, a, clk)
			close(blocker.release)

			res := <-done
			if res.err != nil {
				t.Fatalf("Submit 应由门禁收口为 dead 而非报错：%v", res.err)
			}
			if res.act.Status != action.StatusDead || res.act.FailureCode != tc.wantCode {
				t.Fatalf("期望动作被最终发送准入拦截为 dead/%s，实际 status=%s code=%s err=%s",
					tc.wantCode, res.act.Status, res.act.FailureCode, res.act.LastError)
			}
			dmCh.mu.Lock()
			sentCount := len(dmCh.sent)
			dmCh.mu.Unlock()
			if sentCount != 0 {
				t.Fatalf("停发/暂停生效后绝不得调用底层发送器，实际发送 %d 次", sentCount)
			}
		})
	}
}

func TestQQManagedMode(t *testing.T) {
	cfg := configv2.Default()
	cfg.Channels.QQ.Enabled = true
	c, err := newChannelModeController(t.Context(), cfg, []channel.Channel{newControllableChannel(event.ChannelQQ)}, nil, time.Now, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []channel.RunMode{channel.ModeCollectOnly, channel.ModeOff, channel.ModeAutoReply} {
		_, _, err = c.set(t.Context(), event.ChannelQQ, mode, "operator", "")
		allow, _, _ := c.roomGate(event.ChannelQQ)
		if err != nil || allow != (mode == channel.ModeAutoReply) || (c.admitModeOnly(event.ChannelQQ) == nil) != allow {
			t.Fatal(mode, allow, err)
		}
	}
}

func TestProductionConsolidationBlocked(t *testing.T) {
	a := &App{}
	a.Config.ShadowMemory.Enabled = true
	a.Config.ShadowMemory.ConsolidationEnabled = true
	a.Config.ShadowMemory.L2Enabled = true
	a.Stores.Events = &postgres.EventStore{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := New(ctx, a.Config); err == nil || !strings.Contains(err.Error(), "Reasoner") {
		t.Fatal("生产装配未提前阻断", err)
	}
	if err := a.startConsolidation(ctx); err == nil || !strings.Contains(err.Error(), "Reasoner") {
		t.Fatal("未阻断模拟巩固", err)
	}
}

func TestQQSupervisorToggle(t *testing.T) {
	ch := newControllableChannel(event.ChannelQQ)
	a, err := NewDemo(t.Context(), DemoOptions{SelfID: "bot", Channels: []channel.Channel{ch}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, 5*time.Second) }()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	waitSignal(t, ch.startedCh, "QQ 启动")
	for _, mode := range []channel.RunMode{channel.ModeOff, channel.ModeCollectOnly, channel.ModeAutoReply} {
		acc, err := a.SetChannelMode(t.Context(), event.ChannelQQ, mode, "operator", "")
		if err != nil || acc.RunMode != string(mode) {
			t.Fatal(err, acc)
		}
		switch mode {
		case channel.ModeOff:
			waitSignal(t, ch.stoppedCh, "QQ 停止")
		case channel.ModeCollectOnly:
			waitSignal(t, ch.startedCh, "QQ 恢复采集")
		case channel.ModeAutoReply:
			if acc.AutoReplySince == nil || ch.startCount.Load() != 2 {
				t.Fatal("水位缺失或重复启动")
			}
		}
	}
}
