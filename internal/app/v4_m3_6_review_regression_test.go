package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	coresilence "RaiseMyFish/internal/core/silence"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

// TestV4M36ReviewFindingsInmem 在内存后端上完整回归审查项 F1、F2、F3：
//   - F1：真实 App.Run -> Ingest -> Outbox -> Gate.Run -> Dispatcher -> dmSendGuard -> dryrun，
//     验证正常启动自动装配、唯一归属不双发（至多一次且有一次成功）、暂停阻断、DM 不被吞、Shadow 保留 V2；
//   - F2：Identity.SelfID 与 QQ/Live/Comment SelfID 各不相同，含显式他人否决、昵称碰撞与冷却期校验；
//   - F3：同房真实水位/计数覆盖入队排队超限、跨房大量插入不误杀、同房轻微/严重滚动与倒退保护。
func TestV4M36ReviewFindingsInmem(t *testing.T) {
	t.Run("F1_ActiveNormalRunSingleSendPauseAndDMPreserved", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		sender := dryrun.New()
		a, err := NewDemo(ctx, DemoOptions{
			SelfID:        "fish-self",
			SelfName:      "魔鱼",
			OwnerIDs:      []string{"owner-uid"},
			AutoApproveDM: true,
			Sender:        sender,
			SilenceGate: &configv2.SilenceGate{
				Enabled:    true,
				ShadowMode: false,
			},
			Script: func(req reasoner.Request) (reasoner.Response, error) {
				if req.Purpose == "gate_fast" {
					return reasoner.Response{Text: `{"action":"SILENT","proposition":"","silence_reason":"casual_chat","utility_score":0.1}`}, nil
				}
				if req.Purpose == "tool_react" {
					return reasoner.Response{Text: `{"action":"final","final":"私信收到啦，我在听呢！"}`}, nil
				}
				return reasoner.Response{Text: "今晚十一点视野最好，一起看流星！"}, nil
			},
		})
		if err != nil {
			t.Fatalf("构造主动模式 Demo 失败: %v", err)
		}
		defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()
		if a.SilenceSubmit == nil {
			t.Fatal("主动模式正规构造应自动装配 SilenceSubmit")
		}

		runF1RealAppRunSuite(t, ctx, cancel, a, func() int { return sender.Stats().Sent }, func() int {
			recs := a.SilenceAuditRecords()
			n := 0
			for _, r := range recs {
				if r.Action == "speak" && r.Stage == "strong_review" && !r.Shadow {
					n++
				}
			}
			return n
		})
	})

	t.Run("F1_ShadowAndDisabledKeepDefaultOwnership", func(t *testing.T) {
		ctx := t.Context()
		disabledApp, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼",
			SilenceGate: &configv2.SilenceGate{Enabled: false, ShadowMode: false},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = disabledApp.Close(ctx) }()
		if disabledApp.SilenceSubmit != nil {
			t.Fatal("禁用态不应自动装配 SilenceSubmit")
		}

		shadowApp, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼",
			SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = shadowApp.Close(ctx) }()
		if shadowApp.SilenceSubmit != nil {
			t.Fatal("默认 Shadow 模式不应自动装配 SilenceSubmit")
		}
	})

	t.Run("F2_F3_PerChannelSelfIDAndRoomWatermarkInmem", func(t *testing.T) {
		ctx := t.Context()
		a, err := NewDemo(ctx, DemoOptions{SelfID: "canon-fish", SelfName: "魔鱼"})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = a.Close(ctx) }()
		runF2PerChannelSelfIDSuite(t, ctx, a, inmem.NewCooldowns(), newInmemSilenceAudit())
		runF3RoomWatermarkSuite(t, ctx, a, inmem.NewCooldowns(), newInmemSilenceAudit())
	})
}

// TestV4M36ReviewFindingsPG17 在原生 PG17 上完整回归 F1（正规 newWithStores -> App.Run -> Outbox -> Gate.Run -> Dispatcher -> dmSendGuard -> dryrun）、F2 与 F3。
func TestV4M36ReviewFindingsPG17(t *testing.T) {
	t.Run("F1_ActiveNormalRunPG17", func(t *testing.T) {
		ctx, pgStore, shadow := shadowDB(t)
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		cfg := configv2.Default()
		cfg.Persona.Dir = writeM3TestPersonaDir(t)
		cfg.Identity = configv2.Identity{SelfID: "fish-self", SelfName: "魔鱼", OwnerIDs: []string{"owner-uid"}}
		cfg.Web.Enabled = false
		cfg.Watch.Enabled = false
		cfg.LLM.Enabled = false
		cfg.Action.DryRun = true
		cfg.Action.AutoApproveLive = true
		cfg.Action.AutoApproveDM = true
		cfg.SilenceGate = configv2.SilenceGate{Enabled: true, ShadowMode: false}

		a, err := newWithStores(runCtx, cfg, Stores{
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
		defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()
		if a.SilenceSubmit == nil {
			t.Fatal("PG17 主动模式正规构造应自动装配 SilenceSubmit")
		}

		runF1RealAppRunSuite(t, runCtx, cancel, a, func() int {
			if stats, ok := a.DryRunStats(); ok {
				return stats.Sent
			}
			return 0
		}, func() int {
			var n int
			_ = pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM gate_decision_log WHERE shadow_mode = false AND decision = 'speak' AND gate_stage = 'strong_review'").Row().Scan(&n)
			return n
		})
	})

	t.Run("F2_F3_PerChannelSelfIDAndRoomWatermarkPG17", func(t *testing.T) {
		ctx, pgStore, shadow := shadowDB(t)
		cfg := configv2.Default()
		cfg.Persona.Dir = writeM3TestPersonaDir(t)
		cfg.Identity = configv2.Identity{SelfID: "canon-fish", SelfName: "魔鱼", OwnerIDs: []string{"owner-uid"}}
		cfg.Web.Enabled = false
		cfg.Watch.Enabled = false
		cfg.LLM.Enabled = false
		cfg.Action.DryRun = true
		cfg.Action.AutoApproveLive = true

		a, err := newWithStores(ctx, cfg, Stores{
			Events: pgStore.Events, Scenes: pgStore.Scenes, Self: pgStore.Self, Memory: pgStore.Memory,
			Actions: pgStore.Actions, Attention: pgStore.Attention, Contexts: pgStore.Contexts,
			Injections: pgStore.Injections, Operator: pgStore.Operator, Audit: pgStore.Audit,
			Usage: pgStore.Usage, Social: pgStore.Social, Jobs: pgStore.Jobs, Viewer: pgStore.Viewer,
			Perception: pgStore.Perception, ChannelModes: pgStore.ChannelModes, Continuity: pgStore.Continuity,
			Experiences: shadow,
		}, nil, pgStore.Ping)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()
		pgAudit := shadow.NewGateAudit()
		t.Cleanup(func() { _ = pgAudit.Close() })

		runF2PerChannelSelfIDSuite(t, ctx, a, shadow, pgAudit)
		runF3RoomWatermarkSuite(t, ctx, a, shadow, pgAudit)
	})
}

func runF1RealAppRunSuite(
	t *testing.T,
	runCtx context.Context,
	cancel context.CancelFunc,
	a *App,
	sentCount func() int,
	strongSpeakAudits func() int,
) {
	t.Helper()
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(runCtx, 25*time.Millisecond) }()
	select {
	case <-a.Started():
	case err := <-runErr:
		t.Fatalf("App.Run 提前退出: %v", err)
	case <-time.After(8 * time.Second):
		t.Fatal("等待 App.Started 超时")
	}

	now := time.Now().UTC()
	// 1. 投递直播显式 @她：经真实 Outbox -> Gate.Run -> SubmitSilenceDecision -> Dispatcher -> dmSendGuard -> dryrun
	//    且在多轮 V2 注意力 tick 后仍保持严格至多一次且恰好一次成功（无 V2 reply: + silence: 双发）。
	if _, err := a.Ingest(runCtx, event.Event{
		ID: "f1-live-direct-1", ThreadID: "live:room:f1-e2e", Channel: event.ChannelLive,
		Scope: event.ScopePublic, ActorID: "viewer-f1-a", ActorName: "海盐泡芙",
		AddresseeID: "fish-self", Kind: event.KindMessage, Text: "@魔鱼 今晚有流星吗？",
		Salience: 1, OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, func() bool { return sentCount() >= 1 })
	// 等待多个注意力周期（>=8 轮 25ms tick）确认 V2 未对同一事件再次外发
	time.Sleep(220 * time.Millisecond)
	if got := sentCount(); got != 1 {
		t.Fatalf("F1 违约：同一入站直播点名必须恰好成功发送 1 次（防 V2 与沉默门控双发），实际 sent=%d", got)
	}

	// 2. 全局暂停后，在另一房间投递显式 @她（避免离线假模型固定回执触发同房 10m 复读拦截）：
	//    Gate 判 speak 并进入 SubmitSilenceDecision，但最终 dmSendGuard 必须阻断实际外发
	if err := a.Operator.Pause(runCtx, "owner", "f1_pause_guard"); err != nil {
		t.Fatal(err)
	}
	auditsBeforePause := strongSpeakAudits()
	if _, err := a.Ingest(runCtx, event.Event{
		ID: "f1-live-direct-paused", ThreadID: "live:room:f1-e2e-paused", Channel: event.ChannelLive,
		Scope: event.ScopePublic, ActorID: "viewer-f1-b", ActorName: "晚风南岸",
		AddresseeID: "fish-self", Kind: event.KindMessage, Text: "@魔鱼 暂停时不要发消息哦？",
		Salience: 1, OccurredAt: time.Now().UTC(), ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, func() bool { return strongSpeakAudits() > auditsBeforePause })
	time.Sleep(120 * time.Millisecond)
	if got := sentCount(); got != 1 {
		t.Fatalf("F1 违约：全局暂停期间最终发送门控必须阻断外发，预期 1，实际 %d", got)
	}
	if err := a.Operator.Resume(runCtx, "owner", "f1_resume"); err != nil {
		t.Fatal(err)
	}

	// 3. 私聊不被主动沉默门控吞掉也不双发：投递合规 DM，V2 照常回复一次
	dmNow := time.Now().UTC()
	dmEv := event.MarkDMInboundEligible(event.Event{
		ID: "dm:fish-self:viewer-dm-1:mk-f1-1", ThreadID: "dm:fish-self:viewer-dm-1", Channel: event.ChannelDM,
		Scope: event.ScopeUserPrivate, ActorID: "viewer-dm-1", ActorName: "私聊老友",
		AddresseeID: "fish-self", Kind: event.KindMessage, Text: "今天有点累想聊聊",
		Salience: 1, OccurredAt: dmNow, ReceivedAt: dmNow,
	}, "fish-self", "viewer-dm-1", "mk-f1-1")
	if _, err := a.Ingest(runCtx, dmEv); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, func() bool { return sentCount() >= 2 })
	time.Sleep(180 * time.Millisecond)
	if got := sentCount(); got != 2 {
		t.Fatalf("F1 违约：主动沉默门控不得吞掉私聊也不得与 V2 双发，预期 sent=2，实际 %d", got)
	}

	cancel()
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("App.Run 退出报错: %v", err)
	}
}

func runF2PerChannelSelfIDSuite(t *testing.T, ctx context.Context, a *App, store coresilence.Store, audit coresilence.Audit) {
	t.Helper()
	a.Config.Identity.SelfID = "canon-fish"
	a.Config.Identity.SelfName = "魔鱼"
	a.Config.Channels.QQ.SelfID = "qq-22001"
	a.Config.Channels.Live.SelfID = "live-11001"
	a.Config.Channels.Comment.SelfID = "cmt-11002"
	now := time.Now().UTC()

	fast := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{Text: `{"action":"SILENT","proposition":"","silence_reason":"casual_chat","utility_score":0.1}`}, nil
	}}
	strongReplies := []string{
		"QQ群里喊我啦，今晚有空一起聊！",
		"直播间弹幕点名收到，流星马上来！",
		"评论区楼层回复看到啦，谢谢提醒！",
		"欢迎来看新视频，喜欢的话常来玩！",
	}
	strongSeq := 0
	strong := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		reply := strongReplies[strongSeq%len(strongReplies)]
		strongSeq++
		return reasoner.Response{Text: reply}, nil
	}}
	gate, err := gatesilence.New(gatesilence.Options{
		Fast: fast, Strong: strong, Store: store, Audit: audit,
		Read: a.readSilenceSnapshot, Active: false,
	})
	shadowCheck(t, err)

	// 先将 QQ 群、直播间、评论区全部置入普通冷却退避：只有真正 Direct=true 才能突破普通冷却发声。
	for _, rm := range []coresilence.Room{
		{Channel: event.ChannelQQ, Thread: "qq:group:f2-room"},
		{Channel: event.ChannelLive, Thread: "live:room:f2-room"},
		{Channel: event.ChannelComment, Thread: "comment:99001"},
	} {
		shadowCheck(t, gate.Feedback(ctx, rm, true))
	}

	// 正例：各通道真实适配出的专属 SelfID 均正确识别 Direct=true 并在冷却期通过
	posCases := []struct {
		name string
		ev   event.Event
	}{
		{
			name: "qq_channel_self_id",
			ev: event.Event{
				ID: "f2-pos-qq", Channel: event.ChannelQQ, ThreadID: "qq:group:f2-room", Scope: event.ScopeRoom,
				ActorID: "u-qq-1", AddresseeID: "qq-22001", Text: "[CQ:at,qq=qq-22001] 晚上好",
				OccurredAt: now, ReceivedAt: now,
			},
		},
		{
			name: "live_channel_self_id_via_reply_to_id",
			ev: event.Event{
				ID: "f2-pos-live", Channel: event.ChannelLive, ThreadID: "live:room:f2-room", Scope: event.ScopePublic,
				ActorID: "u-live-1", Text: "好耶",
				Payload:    json.RawMessage(`{"reply_to_id":"live-11001","reply_to_name":"旧昵称"}`),
				OccurredAt: now, ReceivedAt: now,
			},
		},
		{
			name: "comment_channel_self_id_via_provenance",
			ev: event.Event{
				ID: "f2-pos-comment", Channel: event.ChannelComment, ThreadID: "comment:99001", Scope: event.ScopePublic,
				ActorID: "u-cmt-1", Text: "谢谢",
				Payload:    json.RawMessage(`{"feed":"reply","recv_actor":"cmt-11002","comment_type":1,"oid":"99001","root":"10","parent":"10"}`),
				OccurredAt: now, ReceivedAt: now,
			},
		},
		{
			name: "owned_asset_comment_via_identity_id",
			ev: event.Event{
				ID: "f2-pos-owned-comment", Channel: event.ChannelComment, ThreadID: "comment:99001", Scope: event.ScopePublic,
				ActorID: "u-cmt-2", AddresseeID: "canon-fish", Text: "来看视频啦",
				Payload:    json.RawMessage(`{"source":"bili-owned-assets","oid":"99001","root":"11","parent":"11"}`),
				OccurredAt: now, ReceivedAt: now,
			},
		},
	}
	for _, tc := range posCases {
		snap, err := a.readSilenceSnapshot(ctx, event.Delivery{Owner: tc.ev.ActorID, Event: tc.ev})
		shadowCheck(t, err)
		if !snap.Direct {
			t.Fatalf("F2 正例[%s] Direct 应为 true", tc.name)
		}
		out, err := gate.Evaluate(ctx, event.Delivery{Owner: tc.ev.ActorID, Event: tc.ev})
		shadowCheck(t, err)
		if out.Action != "speak" {
			t.Fatalf("F2 正例[%s] 在普通冷却期内应通过优先通道发声，实际: %+v", tc.name, out)
		}
	}

	// 反例：显式他人优先否决、昵称碰撞、跨通道 SelfID 碰撞 -> Direct=false 且冷却期必被拦截 cooldown
	negCases := []struct {
		name string
		ev   event.Event
	}{
		{
			name: "live_explicit_other_with_nickname_collision",
			ev: event.Event{
				ID: "f2-neg-live-other", Channel: event.ChannelLive, ThreadID: "live:room:f2-room", Scope: event.ScopePublic,
				ActorID: "u-live-2", Text: "魔鱼在吗",
				Payload:    json.RawMessage(`{"reply_to_id":"other-999","reply_to_name":"魔鱼"}`),
				OccurredAt: now, ReceivedAt: now,
			},
		},
		{
			name: "qq_at_other_channel_self_id",
			ev: event.Event{
				ID: "f2-neg-qq-cross-ch-id", Channel: event.ChannelQQ, ThreadID: "qq:group:f2-room", Scope: event.ScopeRoom,
				ActorID: "u-qq-2", Text: "[CQ:at,qq=live-11001] 魔鱼在吗",
				OccurredAt: now, ReceivedAt: now,
			},
		},
		{
			name: "qq_at_prefix_collision",
			ev: event.Event{
				ID: "f2-neg-qq-prefix", Channel: event.ChannelQQ, ThreadID: "qq:group:f2-room", Scope: event.ScopeRoom,
				ActorID: "u-qq-3", Text: "[CQ:at,qq=qq-220010] 你好",
				OccurredAt: now, ReceivedAt: now,
			},
		},
		{
			name: "comment_explicit_other_addressee",
			ev: event.Event{
				ID: "f2-neg-cmt-other", Channel: event.ChannelComment, ThreadID: "comment:99001", Scope: event.ScopePublic,
				ActorID: "u-cmt-3", AddresseeID: "other-888", Text: "魔鱼今晚播吗",
				OccurredAt: now, ReceivedAt: now,
			},
		},
	}
	for _, tc := range negCases {
		snap, err := a.readSilenceSnapshot(ctx, event.Delivery{Owner: tc.ev.ActorID, Event: tc.ev})
		shadowCheck(t, err)
		if snap.Direct {
			t.Fatalf("F2 反例[%s] Direct 必须为 false", tc.name)
		}
		out, err := gate.Evaluate(ctx, event.Delivery{Owner: tc.ev.ActorID, Event: tc.ev})
		shadowCheck(t, err)
		if out.Action != "stay_silent" || out.Reason != "cooldown" {
			t.Fatalf("F2 反例[%s] 冷却期内必须拦截 cooldown，实际: %+v", tc.name, out)
		}
	}
}

func runF3RoomWatermarkSuite(t *testing.T, ctx context.Context, a *App, store coresilence.Store, audit coresilence.Audit) {
	t.Helper()
	a.Config.Identity.SelfID = "fish-self"
	a.Config.Identity.SelfName = "魔鱼"
	a.Config.Channels.Live.SelfID = ""
	now := time.Now().UTC()

	fast := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{Text: `{"action":"SPEAK","proposition":"ok","utility_score":0.9}`}, nil
	}}

	// 1. 排队超限：同房排队期间涌入 6 条消息（> DirectMaxSeqDrift=5），首次评估即拦截且不唤醒 Strong
	roomQueue := "live:room:f3-queue-over"
	rTrig, err := a.Ingest(ctx, event.Event{
		ID: "f3-queue-trig", Channel: event.ChannelLive, ThreadID: roomQueue, Scope: event.ScopePublic,
		ActorID: "u-f3-q", AddresseeID: "fish-self", Text: "@魔鱼 今晚播吗", OccurredAt: now, ReceivedAt: now,
	})
	shadowCheck(t, err)
	for i := range 6 {
		_, err := a.Ingest(ctx, event.Event{
			ID: fmt.Sprintf("f3-queue-peer-%d", i), Channel: event.ChannelLive, ThreadID: roomQueue, Scope: event.ScopePublic,
			ActorID: "u-peer", Text: "同房排队插话", OccurredAt: now.Add(time.Duration(i+1) * time.Millisecond), ReceivedAt: now.Add(time.Duration(i+1) * time.Millisecond),
		})
		shadowCheck(t, err)
	}
	shadowCheck(t, a.Room.Wait(ctx, roomQueue))
	strongQueue := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{Text: "不应在排队超限时生成"}, nil
	}}
	gateQueue, err := gatesilence.New(gatesilence.Options{
		Fast: fast, Strong: strongQueue, Store: store, Audit: audit, Read: a.readSilenceSnapshot, Active: false,
	})
	shadowCheck(t, err)
	outQueue, err := gateQueue.Evaluate(ctx, event.Delivery{Owner: rTrig.Event.ActorID, Event: rTrig.Event})
	shadowCheck(t, err)
	if outQueue.Action != "stay_silent" || outQueue.Reason != "stale_context" || len(strongQueue.calls) != 0 {
		t.Fatalf("F3 排队超限应在首次评估即拦截 stale_context 且 0 Strong 调用，实际: out=%+v strong=%d", outQueue, len(strongQueue.calls))
	}

	// 2. 跨房大量插入（25 条）而本房仅 1 条：本房不得因全局 seq 跳变被误杀
	roomA := "live:room:f3-cross-a"
	roomB := "live:room:f3-cross-b"
	rA, err := a.Ingest(ctx, event.Event{
		ID: "f3-cross-trig", Channel: event.ChannelLive, ThreadID: roomA, Scope: event.ScopePublic,
		ActorID: "u-f3-a", AddresseeID: "fish-self", Text: "@魔鱼 看看这题", OccurredAt: now, ReceivedAt: now,
	})
	shadowCheck(t, err)
	shadowCheck(t, a.Room.Wait(ctx, roomA))
	injectedCross := false
	gateCross, err := gatesilence.New(gatesilence.Options{
		Fast: fast,
		Strong: &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			if !injectedCross {
				injectedCross = true
				for i := range 25 {
					_, _ = a.Ingest(ctx, event.Event{
						ID: fmt.Sprintf("f3-cross-b-%d", i), Channel: event.ChannelLive, ThreadID: roomB, Scope: event.ScopePublic,
						ActorID: "u-b", Text: "隔壁房间热闹聊天", OccurredAt: now.Add(time.Millisecond), ReceivedAt: now.Add(time.Millisecond),
					})
				}
				_, _ = a.Ingest(ctx, event.Event{
					ID: "f3-cross-a-one", Channel: event.ChannelLive, ThreadID: roomA, Scope: event.ScopePublic,
					ActorID: "u-a2", Text: "本房只有这一条新消息", OccurredAt: now.Add(2 * time.Millisecond), ReceivedAt: now.Add(2 * time.Millisecond),
				})
				_ = a.Room.Wait(ctx, roomA)
			}
			return reasoner.Response{Text: "跨房热闹不影响本房回你！"}, nil
		}},
		Store: store, Audit: audit, Read: a.readSilenceSnapshot, Active: false,
	})
	shadowCheck(t, err)
	outCross, err := gateCross.Evaluate(ctx, event.Delivery{Owner: rA.Event.ActorID, Event: rA.Event})
	shadowCheck(t, err)
	if outCross.Action != "speak" {
		t.Fatalf("F3 跨房插入 25 条且本房仅 1 条不得误杀，实际: %+v", outCross)
	}

	// 3. 同房轻微累计滚动（入队后 2 条 + 生成期间 2 条 = 4 <= 5）放行
	roomMild := "live:room:f3-same-mild"
	rMild, err := a.Ingest(ctx, event.Event{
		ID: "f3-mild-trig", Channel: event.ChannelLive, ThreadID: roomMild, Scope: event.ScopePublic,
		ActorID: "u-f3-mild", AddresseeID: "fish-self", Text: "@魔鱼 在干嘛呀", OccurredAt: now, ReceivedAt: now,
	})
	shadowCheck(t, err)
	for i := range 2 {
		_, err := a.Ingest(ctx, event.Event{
			ID: fmt.Sprintf("f3-mild-q-%d", i), Channel: event.ChannelLive, ThreadID: roomMild, Scope: event.ScopePublic,
			ActorID: "u-peer", Text: "入队轻滚动", OccurredAt: now.Add(time.Duration(i+1) * time.Millisecond), ReceivedAt: now.Add(time.Duration(i+1) * time.Millisecond),
		})
		shadowCheck(t, err)
	}
	shadowCheck(t, a.Room.Wait(ctx, roomMild))
	injectedMild := false
	gateMild, err := gatesilence.New(gatesilence.Options{
		Fast: fast,
		Strong: &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			if !injectedMild {
				injectedMild = true
				for i := range 2 {
					_, _ = a.Ingest(ctx, event.Event{
						ID: fmt.Sprintf("f3-mild-g-%d", i), Channel: event.ChannelLive, ThreadID: roomMild, Scope: event.ScopePublic,
						ActorID: "u-peer", Text: "生成期轻滚动", OccurredAt: now.Add(time.Duration(i+5) * time.Millisecond), ReceivedAt: now.Add(time.Duration(i+5) * time.Millisecond),
					})
				}
				_ = a.Room.Wait(ctx, roomMild)
			}
			return reasoner.Response{Text: "轻微滚动照常回复你！"}, nil
		}},
		Store: store, Audit: audit, Read: a.readSilenceSnapshot, Active: false,
	})
	shadowCheck(t, err)
	outMild, err := gateMild.Evaluate(ctx, event.Delivery{Owner: rMild.Event.ActorID, Event: rMild.Event})
	shadowCheck(t, err)
	if outMild.Action != "speak" {
		t.Fatalf("F3 同房累计 4 条轻微滚动应放行，实际: %+v", outMild)
	}

	// 4. 同房累计严重滚动（入队后 2 条 + 生成期间 4 条 = 6 > 5）拦截 stale_context
	roomSevere := "live:room:f3-same-severe"
	rSevere, err := a.Ingest(ctx, event.Event{
		ID: "f3-sev-trig", Channel: event.ChannelLive, ThreadID: roomSevere, Scope: event.ScopePublic,
		ActorID: "u-f3-sev", AddresseeID: "fish-self", Text: "@魔鱼 刚才那首歌", OccurredAt: now, ReceivedAt: now,
	})
	shadowCheck(t, err)
	for i := range 2 {
		_, err := a.Ingest(ctx, event.Event{
			ID: fmt.Sprintf("f3-sev-q-%d", i), Channel: event.ChannelLive, ThreadID: roomSevere, Scope: event.ScopePublic,
			ActorID: "u-peer", Text: "入队滚动", OccurredAt: now.Add(time.Duration(i+1) * time.Millisecond), ReceivedAt: now.Add(time.Duration(i+1) * time.Millisecond),
		})
		shadowCheck(t, err)
	}
	shadowCheck(t, a.Room.Wait(ctx, roomSevere))
	injectedSevere := false
	gateSevere, err := gatesilence.New(gatesilence.Options{
		Fast: fast,
		Strong: &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			if !injectedSevere {
				injectedSevere = true
				for i := range 4 {
					_, _ = a.Ingest(ctx, event.Event{
						ID: fmt.Sprintf("f3-sev-g-%d", i), Channel: event.ChannelLive, ThreadID: roomSevere, Scope: event.ScopePublic,
						ActorID: "u-peer", Text: "生成期严重滚动", OccurredAt: now.Add(time.Duration(i+5) * time.Millisecond), ReceivedAt: now.Add(time.Duration(i+5) * time.Millisecond),
					})
				}
				_ = a.Room.Wait(ctx, roomSevere)
			}
			return reasoner.Response{Text: "应被严重滚动拦截"}, nil
		}},
		Store: store, Audit: audit, Read: a.readSilenceSnapshot, Active: false,
	})
	shadowCheck(t, err)
	outSevere, err := gateSevere.Evaluate(ctx, event.Delivery{Owner: rSevere.Event.ActorID, Event: rSevere.Event})
	shadowCheck(t, err)
	if outSevere.Action != "stay_silent" || outSevere.Reason != "stale_context" {
		t.Fatalf("F3 同房累计 6 条严重滚动应拦截 stale_context，实际: %+v", outSevere)
	}
}
