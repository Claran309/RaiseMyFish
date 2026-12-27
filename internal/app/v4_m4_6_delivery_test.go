package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/obs"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

// TestV4M46PublicDirectMentionFullChainDelivery 模拟与 A1 同结构的合成公屏定向 @mention 完整链：
// App.NewDemo + 虚拟时钟 + Ingest -> Room.Wait -> Tick -> Worker -> dryrun，
// 覆盖 7 轮定向点名（含短回复与超 40 字无句末标点的自然回复），验证不再误丢弃。
func TestV4M46PublicDirectMentionFullChainDelivery(t *testing.T) {
	ctx := t.Context()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	replies := []struct {
		text             string
		completionTokens int
	}{
		{"在呀，今晚风很舒服！", 15},
		{"哈哈这个暗号我记下了，咱俩私下玩！", 19},
		{"收到啦，这就来陪你聊。", 22},
		{"哈哈你这问题问得太突然啦，我刚才差点没反应过来，不过仔细想想其实还挺有意思的呢，咱俩慢慢聊", 29},
		{"哎呀这个新想法听着真好玩～虽然细节还得再琢磨一下不过我觉得完全可以试一试顺便记个暗号一起玩", 35},
		{"今晚直播间气氛特别轻松，刚才听你讲完我都忍不住笑出声了，回头再聊点更有意思的新鲜事儿吧", 42},
		{"我觉得今天晚上这波节奏完全可以再稳一点再等等大家把想聊的话题都抛出来之后咱们一起接梗玩呀", 44},
	}

	var replyMu sync.Mutex
	replyIdx := 0
	sender := dryrun.NewWithClock(nowFn)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		Now:      nowFn,
		Sender:   sender,
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			replyMu.Lock()
			idx := replyIdx
			if idx >= len(replies) {
				idx = len(replies) - 1
			}
			replyIdx++
			replyMu.Unlock()
			item := replies[idx]
			return reasoner.Response{
				Text:             item.text,
				Model:            "synthetic-chat",
				FinishReason:     "stop",
				CompletionTokens: item.completionTokens,
				Usage: reasoner.Usage{
					PromptTokens:     obs.IntPtr(120),
					CompletionTokens: obs.IntPtr(item.completionTokens),
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("构造 Demo 失败：%v", err)
	}
	defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()

	threadID := "live:synthetic-m46"
	for i := range replies {
		if i > 0 {
			advance(15 * time.Second)
		}
		text := fmt.Sprintf("@魔鱼 第%d轮测试，设个暗号咱俩私下玩吗？", i+1)
		hints := event.ClassifyMessage(text, "fish-self", "魔鱼", true)
		if hints.Salience != 1 || !event.HasTag(hints.Tags, "direct") || !event.HasTag(hints.Tags, "mention") {
			t.Fatalf("第 %d 轮未命中 direct+mention 标签或 salience!=1：%+v", i+1, hints)
		}
		_, err := a.Ingest(ctx, event.Event{
			ID:          fmt.Sprintf("ev-m46-direct-%d", i+1),
			ThreadID:    threadID,
			Channel:     event.ChannelLive,
			Scope:       event.ScopePublic,
			ActorID:     fmt.Sprintf("viewer-m46-%d", i+1),
			ActorName:   fmt.Sprintf("合成观众%d", i+1),
			AddresseeID: hints.AddresseeID,
			Salience:    hints.Salience,
			Tags:        hints.Tags,
			Kind:        event.KindMessage,
			Text:        text,
			OccurredAt:  nowFn(),
			ReceivedAt:  nowFn(),
		})
		if err != nil {
			t.Fatalf("第 %d 轮 Ingest 失败：%v", i+1, err)
		}
		if err := a.Room.Wait(ctx, threadID); err != nil {
			t.Fatalf("第 %d 轮 Room.Wait 失败：%v", i+1, err)
		}
		tick, err := a.Tick(ctx)
		if err != nil {
			t.Fatalf("第 %d 轮 Tick 失败：%v", i+1, err)
		}
		if tick.Opportunities != 1 || tick.Busy != 0 || tick.Deferred != 0 {
			t.Fatalf("第 %d 轮 Tick 计数异常：%+v", i+1, tick)
		}
	}

	stats, ok := a.DryRunStats()
	if !ok {
		t.Fatal("DryRunStats 不可用")
	}
	if stats.Sent != len(replies) {
		t.Fatalf("7 轮定向 @mention 应全部送达 dryrun，实际 sent=%d attempts=%d", stats.Sent, stats.Attempts)
	}
	if reasons, _ := a.Metrics.NonDeliverySnapshot(); len(reasons) != 0 {
		t.Fatalf("7 轮全部送达不应有未发送原因：%+v", reasons)
	}
	actions, err := a.Stores.Actions.(action.Lister).ListActions(ctx, action.StatusAcked, 20)
	if err != nil || len(actions) != len(replies) {
		t.Fatalf("已确认动作数量异常：len=%d err=%v", len(actions), err)
	}
	foundBanter := false
	for _, act := range actions {
		if utf8.RuneCountInString(act.Text) > 40 {
			t.Fatalf("直播发送正文超过 40 字上限：%q", act.Text)
		}
		if strings.Contains(act.Text, "咱俩私下玩") {
			foundBanter = true
		}
		if strings.Contains(act.Text, "没有确认创建提醒") {
			t.Fatalf("日常暗号玩梗不应被 VerifyCommitmentReply 误回退：%q", act.Text)
		}
	}
	if !foundBanter {
		t.Fatal("预期保留日常暗号玩梗回复正文")
	}
}

// TestV4M46DeliveryInterceptReasonsAndGuardrailsRegression 覆盖各类合法拦截边界：
// 审批等待、空回复、输出截断、通道仅采集、同用户冷却、事件幂等与主动沉默门控（BL-02），
// 并校验每次未发送均有结构化原因码且不泄漏正文或观众 PII。
func TestV4M46DeliveryInterceptReasonsAndGuardrailsRegression(t *testing.T) {
	ctx := t.Context()

	t.Run("waiting_approval_empty_truncated_cooldown_idempotency_and_privacy", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
		nowFn := func() time.Time { return now }

		// 1. 审批边界（AutoApproveLive=false）
		autoApproveFalse := false
		appApproval, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼", Now: nowFn, AutoApproveLive: &autoApproveFalse,
			Sender: dryrun.NewWithClock(nowFn),
			Script: func(reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{Text: "隐私探测正文-绝不能入原因码"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = appApproval.Close(context.WithoutCancel(ctx)) }()

		evApproval := makeSyntheticDirectLiveEvent("ev-approval-1", "live:reg-1", "viewer-a", "敏感昵称甲", "@魔鱼 敏感提问正文", nowFn())
		if _, err := appApproval.Ingest(ctx, evApproval); err != nil {
			t.Fatal(err)
		}
		if err := appApproval.Room.Wait(ctx, evApproval.ThreadID); err != nil {
			t.Fatal(err)
		}
		if _, err := appApproval.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if stats, _ := appApproval.DryRunStats(); stats.Sent != 0 {
			t.Fatalf("待审批模式不应直接发送：%+v", stats)
		}
		reasons, recent := appApproval.Metrics.NonDeliverySnapshot()
		if reasons["waiting_approval:live_approval"] != 1 {
			t.Fatalf("应记录 waiting_approval:live_approval，实际 %+v", reasons)
		}
		rawObs, err := json.Marshal(recent)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"隐私探测正文", "敏感昵称甲", "敏感提问正文"} {
			if strings.Contains(string(rawObs), secret) {
				t.Fatalf("未发送结构化观测泄漏敏感内容 %q：%s", secret, string(rawObs))
			}
		}

		// 2a. 空模型回复 -> empty_reply
		appEmpty, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼", Now: nowFn,
			Sender: dryrun.NewWithClock(nowFn),
			Script: func(reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{Text: "   ", FinishReason: "stop"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = appEmpty.Close(context.WithoutCancel(ctx)) }()

		evEmpty := makeSyntheticDirectLiveEvent("ev-empty-1", "live:reg-2", "viewer-b", "观众乙", "@魔鱼 在吗", nowFn())
		if _, err := appEmpty.Ingest(ctx, evEmpty); err != nil {
			t.Fatal(err)
		}
		if err := appEmpty.Room.Wait(ctx, evEmpty.ThreadID); err != nil {
			t.Fatal(err)
		}
		if _, err := appEmpty.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if r, _ := appEmpty.Metrics.NonDeliverySnapshot(); r["empty_reply"] != 1 {
			t.Fatalf("空回复应记录 empty_reply，实际 %+v", r)
		}

		// 2b. 截断回复（finish_reason=length）-> live_reply_truncated
		appTrunc, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼", Now: nowFn,
			Sender: dryrun.NewWithClock(nowFn),
			Script: func(reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{Text: "说到一半被截断", FinishReason: "length"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = appTrunc.Close(context.WithoutCancel(ctx)) }()

		evTrunc := makeSyntheticDirectLiveEvent("ev-trunc-1", "live:reg-3", "viewer-c", "观众丙", "@魔鱼 讲讲", nowFn())
		if _, err := appTrunc.Ingest(ctx, evTrunc); err != nil {
			t.Fatal(err)
		}
		if err := appTrunc.Room.Wait(ctx, evTrunc.ThreadID); err != nil {
			t.Fatal(err)
		}
		if _, err := appTrunc.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if r, _ := appTrunc.Metrics.NonDeliverySnapshot(); r["live_reply_truncated"] != 1 {
			t.Fatalf("截断回复应记录 live_reply_truncated，实际 %+v", r)
		}

		// 2c. 正常回复 + 同事件幂等重放（不双发）+ 同用户 8s 内冷却（actor_cooldown）+ 通道仅采集（collect_only）
		appMain, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼", Now: nowFn,
			Sender: dryrun.NewWithClock(nowFn),
			Script: func(reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{Text: "收到啦，稳稳的！", FinishReason: "stop"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = appMain.Close(context.WithoutCancel(ctx)) }()

		now = now.Add(15 * time.Second)
		evOK := makeSyntheticDirectLiveEvent("ev-ok-1", "live:reg-4", "viewer-d", "观众丁", "@魔鱼 晚上好", nowFn())
		if _, err := appMain.Ingest(ctx, evOK); err != nil {
			t.Fatal(err)
		}
		if _, err := appMain.Ingest(ctx, evOK); err != nil {
			t.Fatal(err)
		}
		if err := appMain.Room.Wait(ctx, evOK.ThreadID); err != nil {
			t.Fatal(err)
		}
		if _, err := appMain.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if stats, _ := appMain.DryRunStats(); stats.Sent != 1 {
			t.Fatalf("同事件重复入站必须幂等仅发 1 次，实际 %+v", stats)
		}

		now = now.Add(2 * time.Second)
		evCool := makeSyntheticDirectLiveEvent("ev-cool-2", "live:reg-4", "viewer-d", "观众丁", "@魔鱼 再叫一次", nowFn())
		if _, err := appMain.Ingest(ctx, evCool); err != nil {
			t.Fatal(err)
		}
		if err := appMain.Room.Wait(ctx, evCool.ThreadID); err != nil {
			t.Fatal(err)
		}
		tickCool, err := appMain.Tick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if tickCool.Deferred != 1 {
			t.Fatalf("同用户 8s 内连发应保留冷却延后，实际 %+v", tickCool)
		}
		if r, _ := appMain.Metrics.NonDeliverySnapshot(); r["actor_cooldown"] < 1 {
			t.Fatalf("同用户冷却应记录 actor_cooldown，实际 %+v", r)
		}

		// 2d. 通道仅采集模式（collect_only）-> channel_mode_blocked:collect_only
		now = now.Add(15 * time.Second)
		if _, err := appMain.SetChannelMode(ctx, event.ChannelLive, channel.ModeCollectOnly, "owner", "regression"); err != nil {
			t.Fatal(err)
		}
		evObs := makeSyntheticDirectLiveEvent("ev-obs-1", "live:reg-4", "viewer-e", "观众戊", "@魔鱼 仅采集测试", nowFn())
		if _, err := appMain.Ingest(ctx, evObs); err != nil {
			t.Fatal(err)
		}
		if err := appMain.Room.Wait(ctx, evObs.ThreadID); err != nil {
			t.Fatal(err)
		}
		if _, err := appMain.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if stats, _ := appMain.DryRunStats(); stats.Sent != 1 {
			t.Fatalf("collect_only 模式不得新增发送，实际 %+v", stats)
		}
		if r, _ := appMain.Metrics.NonDeliverySnapshot(); r["channel_mode_blocked:collect_only"] < 1 {
			t.Fatalf("collect_only 阻断应记录 channel_mode_blocked:collect_only，实际 %+v", r)
		}
	})

	t.Run("active_silence_gate_bl02_fits_long_live_direct_and_keeps_limits", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
		nowFn := func() time.Time { return now }
		sender := dryrun.NewWithClock(nowFn)
		a, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼", Now: nowFn, Sender: sender,
			SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: false},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()

		strongResp := "哈哈咱们设个暗号叫星光鱼饼，这个梗我记下了，下次对上暗号咱俩私下玩，肯定超级有意思"
		strong := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			return reasoner.Response{Text: strongResp}, nil
		}}
		fast := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
			return reasoner.Response{Text: `{"action":"SILENT","proposition":"","silence_reason":"casual","utility_score":0.1}`}, nil
		}}
		audit := newInmemSilenceAudit()
		gate, err := gatesilence.New(gatesilence.Options{
			Fast: fast, Strong: strong, Store: inmem.NewCooldowns(), Audit: audit,
			Read: a.readSilenceSnapshot, Now: nowFn, Active: true,
		})
		if err != nil {
			t.Fatal(err)
		}

		ev := makeSyntheticDirectLiveEvent("ev-bl02-long", "live:bl02-room", "viewer-bl02-1", "合成观众", "@魔鱼 设个暗号咱俩私下玩", nowFn())
		res, err := a.Ingest(ctx, ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, ev.ThreadID); err != nil {
			t.Fatal(err)
		}
		out, err := gate.Evaluate(ctx, event.Delivery{Owner: ev.ActorID, Event: res.Event})
		if err != nil || out.Action != "speak" || utf8.RuneCountInString(out.Text) > 40 {
			t.Fatalf("BL-02 直播定向长回复应适配 <=40 字并放行：out=%+v err=%v", out, err)
		}
		if err := a.SubmitSilenceDecision(ctx, event.Delivery{Owner: ev.ActorID, Event: res.Event}, out); err != nil {
			t.Fatalf("BL-02 提交提案失败：%v", err)
		}
		if stats, _ := a.DryRunStats(); stats.Sent != 1 {
			t.Fatalf("BL-02 适配后的直播定向回复应成功送达 dryrun，实际 %+v", stats)
		}

		// 同用户紧接着连 @ 仍命中 direct_user_rate_limit
		evSpam := makeSyntheticDirectLiveEvent("ev-bl02-spam", "live:bl02-room", "viewer-bl02-1", "合成观众", "@魔鱼 再叫你", nowFn())
		resSpam, err := a.Ingest(ctx, evSpam)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, evSpam.ThreadID); err != nil {
			t.Fatal(err)
		}
		outSpam, err := gate.Evaluate(ctx, event.Delivery{Owner: evSpam.ActorID, Event: resSpam.Event})
		if err != nil || outSpam.Action != "stay_silent" || outSpam.Reason != "direct_user_rate_limit" {
			t.Fatalf("BL-02 单用户连 @ 限流边界应保留：out=%+v err=%v", outSpam, err)
		}

		// 另一用户复读同回复文本仍命中 duplicate_echo
		evDup := makeSyntheticDirectLiveEvent("ev-bl02-dup", "live:bl02-room", "viewer-bl02-2", "合成观众2", "@魔鱼 也来对暗号", nowFn())
		resDup, err := a.Ingest(ctx, evDup)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, evDup.ThreadID); err != nil {
			t.Fatal(err)
		}
		outDup, err := gate.Evaluate(ctx, event.Delivery{Owner: evDup.ActorID, Event: resDup.Event})
		if err != nil || outDup.Action != "stay_silent" || outDup.Reason != "duplicate_echo" {
			t.Fatalf("BL-02 复读边界应保留：out=%+v err=%v", outDup, err)
		}
		recs := audit.Records()
		if len(recs) == 0 || recs[len(recs)-1].Reason != "duplicate_echo" {
			t.Fatalf("BL-02 审计应记录结构化原因码：%+v", recs)
		}
	})
}

func makeSyntheticDirectLiveEvent(id, threadID, actorID, actorName, text string, at time.Time) event.Event {
	hints := event.ClassifyMessage(text, "fish-self", "魔鱼", true)
	return event.Event{
		ID:          id,
		ThreadID:    threadID,
		Channel:     event.ChannelLive,
		Scope:       event.ScopePublic,
		ActorID:     actorID,
		ActorName:   actorName,
		AddresseeID: hints.AddresseeID,
		Salience:    hints.Salience,
		Tags:        hints.Tags,
		Kind:        event.KindMessage,
		Text:        text,
		OccurredAt:  at,
		ReceivedAt:  at,
	}
}

// TestV4M46RoomNonDeliveryDedupAcrossRepeatedTicks 验证连续 1 秒 Tick 下，
// 同一未建机会事件在 room_gate 与 attention 跳过路径只记录一次未发送原因，不放大计数也不刷爆环形缓冲。
func TestV4M46RoomNonDeliveryDedupAcrossRepeatedTicks(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	t.Run("collect_only_60_ticks_deduped_and_new_event_counted", func(t *testing.T) {
		a, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼", Now: nowFn,
			Sender: dryrun.NewWithClock(nowFn),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()

		if _, err := a.SetChannelMode(ctx, event.ChannelLive, channel.ModeCollectOnly, "owner", "dedup-test"); err != nil {
			t.Fatal(err)
		}
		ev1 := makeSyntheticDirectLiveEvent("ev-dedup-collect-1", "live:dedup-room", "viewer-1", "观众1", "@魔鱼 仅采集测试一", nowFn())
		if _, err := a.Ingest(ctx, ev1); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, ev1.ThreadID); err != nil {
			t.Fatal(err)
		}
		for range 60 {
			now = now.Add(time.Second)
			if _, err := a.Tick(ctx); err != nil {
				t.Fatal(err)
			}
		}
		reasons, recent := a.Metrics.NonDeliverySnapshot()
		if reasons["channel_mode_blocked:collect_only"] != 1 || len(recent) != 1 {
			t.Fatalf("60 次连续 Tick 同一事件应仅记录 1 次，实际 reasons=%+v recent_len=%d", reasons, len(recent))
		}

		// 第二条新事件仍应准确记录 1 次（总计 2 次）
		ev2 := makeSyntheticDirectLiveEvent("ev-dedup-collect-2", "live:dedup-room", "viewer-2", "观众2", "@魔鱼 仅采集测试二", nowFn())
		if _, err := a.Ingest(ctx, ev2); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, ev2.ThreadID); err != nil {
			t.Fatal(err)
		}
		for range 10 {
			now = now.Add(time.Second)
			if _, err := a.Tick(ctx); err != nil {
				t.Fatal(err)
			}
		}
		reasons, recent = a.Metrics.NonDeliverySnapshot()
		if reasons["channel_mode_blocked:collect_only"] != 2 || len(recent) != 2 {
			t.Fatalf("第二条新事件应递增至 2 且不再放大，实际 reasons=%+v recent_len=%d", reasons, len(recent))
		}
	})

	t.Run("attention_cooldown_skip_repeated_ticks_deduped", func(t *testing.T) {
		a, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish-self", SelfName: "魔鱼", Now: nowFn,
			Sender: dryrun.NewWithClock(nowFn),
			Script: func(reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{Text: "在呀！", FinishReason: "stop"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()

		ev1 := makeSyntheticDirectLiveEvent("ev-dedup-cool-1", "live:dedup-cool", "viewer-cool", "观众冷却", "@魔鱼 第一句", nowFn())
		if _, err := a.Ingest(ctx, ev1); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, ev1.ThreadID); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}

		// 1 秒后同用户再发一条触发 actor_cooldown，连续 5 次每秒 Tick（均在 8s 冷却窗内）应只记录 1 次
		now = now.Add(time.Second)
		ev2 := makeSyntheticDirectLiveEvent("ev-dedup-cool-2", "live:dedup-cool", "viewer-cool", "观众冷却", "@魔鱼 第二句", nowFn())
		if _, err := a.Ingest(ctx, ev2); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, ev2.ThreadID); err != nil {
			t.Fatal(err)
		}
		for range 5 {
			if _, err := a.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
		}
		reasons, recent := a.Metrics.NonDeliverySnapshot()
		if reasons["actor_cooldown"] != 1 || len(recent) != 1 {
			t.Fatalf("冷却窗内连续 5 次 Tick 同一事件应仅记录 1 次 actor_cooldown，实际 reasons=%+v recent_len=%d", reasons, len(recent))
		}
	})
}
