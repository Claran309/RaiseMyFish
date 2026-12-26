package app

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	coresilence "RaiseMyFish/internal/core/silence"
	"RaiseMyFish/internal/runtime/contextproviders"
	gatesilence "RaiseMyFish/internal/runtime/silence"
	"RaiseMyFish/internal/runtime/toolruntime"
)

func TestV4M36CalibrationInmem(t *testing.T) {
	ctx := t.Context()
	backend := inmem.New()
	shadow := backend.Shadow()
	sender := dryrun.New()
	demo, err := NewDemo(ctx, DemoOptions{
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		OwnerIDs: []string{"owner-uid"},
		Backend:  backend,
		Sender:   sender,
		SelfPerception: &configv2.SelfPerception{
			Enabled:  true,
			TimeZone: "Asia/Shanghai",
		},
	})
	if err != nil {
		t.Fatalf("构造 inmem Demo 失败: %v", err)
	}
	defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()

	runV4M36CalibrationSuite(t, ctx, demo, inmem.NewCooldowns(), newInmemSilenceAudit(), shadow, func() int {
		return sender.Stats().Sent
	})
}

func TestV4M36CalibrationPG17(t *testing.T) {
	ctx, pgStore, shadow := shadowDB(t)
	cfg := configv2.Default()
	cfg.Persona.Dir = writeM3TestPersonaDir(t)
	cfg.Identity = configv2.Identity{SelfID: "fish-self", SelfName: "魔鱼", OwnerIDs: []string{"owner-uid"}}
	cfg.Web.Enabled = false
	cfg.Watch.Enabled = false
	cfg.LLM.Enabled = false
	cfg.Action.DryRun = true
	cfg.Action.AutoApproveLive = true
	cfg.SelfPerception = configv2.SelfPerception{
		Enabled:  true,
		TimeZone: "Asia/Shanghai",
	}

	a, err := newWithStores(ctx, cfg, Stores{
		Events: pgStore.Events, Scenes: pgStore.Scenes, Self: pgStore.Self, Memory: pgStore.Memory,
		Actions: pgStore.Actions, Attention: pgStore.Attention, Contexts: pgStore.Contexts,
		Injections: pgStore.Injections, Operator: pgStore.Operator, Audit: pgStore.Audit,
		Usage: pgStore.Usage, Social: pgStore.Social, Jobs: pgStore.Jobs, Viewer: pgStore.Viewer,
		Perception: pgStore.Perception, ChannelModes: pgStore.ChannelModes, Continuity: pgStore.Continuity,
		Experiences: shadow,
	}, nil, pgStore.Ping)
	if err != nil {
		t.Fatalf("装配 PG17 App 失败: %v", err)
	}
	defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()

	pgAudit := shadow.NewGateAudit()
	t.Cleanup(func() { _ = pgAudit.Close() })

	runV4M36CalibrationSuite(t, ctx, a, shadow, pgAudit, shadow, func() int {
		if stats, ok := a.DryRunStats(); ok {
			return stats.Sent
		}
		return 0
	})
}

func runV4M36CalibrationSuite(
	t *testing.T,
	ctx context.Context,
	a *App,
	cooldownStore coresilence.Store,
	audit coresilence.Audit,
	temporal toolruntime.TemporalRuntime,
	sentCount func() int,
) {
	t.Helper()
	now := time.Now().UTC()

	// =========================================================================
	// 1. BL-02：真实通道 -> readSilenceSnapshot -> Gate -> SubmitSilenceDecision -> 最终发送门控贯通
	// =========================================================================
	t.Run("BL02_RealChannelToFinalSendGateAndMisidentification", func(t *testing.T) {
		var (
			mu        sync.Mutex
			fastResp  = `{"action":"SILENT","proposition":"","silence_reason":"casual_chat","utility_score":0.1}`
			strongTxt = "今晚十一点流星雨最亮，一起抬头看！"
		)
		fast := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			return reasoner.Response{Text: fastResp}, nil
		}}
		strong := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			return reasoner.Response{Text: strongTxt}, nil
		}}
		gate, err := gatesilence.New(gatesilence.Options{
			Fast: fast, Strong: strong, Store: cooldownStore, Audit: audit,
			Read: a.readSilenceSnapshot, Active: true,
		})
		shadowCheck(t, err)

		roomThread := "live:room:77889"
		roomKey := coresilence.Room{Channel: event.ChannelLive, Thread: roomThread}
		// 施加普通公屏冷却退避，验证普通泛聊被挡、显式 @她 优先通道放行
		shadowCheck(t, gate.Feedback(ctx, roomKey, true))

		// 1a. 误判其他人反例：回复他人 reply_to_id="other-uid" 且正文带昵称；QQ @他人；第三人称提及
		for _, tc := range []struct {
			name string
			ev   event.Event
		}{
			{
				name: "live_reply_to_other",
				ev: event.Event{
					ID: "m36-mis-live-other", ThreadID: roomThread, Channel: event.ChannelLive,
					Scope: event.ScopePublic, ActorID: "viewer-a", ActorName: "观众甲",
					Text: "魔鱼在吗", Payload: json.RawMessage(`{"reply_to_id":"other-uid","reply_to_name":"魔鱼"}`),
					OccurredAt: now, ReceivedAt: now,
				},
			},
			{
				name: "qq_at_prefix_collision",
				ev: event.Event{
					ID: "m36-mis-qq-prefix", ThreadID: "qq:group:9988", Channel: event.ChannelQQ,
					Scope: event.ScopeRoom, ActorID: "viewer-a", ActorName: "观众甲",
					Text: "[CQ:at,qq=fish-self2] 魔鱼在吗", OccurredAt: now, ReceivedAt: now,
				},
			},
			{
				name: "third_person_chatter",
				ev: event.Event{
					ID: "m36-mis-3p", ThreadID: roomThread, Channel: event.ChannelLive,
					Scope: event.ScopePublic, ActorID: "viewer-a", ActorName: "观众甲",
					Text: "我看魔鱼直播好久了", OccurredAt: now, ReceivedAt: now,
				},
			},
		} {
			snap, err := a.readSilenceSnapshot(ctx, event.Delivery{Owner: tc.ev.ActorID, Event: tc.ev})
			shadowCheck(t, err)
			if snap.Direct {
				t.Fatalf("误判反例[%s] Direct 必须为 false", tc.name)
			}
		}

		// 1b. 显式 @她 贯通：经 App.Ingest -> 房间轻微 seq 滚动 (+2) -> Gate -> SubmitSilenceDecision -> 最终发送门控 -> Sender
		hints := event.ClassifyMessage("@魔鱼 今晚有流星吗？", "fish-self", "魔鱼", false)
		resDirect, err := a.Ingest(ctx, event.Event{
			ID: "m36-live-direct-1", ThreadID: roomThread, Channel: event.ChannelLive,
			Scope: event.ScopePublic, ActorID: "viewer-direct-a", ActorName: "海盐泡芙",
			AddresseeID: hints.AddresseeID, Salience: hints.Salience, Tags: hints.Tags,
			Kind: event.KindMessage, Text: "@魔鱼 今晚有流星吗？", OccurredAt: now, ReceivedAt: now,
		})
		shadowCheck(t, err)
		shadowCheck(t, a.Room.Wait(ctx, roomThread))

		// 使用真实同房 2 条新消息制造轻微同房滚动 (+2)，验证轻度滚动放行
		reads := 0
		gateMild, err := gatesilence.New(gatesilence.Options{
			Fast: fast, Strong: strong, Store: cooldownStore, Audit: audit, Active: true,
			Read: func(rctx context.Context, d event.Delivery) (gatesilence.Snapshot, error) {
				reads++
				if reads == 2 {
					for i := range 2 {
						_, _ = a.Ingest(rctx, event.Event{
							ID: "m36-mild-drift-" + string(rune('a'+i)) + "-" + d.Event.ID, ThreadID: roomThread, Channel: event.ChannelLive,
							Scope: event.ScopePublic, ActorID: "viewer-chatter", ActorName: "路人",
							Kind: event.KindMessage, Text: "路过围观", OccurredAt: now.Add(time.Duration(i+1) * time.Millisecond), ReceivedAt: now.Add(time.Duration(i+1) * time.Millisecond),
						})
					}
					_ = a.Room.Wait(rctx, roomThread)
				}
				return a.readSilenceSnapshot(rctx, d)
			},
		})
		shadowCheck(t, err)
		// 对新建 Gate 重新进入普通冷却，证明优先通道在冷却期仍放行
		shadowCheck(t, gateMild.Feedback(ctx, roomKey, true))

		beforeSent := sentCount()
		deliv := event.Delivery{Owner: resDirect.Event.ActorID, Event: resDirect.Event}
		outDirect, err := gateMild.Evaluate(ctx, deliv)
		shadowCheck(t, err)
		if outDirect.Action != "speak" || outDirect.Shadow {
			t.Fatalf("显式 @她 优先通道应放行 speak，实际: %+v", outDirect)
		}
		// 经真实 SubmitSilenceDecision -> Dispatcher -> Policy -> ActionLedger -> dmSendGuard -> Sender
		shadowCheck(t, a.SubmitSilenceDecision(ctx, deliv, outDirect))
		if got := sentCount(); got != beforeSent+1 {
			t.Fatalf("SubmitSilenceDecision 应通过最终发送门控完成投递，预期 %d，实际 %d", beforeSent+1, got)
		}

		// 1c. 最终发送门控护栏：全局暂停（dmSendGuard global_paused）生效后，即使 Gate 放行另一用户的显式 @她，最终发送门控仍必须拦截外发
		shadowCheck(t, a.Operator.Pause(ctx, "owner", "m36_guard_check"))
		t.Cleanup(func() {
			_ = a.Operator.Resume(context.WithoutCancel(ctx), "owner", "restore")
		})
		mu.Lock()
		strongTxt = "换一句不复读的新流星回复！"
		mu.Unlock()
		resDirect2, err := a.Ingest(ctx, event.Event{
			ID: "m36-live-direct-2", ThreadID: roomThread, Channel: event.ChannelLive,
			Scope: event.ScopePublic, ActorID: "viewer-direct-b", ActorName: "晚风南岸",
			AddresseeID: "fish-self", Salience: 1, Kind: event.KindMessage,
			Text: "@魔鱼 现在能看到吗？", OccurredAt: now.Add(time.Second), ReceivedAt: now.Add(time.Second),
		})
		shadowCheck(t, err)
		shadowCheck(t, a.Room.Wait(ctx, roomThread))
		reads = 0
		deliv2 := event.Delivery{Owner: resDirect2.Event.ActorID, Event: resDirect2.Event}
		outDirect2, err := gateMild.Evaluate(ctx, deliv2)
		shadowCheck(t, err)
		if outDirect2.Action != "speak" {
			t.Fatalf("第二名观众显式 @她 应通过 Gate，实际: %+v", outDirect2)
		}
		sentBeforeBlocked := sentCount()
		_ = a.SubmitSilenceDecision(ctx, deliv2, outDirect2)
		if sentCount() != sentBeforeBlocked {
			t.Fatalf("全局暂停下最终发送门控必须拦截实际外发，before=%d after=%d", sentBeforeBlocked, sentCount())
		}
		shadowCheck(t, a.Operator.Resume(ctx, "owner", "restore"))

		// 1d. 同用户恶意连 @ 独立限流
		delivSpam := event.Delivery{Owner: resDirect.Event.ActorID, Event: resDirect.Event}
		delivSpam.Event.ID = "m36-live-direct-spam"
		outSpam, err := gateMild.Evaluate(ctx, delivSpam)
		shadowCheck(t, err)
		if outSpam.Action != "stay_silent" || outSpam.Reason != "direct_user_rate_limit" {
			t.Fatalf("单用户恶意连 @ 应命中 direct_user_rate_limit，实际: %+v", outSpam)
		}
	})

	// =========================================================================
	// 2. BL-03：CAPA 场景软加权（高密刷屏高门槛 vs 熟人倾诉/玩梗/冷场/私聊短共鸣 + 10m 复读拦截）
	// =========================================================================
	t.Run("BL03_CAPASceneSoftWeightingAndEchoGuard", func(t *testing.T) {
		var (
			mu        sync.Mutex
			fastResp  string
			strongTxt string
		)
		fast := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			return reasoner.Response{Text: fastResp}, nil
		}}
		strong := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			return reasoner.Response{Text: strongTxt}, nil
		}}
		gate, err := gatesilence.New(gatesilence.Options{
			Fast: fast, Strong: strong, Store: cooldownStore, Audit: audit,
			Read: a.readSilenceSnapshot, Active: false,
		})
		shadowCheck(t, err)

		// 2a. 熟人倾诉（熟悉度 >= 0.6）：通过真实 App.readSilenceSnapshot 识别 SceneFamiliarVent，允许短情绪共鸣
		famThread := "qq:group:m36-familiar"
		famActor := "familiar-pal"
		for i := range 6 {
			_, err := a.Ingest(ctx, event.Event{
				ID: "m36-fam-hist-" + string(rune('a'+i)), ThreadID: famThread, Channel: event.ChannelQQ,
				Scope: event.ScopeRoom, ActorID: famActor, ActorName: "老友阿林",
				Kind: event.KindMessage, Text: "聊聊日常", OccurredAt: now.Add(-time.Duration(30-i) * time.Minute),
			})
			shadowCheck(t, err)
		}
		resVent, err := a.Ingest(ctx, event.Event{
			ID: "m36-fam-vent", ThreadID: famThread, Channel: event.ChannelQQ,
			Scope: event.ScopeRoom, ActorID: famActor, ActorName: "老友阿林",
			Kind: event.KindMessage, Text: "今天连续加班改稿，真的好累呀",
			OccurredAt: now, ReceivedAt: now,
		})
		shadowCheck(t, err)
		shadowCheck(t, a.Room.Wait(ctx, famThread))

		snapFam, err := a.readSilenceSnapshot(ctx, event.Delivery{Owner: famActor, Event: resVent.Event})
		shadowCheck(t, err)
		if !snapFam.Familiar || snapFam.SceneKind != coresilence.SceneFamiliarVent {
			t.Fatalf("熟人倾诉场景识别异常: familiar=%v scene=%q", snapFam.Familiar, snapFam.SceneKind)
		}
		mu.Lock()
		fastResp = `{"action":"SPEAK","proposition":"嗯嗯","utility_score":0.58,"emotion_score":0.82}`
		strongTxt = "抱抱阿林，今天真的辛苦啦，歇会儿喝口温水吧！"
		mu.Unlock()
		outFam, err := gate.Evaluate(ctx, event.Delivery{Owner: famActor, Event: resVent.Event})
		shadowCheck(t, err)
		if outFam.Action != "speak" {
			t.Fatalf("熟人倾诉应允许自然短情绪共鸣，实际: %+v", outFam)
		}

		// 2b. 高密刷屏公屏：10 秒内连续 6 条 666 刷屏 -> HighDensitySpam=true，抬高门槛拦截纯附和
		spamThread := "live:room:m36-spam-flood"
		var lastSpam event.Event
		for i := range 6 {
			r, err := a.Ingest(ctx, event.Event{
				ID: "m36-spam-" + string(rune('a'+i)), ThreadID: spamThread, Channel: event.ChannelLive,
				Scope: event.ScopePublic, ActorID: "spam-" + string(rune('a'+i)), ActorName: "弹幕",
				Kind: event.KindMessage, Text: "666666",
				OccurredAt: now.Add(time.Duration(i) * time.Second), ReceivedAt: now.Add(time.Duration(i) * time.Second),
			})
			shadowCheck(t, err)
			lastSpam = r.Event
		}
		shadowCheck(t, a.Room.Wait(ctx, spamThread))
		snapSpam, err := a.readSilenceSnapshot(ctx, event.Delivery{Owner: lastSpam.ActorID, Event: lastSpam})
		shadowCheck(t, err)
		if !snapSpam.HighDensitySpam || snapSpam.SceneKind != coresilence.SceneSpamFlood {
			t.Fatalf("高密刷屏公屏场景识别异常: spam=%v scene=%q", snapSpam.HighDensitySpam, snapSpam.SceneKind)
		}
		mu.Lock()
		fastResp = `{"action":"SPEAK","proposition":"哈哈哈","utility_score":0.95,"emotion_score":0.95,"scene":"banter"}`
		mu.Unlock()
		outSpam, err := gate.Evaluate(ctx, event.Delivery{Owner: lastSpam.ActorID, Event: lastSpam})
		shadowCheck(t, err)
		if outSpam.Action != "stay_silent" || outSpam.Reason != "low_utility" {
			t.Fatalf("高密刷屏公屏应拦截纯附和，实际: %+v", outSpam)
		}

		// 2c. 冷场暖场（距上条消息超过 2 分钟）：识别 ColdRoom -> SceneColdWarmup，允许短暖场共鸣
		coldThread := "live:room:m36-cold-warmup"
		_, err = a.Ingest(ctx, event.Event{
			ID: "m36-cold-old", ThreadID: coldThread, Channel: event.ChannelLive,
			Scope: event.ScopePublic, ActorID: "viewer-old", ActorName: "旧观众",
			Kind: event.KindMessage, Text: "刚才那首曲子真好听",
			OccurredAt: now.Add(-5 * time.Minute), ReceivedAt: now.Add(-5 * time.Minute),
		})
		shadowCheck(t, err)
		resCold, err := a.Ingest(ctx, event.Event{
			ID: "m36-cold-now", ThreadID: coldThread, Channel: event.ChannelLive,
			Scope: event.ScopePublic, ActorID: "viewer-new", ActorName: "新观众",
			Kind: event.KindMessage, Text: "好安静呀",
			OccurredAt: now, ReceivedAt: now,
		})
		shadowCheck(t, err)
		shadowCheck(t, a.Room.Wait(ctx, coldThread))
		snapCold, err := a.readSilenceSnapshot(ctx, event.Delivery{Owner: resCold.Event.ActorID, Event: resCold.Event})
		shadowCheck(t, err)
		if !snapCold.ColdRoom || snapCold.SceneKind != coresilence.SceneColdWarmup {
			t.Fatalf("冷场暖场场景识别异常: cold=%v scene=%q", snapCold.ColdRoom, snapCold.SceneKind)
		}
		mu.Lock()
		fastResp = `{"action":"SPEAK","proposition":"嗯嗯","utility_score":0.64}`
		strongTxt = "今晚风静悄悄的，我一直都在这儿陪着大家呢！"
		mu.Unlock()
		outCold, err := gate.Evaluate(ctx, event.Delivery{Owner: resCold.Event.ActorID, Event: resCold.Event})
		shadowCheck(t, err)
		if outCold.Action != "speak" {
			t.Fatalf("冷场暖场应允许自然短共鸣，实际: %+v", outCold)
		}

		// 2c-1. 抛梗玩梗（正例）与普通中性闲聊（反例）：玩梗识别 SceneBanter 放行短共鸣，中性闲聊保持 SceneDefault
		banterThread := "qq:group:m36-banter"
		resBanter, err := a.Ingest(ctx, event.Event{
			ID: "m36-banter-1", ThreadID: banterThread, Channel: event.ChannelQQ,
			Scope: event.ScopeRoom, ActorID: "viewer-joke", ActorName: "抛梗观众",
			Kind: event.KindMessage, Text: "哈哈笑死，这波操作真整活",
			OccurredAt: now, ReceivedAt: now,
		})
		shadowCheck(t, err)
		shadowCheck(t, a.Room.Wait(ctx, banterThread))
		snapBanter, err := a.readSilenceSnapshot(ctx, event.Delivery{Owner: resBanter.Event.ActorID, Event: resBanter.Event})
		shadowCheck(t, err)
		if snapBanter.SceneKind != coresilence.SceneBanter {
			t.Fatalf("抛梗玩梗应识别为 SceneBanter，实际: %q", snapBanter.SceneKind)
		}
		mu.Lock()
		fastResp = `{"action":"SPEAK","proposition":"哈哈","utility_score":0.64,"emotion_score":0.76}`
		strongTxt = "哈哈哈这波操作太绝啦！"
		mu.Unlock()
		outBanter, err := gate.Evaluate(ctx, event.Delivery{Owner: resBanter.Event.ActorID, Event: resBanter.Event})
		shadowCheck(t, err)
		if outBanter.Action != "speak" {
			t.Fatalf("抛梗玩梗应允许自然短共鸣，实际: %+v", outBanter)
		}

		// 2d. M3.5 Context-Only 红线不退化
		outCtxOnly, err := gate.Evaluate(ctx, event.Delivery{
			Owner: person.OwnerID,
			Event: event.Event{
				ID: "m36-ctx-only", Domain: event.Environment, Kind: event.KindEnvTimeSegmentChanged,
				Scope: event.ScopePublic, Channel: event.ChannelSystem, ThreadID: "environment:clock",
				Severity: 1, Delta: event.TimeSegmentEvening, OccurredAt: now, ReceivedAt: now,
			},
		})
		shadowCheck(t, err)
		if outCtxOnly.Action != "stay_silent" || outCtxOnly.Reason != "context_only" {
			t.Fatalf("Context-Only 红线不得退化: %+v", outCtxOnly)
		}
	})

	// =========================================================================
	// 3. BL-01：NO_MATCH 纠偏后保留防编造与写授权底线
	// =========================================================================
	t.Run("BL01_NoMatchCalibrationKeepsGuardrails", func(t *testing.T) {
		searchTool := toolruntime.SearchCommitments(temporal)
		out, err := searchTool.Run(ctx, `{"query":"不存在的约定"}`, toolruntime.Scope{
			ActorID:  "viewer-nomatch",
			ThreadID: "qq:fish-self:private:viewer-nomatch",
			ContextRequest: corecontext.Request{
				Now:      now,
				ThreadID: "qq:fish-self:private:viewer-nomatch",
				Scene:    scene.Scene{Channel: event.ChannelQQ, Kind: scene.KindDM, ThreadID: "qq:fish-self:private:viewer-nomatch"},
				Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:fish-self:private:viewer-nomatch", ActorID: "viewer-nomatch", Private: true},
			},
		})
		shadowCheck(t, err)
		var env struct {
			Status          string `json:"status"`
			QueryReceiptID  string `json:"query_receipt_id"`
			PolicyDirective string `json:"policy_directive"`
		}
		shadowCheck(t, json.Unmarshal([]byte(out.Summary), &env))
		if env.Status != "NO_MATCH" || !strings.HasPrefix(env.QueryReceiptID, "rcpt_") ||
			!strings.Contains(env.PolicyDirective, "禁止凭记忆编造") ||
			!strings.Contains(env.PolicyDirective, "不必机械追问") {
			t.Fatalf("NO_MATCH 纠偏后信封或防编造底线异常: %+v", env)
		}
	})

	// =========================================================================
	// 4. BL-04：PromptTier2Dynamic 自身摘要合计封顶 2–3 行 + 静态前缀字节 100% 不变
	// =========================================================================
	t.Run("BL04_Tier2SelfSummaryCapAndCacheInvariance", func(t *testing.T) {
		if a.SelfPerception == nil {
			t.Fatal("App.SelfPerception 未装配")
		}
		qlog, ok := a.Stores.Events.(event.QueuedLog)
		if !ok {
			t.Fatal("EventLog 未实现 QueuedLog")
		}
		temporalSrc, _ := a.Stores.Experiences.(contextproviders.TemporalSource)
		providers := contextproviders.All(contextproviders.Deps{
			Temporal:       temporalSrc,
			Persona:        a.Persona,
			SelfID:         a.Config.Identity.SelfID,
			Self:           a.Stores.Self,
			SelfPerception: a.SelfPerception,
			Memory:         a.Stores.Memory,
			Now:            func() time.Time { return now },
		})
		compiler, err := corecontext.NewCompiler(providers, nil, 8000, func() time.Time { return now })
		shadowCheck(t, err)

		compile := func(ch event.Channel, threadID, actorID string, priv bool) (corecontext.TieredPrompt, corecontext.SectionData, corecontext.SectionData) {
			sc := scene.New(scene.Thread{ID: threadID, Kind: scene.KindRoom, Channel: ch, CreatedAt: now})
			req := corecontext.Request{
				ThreadID:    threadID,
				Scene:       sc,
				Audience:    event.Audience{Channel: ch, ThreadID: threadID, ActorID: actorID, Private: priv},
				OwnerIDs:    a.Config.Identity.OwnerIDs,
				ToolSchemas: "tool:live_status\ntool:recall_experiences",
				Now:         now,
			}
			snap, err := compiler.Compile(ctx, req)
			shadowCheck(t, err)
			var selfSec, tempSec corecontext.SectionData
			sections := make([]corecontext.SectionData, 0, len(providers))
			for _, p := range providers {
				sec, err := p.Provide(ctx, req)
				shadowCheck(t, err)
				if sec.Section == "" {
					sec.Section = p.Section()
				}
				if sec.Section == corecontext.SectionSelf {
					selfSec = sec
				}
				if sec.Section == corecontext.SectionTemporal {
					tempSec = sec
				}
				sections = append(sections, sec)
			}
			tiered := corecontext.RenderTiered(snap, sections)
			if !strings.HasPrefix(snap.Rendered, tiered.StaticPrefix) {
				t.Fatal("Compile 渲染前缀与 RenderTiered.StaticPrefix 不一致")
			}
			return tiered, selfSec, tempSec
		}

		liveBefore, _, _ := compile(event.ChannelLive, "live:room:m36-cap", "viewer-1", false)
		dmBefore, _, _ := compile(event.ChannelDM, "dm:fish-self:viewer-1", "viewer-1", true)

		// 叠加写入 6 类 M3.5 自身与环境事件
		for _, ev := range []event.Event{
			{ID: "m36-seg", DedupeKey: "m36-seg", Domain: event.Environment, Kind: event.KindEnvTimeSegmentChanged, Scope: event.ScopePublic, Channel: event.ChannelSystem, ThreadID: "environment:clock", Severity: 1, Delta: event.TimeSegmentEvening, OccurredAt: now.Add(-6 * time.Minute)},
			{ID: "m36-idle", DedupeKey: "m36-idle", Domain: event.Environment, Kind: event.KindEnvChannelIdleMilestone, Scope: event.ScopeSystem, Channel: event.ChannelLive, ThreadID: "live:room:m36-cap", Severity: 1, Delta: 6, OccurredAt: now.Add(-5 * time.Minute)},
			{ID: "m36-restart", DedupeKey: "m36-restart", Domain: event.System, Kind: event.KindSystemRestartRecovered, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self", Severity: 2, Delta: 600, OccurredAt: now.Add(-4 * time.Minute)},
			{ID: "m36-cap", DedupeKey: "m36-cap", Domain: event.System, Kind: event.KindSystemCapabilityChanged, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self", Severity: 2, Tags: []string{"+tool:web_search", "+feature:watch"}, OccurredAt: now.Add(-3 * time.Minute)},
			{ID: "m36-prof", DedupeKey: "m36-prof", Domain: event.Account, Kind: event.KindAccountProfileChanged, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self", Severity: 2, Tags: []string{"face", "sign"}, OccurredAt: now.Add(-2 * time.Minute)},
			{ID: "m36-risk", DedupeKey: "m36-risk", Domain: event.Account, Kind: event.KindAccountRiskControlTriggered, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self", Severity: 3, OccurredAt: now.Add(-time.Minute)},
		} {
			_, err := qlog.AppendQueued(ctx, person.OwnerID, ev)
			shadowCheck(t, err)
		}
		for {
			_, err := a.SelfPerception.Ingestor.Step(ctx)
			if err == event.ErrNotFound {
				break
			}
			shadowCheck(t, err)
		}

		liveAfter, liveSelf, liveTemp := compile(event.ChannelLive, "live:room:m36-cap", "viewer-1", false)
		dmAfter, dmSelf, dmTemp := compile(event.ChannelDM, "dm:fish-self:viewer-1", "viewer-1", true)
		ownerAfter, ownerSelf, ownerTemp := compile(event.ChannelDM, "dm:fish-self:owner-uid", "owner-uid", true)

		if !bytes.Equal([]byte(liveBefore.Tier0Static), []byte(dmBefore.Tier0Static)) ||
			!bytes.Equal([]byte(liveBefore.Tier0Static), []byte(liveAfter.Tier0Static)) ||
			!bytes.Equal([]byte(liveAfter.Tier0Static), []byte(dmAfter.Tier0Static)) {
			t.Fatal("跨渠道 Tier 0 静态前缀字节发生变化")
		}
		if !bytes.Equal([]byte(liveBefore.StaticPrefix), []byte(liveAfter.StaticPrefix)) ||
			!bytes.Equal([]byte(dmBefore.StaticPrefix), []byte(dmAfter.StaticPrefix)) {
			t.Fatal("同渠道 Tier 0+1 静态前缀字节发生变化")
		}

		assertCapped := func(label string, selfSec, tempSec corecontext.SectionData) {
			t.Helper()
			var selfLines, tempLines []string
			for _, raw := range strings.Split(selfSec.Text, "\n") {
				if s := strings.TrimSpace(raw); s != "" {
					selfLines = append(selfLines, s)
				}
			}
			for _, raw := range strings.Split(tempSec.Text, "\n") {
				s := strings.TrimSpace(raw)
				if s == "" || strings.HasPrefix(s, "[ACTIVE_TRUTH") || strings.HasPrefix(s, "[HISTORICAL_EPISODES") {
					continue
				}
				tempLines = append(tempLines, s)
			}
			total := len(selfLines) + len(tempLines)
			if total < 2 || total > 3 {
				t.Fatalf("%s 自身摘要合计行数超出 2–3 行封顶: total=%d (self=%d, temporal=%d)\nself:\n%s\ntemp:\n%s",
					label, total, len(selfLines), len(tempLines), selfSec.Text, tempSec.Text)
			}
			for _, line := range append(selfLines, tempLines...) {
				if runes := utf8.RuneCountInString(line); runes > 100 {
					t.Fatalf("%s 单行超过超短上限 (%d runes): %q", label, runes, line)
				}
			}
		}
		assertCapped("live", liveSelf, liveTemp)
		assertCapped("dm", dmSelf, dmTemp)
		assertCapped("owner_dm", ownerSelf, ownerTemp)

		if strings.Contains(liveAfter.Tier2Dynamic, "平台保护限制") || strings.Contains(dmAfter.Tier2Dynamic, "平台保护限制") {
			t.Fatal("非主人场景泄露了 Severity=3 风控告警")
		}
		if !strings.Contains(ownerAfter.Tier2Dynamic, "平台保护限制") {
			t.Fatalf("主人私聊缺少 Severity=3 告警槽位:\n%s", ownerAfter.Tier2Dynamic)
		}
	})
}
