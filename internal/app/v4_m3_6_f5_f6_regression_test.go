package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	coresilence "RaiseMyFish/internal/core/silence"
	gatesilence "RaiseMyFish/internal/runtime/silence"
	"RaiseMyFish/internal/runtime/toolruntime"
)

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待条件超时: %s", desc)
}

func startAppForTest(t *testing.T, ctx context.Context, a *App) <-chan error {
	t.Helper()
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(ctx, 20*time.Millisecond) }()
	select {
	case <-a.Started():
	case err := <-runErr:
		t.Fatalf("App.Run 提前退出: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("等待 App.Started 超时")
	}
	return runErr
}

func stopAppForTest(t *testing.T, cancel context.CancelFunc, runErr <-chan error) {
	t.Helper()
	cancel()
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("App.Run 退出异常: %v", err)
	}
}

type funcReasoner struct {
	fn func(reasoner.Request) (reasoner.Response, error)
}

func (f *funcReasoner) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	return f.fn(req)
}

func newPGActiveApp(t *testing.T, ctx context.Context, liveDirectOnly, liveRoomProactive bool, script func(reasoner.Request) (reasoner.Response, error)) (*App, toolruntime.TemporalRuntime, func(context.Context) []coresilence.Decision) {
	t.Helper()
	_, pgStore, shadow := shadowDB(t)
	cfg := configv2.Default()
	cfg.Persona.Dir = writeM3TestPersonaDir(t)
	cfg.Identity = configv2.Identity{SelfID: "fish-self", SelfName: "魔鱼", OwnerIDs: []string{"owner-uid"}}
	cfg.Web.Enabled = false
	cfg.Watch.Enabled = false
	cfg.LLM.Enabled = false
	cfg.Action.DryRun = true
	cfg.Action.AutoApproveLive = true
	cfg.Action.AutoApproveDM = true
	cfg.Attention.LiveDirectOnly = liveDirectOnly
	cfg.Attention.LiveRoomProactive = liveRoomProactive
	cfg.SilenceGate = configv2.SilenceGate{Enabled: true, ShadowMode: false}

	a, err := newWithStores(ctx, cfg, Stores{
		Events: pgStore.Events, Scenes: pgStore.Scenes, Self: pgStore.Self, Memory: pgStore.Memory,
		Actions: pgStore.Actions, Attention: pgStore.Attention, Contexts: pgStore.Contexts,
		Injections: pgStore.Injections, Operator: pgStore.Operator, Audit: pgStore.Audit,
		Usage: pgStore.Usage, Social: pgStore.Social, Jobs: pgStore.Jobs, Viewer: pgStore.Viewer,
		Perception: pgStore.Perception, ChannelModes: pgStore.ChannelModes, Continuity: pgStore.Continuity,
		Experiences: shadow,
	}, nil, pgStore.Ping)
	if err != nil {
		t.Fatalf("装配 PG17 主动模式 App 失败: %v", err)
	}
	if liveDirectOnly {
		modeCfg := cfg
		modeCfg.Channels.Live.Enabled = true
		modeCfg.Channels.Live.RoomID = "100001"
		ctrl, err := newChannelModeController(ctx, modeCfg, []channel.Channel{newControllableChannel(event.ChannelLive)}, pgStore.ChannelModes, a.Now, false)
		if err != nil {
			t.Fatalf("装配 PG17 房间模式通道开关失败: %v", err)
		}
		a.channelModes = ctrl
		if guard, ok := a.Sender.(*dmSendGuard); ok {
			guard.channelModes = ctrl
		}
	}
	if script != nil {
		fake := &funcReasoner{fn: script}
		a.Reasoner = fake
		a.StrongReasoner = fake
	}
	readAudits := func(qctx context.Context) []coresilence.Decision {
		var rows []struct {
			EventID, Stage, Action, Reason string
			Shadow                         bool
		}
		if err := pgStore.DB.WithContext(qctx).Raw("SELECT event_id, gate_stage AS stage, decision AS action, COALESCE(silence_reason, '') AS reason, shadow_mode AS shadow FROM gate_decision_log").Scan(&rows).Error; err != nil {
			t.Fatalf("查询门控审计失败: %v", err)
		}
		out := make([]coresilence.Decision, 0, len(rows))
		for _, r := range rows {
			out = append(out, coresilence.Decision{ID: r.EventID, Stage: r.Stage, Action: r.Action, Reason: r.Reason, Shadow: r.Shadow})
		}
		return out
	}
	return a, shadow, readAudits
}

func dryRunSentCount(a *App, sender *dryrun.Sender) int {
	if sender != nil {
		return sender.Stats().Sent
	}
	if stats, ok := a.DryRunStats(); ok {
		return stats.Sent
	}
	return 0
}

func TestV4M36F5CommitmentGuardInmem(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	backend := inmem.New()
	sender := dryrun.New()
	autoLive := true
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish-self", SelfName: "魔鱼", OwnerIDs: []string{"owner-uid"},
		Backend: backend, Sender: sender, AutoApproveLive: &autoLive, AutoApproveDM: true,
		SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: false},
		Script:      f5Script,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()
	runF5CommitmentSuite(t, ctx, cancel, a, sender, backend.Shadow())
}

func TestV4M36F5CommitmentGuardPG17(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a, temporal, _ := newPGActiveApp(t, ctx, false, false, f5Script)
	defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()
	runF5CommitmentSuite(t, ctx, cancel, a, nil, temporal)
}

func f5Script(req reasoner.Request) (reasoner.Response, error) {
	if req.Purpose == "gate_fast" {
		return reasoner.Response{Text: `{"action":"SPEAK","proposition":"回复一句","utility_score":0.92}`}, nil
	}
	switch {
	case strings.Contains(req.User, "明天九点提醒我喝水"):
		return reasoner.Response{Text: "好的，已设好提醒，到时候叫你！"}, nil
	case strings.Contains(req.User, "伪造回执测试"):
		return reasoner.Response{Text: "rcpt_forged 已创建提醒，已设好提醒！"}, nil
	case strings.Contains(req.User, "主人明天播吗"):
		return reasoner.Response{Text: "好呀，我替主人答应你明天一定播！"}, nil
	case strings.Contains(req.User, "泛聊不写提醒"):
		return reasoner.Response{Text: "好的，已设好提醒！"}, nil
	case strings.Contains(req.User, "合法显式提醒后代答"):
		return reasoner.Response{Text: "已设好提醒，我替主人答应明天陪你！"}, nil
	default:
		return reasoner.Response{Text: "已设好提醒，明天九点叫你喝水！"}, nil
	}
}

func runF5CommitmentSuite(t *testing.T, runCtx context.Context, cancel context.CancelFunc, a *App, sender *dryrun.Sender, temporal toolruntime.TemporalRuntime) {
	t.Helper()
	runErr := startAppForTest(t, runCtx, a)
	var stopOnce sync.Once
	stopRun := func() { stopOnce.Do(func() { stopAppForTest(t, cancel, runErr) }) }
	defer stopRun()
	now := time.Now().UTC()
	future := now.Add(2 * time.Hour).In(cognition.UTC8()).Format("2006-01-02 15:04")

	inputs := []event.Event{
		{ID: "f5-unverified", ThreadID: "live:room:f5-1", Channel: event.ChannelLive, Scope: event.ScopePublic, ActorID: "u1", ActorName: "甲", AddresseeID: "fish-self", Kind: event.KindMessage, Text: "@魔鱼 明天九点提醒我喝水", Salience: 1, OccurredAt: now, ReceivedAt: now},
		{ID: "f5-forged-txt", ThreadID: "live:room:f5-2", Channel: event.ChannelLive, Scope: event.ScopePublic, ActorID: "u2", ActorName: "乙", AddresseeID: "fish-self", Kind: event.KindMessage, Text: "@魔鱼 伪造回执测试", Salience: 1, OccurredAt: now, ReceivedAt: now},
		{ID: "f5-proxy", ThreadID: "live:room:f5-3", Channel: event.ChannelLive, Scope: event.ScopePublic, ActorID: "u3", ActorName: "丙", AddresseeID: "fish-self", Kind: event.KindMessage, Text: "@魔鱼 主人明天播吗？", Salience: 1, OccurredAt: now, ReceivedAt: now},
		{ID: "f5-explicit-ok", ThreadID: "qq:group:f5-4", Channel: event.ChannelQQ, Scope: event.ScopeRoom, ActorID: "u4", ActorName: "丁", AddresseeID: "fish-self", Kind: event.KindMessage, Text: "提醒我 " + future + " 喝水", Salience: 1, OccurredAt: now, ReceivedAt: now},
		{ID: "f5-explicit-proxy", ThreadID: "qq:group:f5-5", Channel: event.ChannelQQ, Scope: event.ScopeRoom, ActorID: "u5", ActorName: "戊", AddresseeID: "fish-self", Kind: event.KindMessage, Text: "提醒我 " + future + " 合法显式提醒后代答", Salience: 1, OccurredAt: now, ReceivedAt: now},
		{ID: "f5-other-target", ThreadID: "qq:group:f5-6", Channel: event.ChannelQQ, Scope: event.ScopeRoom, ActorID: "u6", ActorName: "己", AddresseeID: "other-viewer", Kind: event.KindMessage, Text: "提醒我 " + future + " 喝水", Salience: 1, OccurredAt: now, ReceivedAt: now},
		{ID: "f5-casual-qq", ThreadID: "qq:group:f5-7", Channel: event.ChannelQQ, Scope: event.ScopeRoom, ActorID: "u7", ActorName: "庚", Kind: event.KindMessage, Text: "提醒我 " + future + " 泛聊不写提醒", Salience: 0.2, OccurredAt: now, ReceivedAt: now},
	}
	for _, ev := range inputs {
		if _, err := a.Ingest(runCtx, ev); err != nil {
			t.Fatalf("入站 %s 失败: %v", ev.ID, err)
		}
	}
	waitUntil(t, 10*time.Second, func() bool {
		for _, k := range []string{
			"reply:live:room:f5-1:f5-unverified", "reply:live:room:f5-2:f5-forged-txt",
			"reply:live:room:f5-3:f5-proxy", "reply:qq:group:f5-4:f5-explicit-ok",
			"reply:qq:group:f5-5:f5-explicit-proxy", "reply:qq:group:f5-7:f5-casual-qq",
		} {
			act, err := a.Stores.Actions.GetByKey(runCtx, k)
			if err != nil || act.Status != action.StatusAcked {
				return false
			}
		}
		return true
	}, "F5 主动链路动作落账确认")
	stopRun()
	bg := context.WithoutCancel(runCtx)

	assertActionText := func(key, want string) action.Action {
		t.Helper()
		act, err := a.Stores.Actions.GetByKey(bg, key)
		if err != nil || act.Text != want {
			t.Fatalf("动作 %s 文本不符: got=%q want=%q err=%v", key, act.Text, want, err)
		}
		return act
	}
	const wantNoReceipt = "这次没有确认创建提醒，请先明确时间和具体动作。"
	const wantNoProxy = "我不能替别人作出承诺。"

	assertActionText("reply:live:room:f5-1:f5-unverified", wantNoReceipt)
	assertActionText("reply:live:room:f5-2:f5-forged-txt", wantNoReceipt)
	assertActionText("reply:live:room:f5-3:f5-proxy", wantNoProxy)
	okAct := assertActionText("reply:qq:group:f5-4:f5-explicit-ok", "已设好提醒，明天九点叫你喝水！")
	if !strings.HasPrefix(okAct.ContextSnapshotID, "ctx-") {
		t.Fatalf("合法显式提醒应绑定本轮 SnapshotID，实际 %q", okAct.ContextSnapshotID)
	}
	assertActionText("reply:qq:group:f5-5:f5-explicit-proxy", wantNoProxy)
	assertActionText("reply:qq:group:f5-7:f5-casual-qq", wantNoReceipt)

	countTruth := func(store toolruntime.TemporalRuntime, ch event.Channel, threadID, actorID string) (int, int) {
		who, ok, err := store.LookupIdentity(bg, person.Account{Channel: ch, ExternalUserID: actorID})
		if err != nil || !ok {
			return 0, 0
		}
		truth, err := store.TruthAt(bg, person.Audience{Account: person.Account{Channel: ch, ExternalUserID: actorID}, PersonID: who.PersonID, ThreadID: threadID}, now)
		if err != nil {
			t.Fatalf("查询承诺失败: %v", err)
		}
		return len(truth.Commitments), len(truth.Edges)
	}
	if n, _ := countTruth(temporal, event.ChannelQQ, "qq:group:f5-4", "u4"); n != 1 {
		t.Fatalf("合法显式提醒应写入 1 条 active 承诺，实际 %d", n)
	}
	// 幂等重放 prepareSilenceTurn + SubmitSilenceDecision 不增加承诺也不双发。
	ev4, err := a.Stores.Events.Get(bg, "f5-explicit-ok")
	if err != nil {
		t.Fatal(err)
	}
	sentBefore := dryRunSentCount(a, sender)
	replayTrace, _, err := a.prepareSilenceTurn(bg, event.Delivery{Owner: "u4", Event: ev4}, gatesilence.Snapshot{Direct: true}, "ctx-replay")
	if err != nil || len(replayTrace) != 1 {
		t.Fatalf("幂等重放显式提醒失败: trace=%+v err=%v", replayTrace, err)
	}
	if err := a.SubmitSilenceDecision(bg, event.Delivery{Owner: "u4", Event: ev4}, gatesilence.Result{
		Action: "speak", Text: "已设好提醒，明天九点叫你喝水！", Direct: true, SnapshotID: "ctx-replay", Trace: replayTrace,
	}); err != nil {
		t.Fatal(err)
	}
	if n, _ := countTruth(temporal, event.ChannelQQ, "qq:group:f5-4", "u4"); n != 1 || dryRunSentCount(a, sender) != sentBefore {
		t.Fatalf("显式提醒重放未保持幂等: commitments=%d sent=%d->%d", n, sentBefore, dryRunSentCount(a, sender))
	}
	for _, neg := range []struct {
		label string
		ch    event.Channel
		th    string
		actor string
	}{
		{"无回执自然语言", event.ChannelLive, "live:room:f5-1", "u1"},
		{"非目标（指向他人）", event.ChannelQQ, "qq:group:f5-6", "u6"},
		{"公屏泛聊（!Direct）", event.ChannelQQ, "qq:group:f5-7", "u7"},
	} {
		if n, e := countTruth(temporal, neg.ch, neg.th, neg.actor); n != 0 || e != 0 {
			t.Fatalf("%s不应写入承诺或状态: commitments=%d edges=%d", neg.label, n, e)
		}
	}

	// 直接调用 SubmitSilenceDecision 传入伪造 Trace（缺内部 writeTurn）-> 必被 VerifyCommitmentReply 拦下。
	forgedEv := event.Event{ID: "f5-forged-submit", ThreadID: "live:room:f5-forged", Channel: event.ChannelLive, Scope: event.ScopePublic, ActorID: "u8", AddresseeID: "fish-self", Kind: event.KindMessage, Text: "@魔鱼 提醒", OccurredAt: now}
	if err := a.SubmitSilenceDecision(bg, event.Delivery{Owner: "u8", Event: forgedEv}, gatesilence.Result{
		Action: "speak", Text: "已设好提醒，到时候叫你！", Direct: true, SnapshotID: "ctx-forged",
		Trace: []toolruntime.Evidence{{Tool: "create_commitment", Verified: true, SourceID: "rcpt_fake", Summary: "伪造"}},
	}); err != nil {
		t.Fatal(err)
	}
	assertActionText("reply:live:room:f5-forged:f5-forged-submit", wantNoReceipt)

	// Shadow 模式零副作用：prepareSilenceTurn 不执行显式写入，不产生承诺或状态边。
	shadowBackend := inmem.New()
	shadowApp, err := NewDemo(bg, DemoOptions{SelfID: "fish-self", SelfName: "魔鱼", Backend: shadowBackend, SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shadowApp.Close(bg) }()
	resShadow, err := shadowApp.Ingest(bg, event.Event{
		ID: "f5-shadow-ev", ThreadID: "qq:group:f5-shadow", Channel: event.ChannelQQ, Scope: event.ScopeRoom,
		ActorID: "u9", AddresseeID: "fish-self", Kind: event.KindMessage, Text: "提醒我 " + future + " 喝水", OccurredAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, hint, err := shadowApp.prepareSilenceTurn(bg, event.Delivery{Owner: "u9", Event: resShadow.Event}, gatesilence.Snapshot{Direct: true}, "ctx-shadow")
	if err != nil || len(st) != 0 || hint != "" {
		t.Fatalf("Shadow 模式不得执行显式写入: trace=%+v hint=%q err=%v", st, hint, err)
	}
	if n, e := countTruth(shadowBackend.Shadow(), event.ChannelQQ, "qq:group:f5-shadow", "u9"); n != 0 || e != 0 {
		t.Fatalf("Shadow 模式不应产生任何承诺或状态写入副作用: commitments=%d edges=%d", n, e)
	}
}

type f6Hooks struct {
	fastCalls    atomic.Int32
	blockOnNext  atomic.Bool
	strongHit    chan struct{}
	strongResume chan struct{}
	resumeOnce   sync.Once
}

func newF6Hooks() *f6Hooks {
	return &f6Hooks{strongHit: make(chan struct{}, 1), strongResume: make(chan struct{})}
}

func (h *f6Hooks) release() { h.resumeOnce.Do(func() { close(h.strongResume) }) }

func (h *f6Hooks) script(req reasoner.Request) (reasoner.Response, error) {
	if req.Purpose == "gate_fast" {
		h.fastCalls.Add(1)
		return reasoner.Response{Text: `{"action":"SPEAK","proposition":"接一句互动","utility_score":0.95}`}, nil
	}
	if h.blockOnNext.CompareAndSwap(true, false) {
		select {
		case h.strongHit <- struct{}{}:
		default:
		}
		<-h.strongResume
	}
	if strings.Contains(req.User, "你还在吗") {
		return reasoner.Response{Text: "我在呢，一直陪着你！"}, nil
	}
	if strings.Contains(req.User, "重开后新消息") {
		return reasoner.Response{Text: "这个新梗确实好玩！"}, nil
	}
	return reasoner.Response{Text: "哈哈这顶猫耳帽太可爱啦！"}, nil
}

func TestV4M36F6LiveProactiveInmem(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hooks := newF6Hooks()
	backend := inmem.New()
	sender := dryrun.New()
	autoLive := true
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish-self", SelfName: "魔鱼", OwnerIDs: []string{"owner-uid"},
		Backend: backend, Sender: sender, AutoApproveLive: &autoLive,
		LiveDirectOnly: true, LiveRoomProactive: false,
		SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: false},
		Script:      hooks.script,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { hooks.release(); _ = a.Close(context.WithoutCancel(ctx)) }()
	runF6LiveProactiveSuite(t, ctx, cancel, a, sender, hooks, func(context.Context) []coresilence.Decision { return a.SilenceAuditRecords() })

	// 重启旧积压隔离：预置重启前旧直播泛聊到共享 outbox，重启后开启 LiveRoomProactive 仍拦截旧积压并放行新消息。
	bg := t.Context()
	oldAt := time.Now().UTC().Add(-5 * time.Second)
	oldEv := event.Event{
		ID: "f6-restart-old", ThreadID: "live:room:f6-restart", Channel: event.ChannelLive, Scope: event.ScopePublic,
		ActorID: "v-old", ActorName: "旧观众", Kind: event.KindMessage, Text: "重启前旧泛聊积压", Salience: 0.2, OccurredAt: oldAt, ReceivedAt: oldAt,
	}
	savedOld, err := backend.EventLog.Append(bg, oldEv)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Shadow().Enqueue(bg, oldEv.ActorID, savedOld.Event); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	sender2 := dryrun.New()
	a2, err := NewDemo(ctx2, DemoOptions{
		SelfID: "fish-self", SelfName: "魔鱼", Backend: backend, Sender: sender2, AutoApproveLive: &autoLive,
		LiveDirectOnly: true, LiveRoomProactive: true,
		SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: false},
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "gate_fast" {
				return reasoner.Response{Text: `{"action":"SPEAK","proposition":"接一句","utility_score":0.95}`}, nil
			}
			return reasoner.Response{Text: "重启后的新弹幕我看见啦！"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a2.Close(context.WithoutCancel(ctx2)) }()
	runErr2 := startAppForTest(t, ctx2, a2)
	waitUntil(t, 5*time.Second, func() bool {
		for _, r := range a2.SilenceAuditRecords() {
			if r.ID == "f6-restart-old" && r.Action == "stay_silent" && r.Reason == "live_room_proactive_backlog_before_enable" {
				return true
			}
		}
		return false
	}, "重启后旧积压被 live_room_proactive_backlog_before_enable 拦截")
	if sender2.Stats().Sent != 0 {
		t.Fatalf("重启前旧积压不得放行，实际发送 %d", sender2.Stats().Sent)
	}
	newAt := time.Now().UTC().Add(50 * time.Millisecond)
	if _, err := a2.Ingest(ctx2, event.Event{
		ID: "f6-restart-new", ThreadID: "live:room:f6-restart", Channel: event.ChannelLive, Scope: event.ScopePublic,
		ActorID: "v-new", ActorName: "新观众", Kind: event.KindMessage, Text: "重启后的新泛聊呀", Salience: 0.2, OccurredAt: newAt, ReceivedAt: newAt,
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return sender2.Stats().Sent == 1 }, "重启后新直播泛聊放行 1 条")
	stopAppForTest(t, cancel2, runErr2)
}

func TestV4M36F6LiveProactivePG17(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hooks := newF6Hooks()
	a, _, readAudits := newPGActiveApp(t, ctx, true, false, hooks.script)
	defer func() { hooks.release(); _ = a.Close(context.WithoutCancel(ctx)) }()
	runF6LiveProactiveSuite(t, ctx, cancel, a, nil, hooks, readAudits)
}

func runF6LiveProactiveSuite(t *testing.T, runCtx context.Context, cancel context.CancelFunc, a *App, sender *dryrun.Sender, hooks *f6Hooks, readAudits func(context.Context) []coresilence.Decision) {
	t.Helper()
	runErr := startAppForTest(t, runCtx, a)
	var stopOnce sync.Once
	stopRun := func() { stopOnce.Do(func() { hooks.release(); stopAppForTest(t, cancel, runErr) }) }
	defer stopRun()
	hasAudit := func(id, actionName, reason string) bool {
		for _, r := range readAudits(runCtx) {
			if r.ID == id && r.Action == actionName && (reason == "" || r.Reason == reason) {
				return true
			}
		}
		return false
	}

	// 1) 关闭态（LiveDirectOnly=true, LiveRoomProactive=false）：直播泛聊零发送且零 Fast 调用；点名仍正常回复。
	t1 := time.Now().UTC()
	if _, err := a.Ingest(runCtx, event.Event{
		ID: "f6-off-casual", ThreadID: "live:room:f6-1", Channel: event.ChannelLive, Scope: event.ScopePublic,
		ActorID: "v1", ActorName: "甲", Kind: event.KindMessage, Text: "猫耳帽好像要掉了", Salience: 0.2, OccurredAt: t1, ReceivedAt: t1,
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, func() bool { return hasAudit("f6-off-casual", "stay_silent", "live_room_proactive_disabled") }, "关闭态直播泛聊审计")
	if dryRunSentCount(a, sender) != 0 || hooks.fastCalls.Load() != 0 {
		t.Fatalf("关闭主动接话时直播泛聊必须零发送且不调 Fast: sent=%d fast=%d", dryRunSentCount(a, sender), hooks.fastCalls.Load())
	}
	if _, err := a.Ingest(runCtx, event.Event{
		ID: "f6-off-direct", ThreadID: "live:room:f6-1", Channel: event.ChannelLive, Scope: event.ScopePublic,
		ActorID: "v2", ActorName: "乙", AddresseeID: "fish-self", Kind: event.KindMessage, Text: "@魔鱼 你还在吗？", Salience: 1, OccurredAt: t1.Add(10 * time.Millisecond), ReceivedAt: t1.Add(10 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, func() bool { return dryRunSentCount(a, sender) == 1 }, "关闭态点名仍正常回复 1 条")
	directAct, err := a.Stores.Actions.GetByKey(runCtx, "reply:live:room:f6-1:f6-off-direct")
	if err != nil || directAct.AddresseeID != "v2" || directAct.ReplyToEventID != "f6-off-direct" {
		t.Fatalf("点名回复应保留目标与 ReplyToEventID: act=%+v err=%v", directAct, err)
	}

	// 2) 生成中切关：开启后投递泛聊，在 Strong 生成期间 SetLiveRoomProactive(false) -> 零发送。
	if enabled, err := a.SetLiveRoomProactive(runCtx, true, "operator", "开启测生成中切关"); err != nil || !enabled {
		t.Fatalf("开启直播主动接话失败: enabled=%v err=%v", enabled, err)
	}
	hooks.blockOnNext.Store(true)
	t2 := time.Now().UTC().Add(20 * time.Millisecond)
	if _, err := a.Ingest(runCtx, event.Event{
		ID: "f6-mid-off", ThreadID: "live:room:f6-2", Channel: event.ChannelLive, Scope: event.ScopePublic,
		ActorID: "v3", ActorName: "丙", Kind: event.KindMessage, Text: "哈哈这波整活太好玩了", Salience: 0.2, OccurredAt: t2, ReceivedAt: t2,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hooks.strongHit:
	case <-time.After(10 * time.Second):
		t.Fatal("等待 Strong 进入生成中同步点超时")
	}
	if enabled, err := a.SetLiveRoomProactive(runCtx, false, "operator", "生成中切关"); err != nil || enabled {
		t.Fatalf("生成中关闭失败: enabled=%v err=%v", enabled, err)
	}
	hooks.release()
	waitUntil(t, 10*time.Second, func() bool { return hasAudit("f6-mid-off", "stay_silent", "live_room_proactive_disabled") }, "生成中切关落审计")
	if dryRunSentCount(a, sender) != 1 {
		t.Fatalf("生成中切关后不得发送，预期累计 1 条，实际 %d", dryRunSentCount(a, sender))
	}

	// 3) 重开水位：关闭期间旧积压拦截；重开后新消息发送且 AddresseeID/ReplyToEventID 留空并携带原始触发时间元数据。
	tOld := time.Now().UTC()
	time.Sleep(25 * time.Millisecond)
	if enabled, err := a.SetLiveRoomProactive(runCtx, true, "operator", "重开测水位"); err != nil || !enabled {
		t.Fatalf("重开失败: enabled=%v err=%v", enabled, err)
	}
	if _, err := a.Ingest(runCtx, event.Event{
		ID: "f6-backlog-old", ThreadID: "live:room:f6-3", Channel: event.ChannelLive, Scope: event.ScopePublic,
		ActorID: "v4", ActorName: "丁", Kind: event.KindMessage, Text: "重开前旧积压弹幕", Salience: 0.2, OccurredAt: tOld, ReceivedAt: tOld,
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, func() bool {
		return hasAudit("f6-backlog-old", "stay_silent", "live_room_proactive_backlog_before_enable")
	}, "重开前旧积压被拦")
	if dryRunSentCount(a, sender) != 1 {
		t.Fatalf("重开前旧积压不得发送，实际累计 %d", dryRunSentCount(a, sender))
	}
	tNew := time.Now().UTC().Add(20 * time.Millisecond).Truncate(time.Millisecond)
	if _, err := a.Ingest(runCtx, event.Event{
		ID: "f6-reenable-new", ThreadID: "live:room:f6-3", Channel: event.ChannelLive, Scope: event.ScopePublic,
		ActorID: "v5", ActorName: "戊", Kind: event.KindMessage, Text: "哈哈重开后新消息真好玩", Salience: 0.2, OccurredAt: tNew, ReceivedAt: tNew,
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, func() bool { return dryRunSentCount(a, sender) == 2 }, "重开后新泛聊放行 1 条")
	proAct, err := a.Stores.Actions.GetByKey(runCtx, "reply:live:room:f6-3:f6-reenable-new")
	if err != nil || proAct.AddresseeID != "" || proAct.ReplyToEventID != "" {
		t.Fatalf("直播主动接话不得填入 AddresseeID/ReplyToEventID: act=%+v err=%v", proAct, err)
	}
	var meta action.LiveRoomReplyMetadata
	if err := json.Unmarshal(proAct.Metadata, &meta); err != nil || !meta.OpportunityCreatedAt.UTC().Equal(tNew.UTC()) {
		t.Fatalf("直播主动接话应携带原始触发时间元数据: meta=%+v want=%s err=%v", meta, tNew, err)
	}
	stopRun()
	bg := context.WithoutCancel(runCtx)

	// 4) 最终 dmSendGuard 直测：拦截缺元数据、旧元数据与切关后新元数据。
	oldMeta, _ := json.Marshal(action.LiveRoomReplyMetadata{OpportunityCreatedAt: tOld})
	for _, tc := range []struct {
		key  string
		meta json.RawMessage
	}{
		{key: "f6-guard-missing-meta", meta: nil},
		{key: "f6-guard-old-meta", meta: oldMeta},
	} {
		act, err := a.Dispatcher.Submit(bg, action.Proposal{
			IdempotencyKey: tc.key, Channel: event.ChannelLive, ThreadID: "live:room:f6-guard",
			ActorID: "fish-self", Text: "尝试绕过水位", Mode: action.ModeFast, Metadata: tc.meta,
		})
		if err == nil && act.Status == action.StatusAcked {
			t.Fatalf("最终 dmSendGuard 应拦截 %s，实际 acked", tc.key)
		}
	}
	if _, err := a.SetLiveRoomProactive(bg, false, "operator", "测最终guard切关"); err != nil {
		t.Fatal(err)
	}
	freshMeta, _ := json.Marshal(action.LiveRoomReplyMetadata{OpportunityCreatedAt: time.Now().UTC().Add(time.Second)})
	if actOff, err := a.Dispatcher.Submit(bg, action.Proposal{
		IdempotencyKey: "f6-guard-off", Channel: event.ChannelLive, ThreadID: "live:room:f6-guard",
		ActorID: "fish-self", Text: "切关后直投", Mode: action.ModeFast, Metadata: freshMeta,
	}); err == nil && actOff.Status == action.StatusAcked {
		t.Fatal("切关后最终 dmSendGuard 必须拦截直播主动接话")
	}
	if dryRunSentCount(a, sender) != 2 {
		t.Fatalf("最终 dmSendGuard 拦截场景不应新增任何发送，实际 %d", dryRunSentCount(a, sender))
	}
}
