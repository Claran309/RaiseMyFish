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

	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/runtime/room"
)

func ingestLiveDanmaku(t *testing.T, ctx context.Context, a *App, threadID, id, actorID, actorName, text string, at time.Time) event.Event {
	t.Helper()
	hints := event.ClassifyMessage(text, a.Config.Identity.SelfID, a.Config.Identity.SelfName, false)
	ev := event.Event{
		ID:          id,
		DedupeKey:   id,
		Source:      "synthetic-live",
		Channel:     event.ChannelLive,
		ThreadID:    threadID,
		ActorID:     actorID,
		ActorName:   actorName,
		AddresseeID: hints.AddresseeID,
		Kind:        event.KindMessage,
		Text:        text,
		Scope:       event.ScopePublic,
		Salience:    hints.Salience,
		Tags:        hints.Tags,
		OccurredAt:  at,
		ReceivedAt:  at,
	}
	res, err := a.Ingest(ctx, ev)
	if err != nil || !res.Inserted {
		t.Fatalf("写入合成弹幕 %s 失败：%v", id, err)
	}
	if err := a.Room.Wait(ctx, threadID); err != nil {
		t.Fatal(err)
	}
	return res.Event
}

func TestLiveReplyRejectsPartialModelOutput(t *testing.T) {
	for _, tc := range []struct {
		name, text, reason, want string
		usesTools, atLimit       bool
	}{
		{name: "明确截断", text: "空过都死不掉，那你", reason: "length"},
		{name: "用满预算且结束原因缺失", text: "空过都死不掉，那你", atLimit: true},
		{name: "完整短句", text: "收到啦", reason: "stop", want: "收到啦", atLimit: true},
		{name: "超长保留完整句", text: "收到啦。" + strings.Repeat("再看看", 20), reason: "stop", want: "收到啦。"},
		{name: "超长没有断句边界", text: strings.Repeat("再看看", 20), reason: "stop", want: strings.Repeat("再看看", 13) + "…"},
		{name: "工具输出截断后重新组织", text: "刚才那个画面是", reason: "length", usesTools: true, want: "刚才的画面我还没看清。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			clock := newMutableClock(time.Now().UTC())
			spy := &spyChannelSender{}
			auto := true
			app, err := NewDemo(ctx, DemoOptions{
				SelfID: "1000", SelfName: "肥鱼", Now: clock.Now, ActionSender: spy, AutoApproveLive: &auto,
				Script: func(req reasoner.Request) (reasoner.Response, error) {
					if tc.usesTools && req.Purpose == "reply" {
						return reasoner.Response{Text: tc.want, FinishReason: "stop"}, nil
					}
					resp := reasoner.Response{Text: tc.text, FinishReason: tc.reason}
					if tc.atLimit {
						resp.CompletionTokens = req.MaxTokens
					}
					return resp, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close(ctx)
			question := "@肥鱼 在吗？"
			if tc.usesTools {
				question = "@肥鱼 刚才怎么了？"
			}
			ingestLiveDanmaku(t, ctx, app, "live:111", "live-reply-output", "2000", "甲", question, clock.Now())
			result, err := app.Tick(ctx)
			if err != nil || result.Opportunities != 1 {
				t.Fatalf("应该生成一个待处理机会：%+v，%v", result, err)
			}
			spy.mu.Lock()
			defer spy.mu.Unlock()
			if tc.want == "" {
				if len(spy.sent) != 0 {
					t.Fatalf("半句话不得发送：%+v", spy.sent)
				}
			} else if len(spy.sent) != 1 || spy.sent[0].Text != tc.want {
				t.Fatalf("发送结果应为 %q：%+v", tc.want, spy.sent)
			} else if reasons, _ := app.Metrics.NonDeliverySnapshot(); reasons["empty_reply"] != 0 {
				t.Fatalf("合法发送不应误记 empty_reply：%+v", reasons)
			}
		})
	}
}

func TestLiveRoomProactiveOffStopsQueuedReply(t *testing.T) {
	r, release, closeApp := newCompanionReplay(t)
	t.Cleanup(closeApp)
	r.chat(0, "gate", "a", replayGate, "fish", 1, "")
	r.tick(0, "占用 worker", false, 1)
	select {
	case <-r.entered:
	case <-r.ctx.Done():
		t.Fatal("点名请求未占用 worker")
	}
	r.observe(200, "vision", "桌上滚过一顶猫耳帽", "", "")
	r.adapterChat(400, "queued-a", "a", "猫耳帽好像要掉了")
	r.adapterChat(600, "queued-b", "b", "这顶猫耳帽真可爱")
	r.tick(800, "主动接话入队", false, 1)
	opps, err := r.app.Stores.Attention.ListOpportunities(r.ctx, attention.StatusClaimed, 10)
	if err != nil {
		t.Fatal(err)
	}
	var queuedID string
	for _, op := range opps {
		if op.Kind == attention.KindLiveRoom {
			queuedID = op.ID
			break
		}
	}
	if queuedID == "" || r.app.Workers.QueueDepth() != 1 {
		t.Fatal("主动接话尚未排队")
	}
	r.at(900)
	if enabled, err := r.app.SetLiveRoomProactive(r.ctx, false, "operator", "关闭待发主动接话"); err != nil || enabled {
		t.Fatalf("关闭主动接话失败：enabled=%v err=%v", enabled, err)
	}
	release()
	r.wait()
	saved, err := r.app.Stores.Attention.GetOpportunity(r.ctx, queuedID)
	if err != nil || saved.Status != attention.StatusExpired || saved.LastError != "live_room_proactive_disabled" ||
		r.modelCount(queuedID) != 0 || r.sender.Stats().Attempts != 0 {
		t.Fatalf("关闭后排队主动接话应直接过期：status=%s reason=%s attempts=%d err=%v",
			saved.Status, saved.LastError, r.sender.Stats().Attempts, err)
	}
}

func TestLiveRoomProactiveReenableChecksOriginalOpportunityAtSend(t *testing.T) {
	r, _, closeApp := newCompanionReplay(t)
	t.Cleanup(closeApp)
	r.app.Room.SetLiveRoomProactive(false)
	r.at(500)
	r.app.Room.SetLiveRoomProactive(true)
	var ref atomic.Pointer[room.Manager]
	ref.Store(r.app.Room)
	check := makeLiveProactiveActionCheck(&ref)
	r.at(700)
	act := action.Action{
		Proposal:  action.Proposal{Channel: event.ChannelLive, ThreadID: "live:24680"},
		CreatedAt: r.clock.Now(),
	}
	encode := func(at time.Time) json.RawMessage {
		t.Helper()
		data, err := json.Marshal(action.LiveRoomReplyMetadata{OpportunityCreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		return json.RawMessage(data)
	}
	for _, metadata := range []json.RawMessage{nil, encode(r.start.Add(400 * time.Millisecond))} {
		act.Metadata = metadata
		var blocked *action.Error
		if err := check(act); !errors.As(err, &blocked) || blocked.Code != "live_room_proactive_backlog_before_enable" {
			t.Fatalf("重开后应拦截来源时间缺失或早于开启的主动接话：%v", err)
		}
	}
	act.Metadata = encode(r.start.Add(600 * time.Millisecond))
	if err := check(act); err != nil {
		t.Fatalf("重开后的新主动接话应允许发送：%v", err)
	}
	r.app.Room.SetLiveRoomProactive(false)
	act.Metadata = nil
	act.AddresseeID = "viewer"
	act.ReplyToEventID = "named-message"
	if err := check(act); err != nil {
		t.Fatalf("主动接话关闭后仍应允许点名回复：%v", err)
	}
}

// TestLiveRoomProactiveDefaultOffPreservesDirectAndRoomOnlyDMBlock 验证：
// 1. 直播主动接话默认关闭；即使有新鲜画面+两位不同观众同题弹幕，也保持沉默；
// 2. 点名回复不受影响，照常回复；
// 3. 房间专用入口开启直播主动接话时，私信通道仍被锁定禁用。
func TestLiveRoomProactiveDefaultOffPreservesDirectAndRoomOnlyDMBlock(t *testing.T) {
	ctx := context.Background()
	clk := newTestClock(time.Date(2026, 11, 29, 17, 0, 0, 0, time.UTC))
	const threadID = "live:100001"

	spy := &spyChannelSender{}
	autoTrue := true
	a, err := NewDemo(ctx, DemoOptions{
		SelfID:          "1000",
		SelfName:        "肥鱼",
		Now:             clk.Now,
		ActionSender:    spy,
		AutoApproveLive: &autoTrue,
		LiveDirectOnly:  true,
		// LiveRoomProactive 保持默认 false
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			return reasoner.Response{Text: "收到点名啦！"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	if a.LiveRoomProactive() {
		t.Fatal("直播主动接话开关默认必须为 false")
	}

	// 新鲜画面 + 两位不同观众同题弹幕：开关关闭时必须保持安静。
	now := clk.Now()
	if err := a.Stores.Perception.SaveObservation(ctx, perception.Observation{
		ID: "obs-default-off", ThreadID: threadID, Start: now.Add(-3 * time.Second), End: now.Add(-time.Second),
		Modality: perception.ModalityVideo, Scope: event.ScopeRoom, Summary: "桌上滚过一顶猫耳帽",
	}); err != nil {
		t.Fatal(err)
	}
	ingestLiveDanmaku(t, ctx, a, threadID, "off-a", "u1", "甲", "猫耳帽好像要掉了", now)
	ingestLiveDanmaku(t, ctx, a, threadID, "off-b", "u2", "乙", "这顶猫耳帽真可爱", now)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy.countByChannel(event.ChannelLive) != 0 {
		t.Fatalf("开关默认关闭时不应主动接话，实际发送 %d 条", spy.countByChannel(event.ChannelLive))
	}

	// 点名回复依然正常触发。
	ingestLiveDanmaku(t, ctx, a, threadID, "off-direct", "u3", "丙", "@肥鱼 你还在吗？", clk.Advance(time.Second))
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy.countByChannel(event.ChannelLive) != 1 {
		t.Fatalf("默认关闭主动接话时，点名仍应正常回复 1 条，实际 %d", spy.countByChannel(event.ChannelLive))
	}

	// 房间专用入口即使开启直播主动接话，私信通道仍被锁定禁用。
	cfg := configv2.Default()
	cfg.Attention.LiveDirectOnly = true
	cfg.Attention.LiveRoomProactive = true
	cfg.Channels.Live.Enabled = true
	cfg.Channels.Live.RoomID = "100001"
	cfg.Channels.DM.Enabled = false
	liveCh := newControllableChannel(event.ChannelLive)
	ctrl, err := newChannelModeController(ctx, cfg, []channel.Channel{liveCh}, inmem.New().ChannelModes, clk.Now, false)
	if err != nil {
		t.Fatal(err)
	}
	if ctrl.modeOf(event.ChannelDM) != channel.ModeOff {
		t.Fatalf("开启直播主动接话后，房间专用入口私信仍必须为 off，实际 %s", ctrl.modeOf(event.ChannelDM))
	}
	if _, _, err := ctrl.set(ctx, event.ChannelDM, channel.ModeAutoReply, "operator", "尝试开启私信"); !errors.Is(err, channel.ErrModeLocked) {
		t.Fatalf("房间专用入口仍应拒绝启用私信，实际 %v", err)
	}
}

// TestLiveRoomProactiveFourCoreScenarios 用合成输入和假发送器验收四件事：
// 1. 普通闲聊保持安静，但照常留在场景上下文中；
// 2. 点名正常回复，且上下文能看到先前的普通闲聊；
// 3. 开启独立开关后，同房间新鲜画面 + 两位不同观众同题弹幕主动接一句，且同一话题只接一次（含更多观众接茬、新画面重复及重启后）；
// 4. 过期话题（超过证据窗口或排队超时）自动放弃，不发弹幕也不重开。
func TestLiveRoomProactiveFourCoreScenarios(t *testing.T) {
	ctx := context.Background()
	clk := newTestClock(time.Date(2026, 11, 29, 17, 10, 0, 0, time.UTC))
	const threadID = "live:100001"

	shared := inmem.New()
	spy := &spyChannelSender{}
	var mu sync.Mutex
	var prompts []reasoner.Request
	script := func(req reasoner.Request) (reasoner.Response, error) {
		mu.Lock()
		prompts = append(prompts, req)
		mu.Unlock()
		if strings.Contains(req.User, "给房间里的人接一句") {
			return reasoner.Response{Text: "这顶猫耳帽差点自己跑路啦！"}, nil
		}
		return reasoner.Response{Text: "刚才大家在聊晚饭吃牛肉面呢。"}, nil
	}

	autoTrue := true
	a, err := NewDemo(ctx, DemoOptions{
		SelfID:            "1000",
		SelfName:          "肥鱼",
		Now:               clk.Now,
		Backend:           shared,
		ActionSender:      spy,
		AutoApproveLive:   &autoTrue,
		LiveDirectOnly:    true,
		LiveRoomProactive: true,
		Script:            script,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	if !a.LiveRoomProactive() {
		t.Fatal("显式开启后 LiveRoomProactive 应为 true")
	}

	// ---- 场景 1：普通闲聊保持安静，但留在场景上下文里 ----
	t1 := clk.Now()
	ingestLiveDanmaku(t, ctx, a, threadID, "chat-1", "v1", "观众一", "今晚吃的牛肉面好香", t1)
	ingestLiveDanmaku(t, ctx, a, threadID, "chat-2", "v2", "观众二", "外头风好大呀", t1.Add(time.Second))
	ingestLiveDanmaku(t, ctx, a, threadID, "chat-3", "v3", "观众三", "主播喝水了吗？", t1.Add(2*time.Second))
	clk.Advance(2 * time.Second)
	if tick, err := a.Tick(ctx); err != nil || tick.Opportunities != 0 {
		t.Fatalf("普通闲聊应保持安静，实际 tick=%+v err=%v", tick, err)
	}
	if spy.countByChannel(event.ChannelLive) != 0 {
		t.Fatalf("普通闲聊不应触发任何发送，实际 %d", spy.countByChannel(event.ChannelLive))
	}
	sc, err := a.Room.Snapshot(ctx, threadID)
	if err != nil || len(sc.Recent) < 3 {
		t.Fatalf("普通闲聊必须保留在房间上下文中，recent=%d err=%v", len(sc.Recent), err)
	}

	// ---- 场景 2：点名正常回复，且模型输入能看到先前的普通闲聊上下文 ----
	t2 := clk.Advance(2 * time.Second)
	ingestLiveDanmaku(t, ctx, a, threadID, "direct-1", "v4", "观众四", "@肥鱼 大家刚才聊啥呢？", t2)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy.countByChannel(event.ChannelLive) != 1 {
		t.Fatalf("点名应正常回复 1 条，实际 %d", spy.countByChannel(event.ChannelLive))
	}
	liveActs := spy.listByChannel(event.ChannelLive)
	if liveActs[0].AddresseeID != "v4" || liveActs[0].ReplyToEventID != "direct-1" {
		t.Fatalf("点名回复目标不符：%+v", liveActs[0])
	}
	mu.Lock()
	directPrompt := prompts[len(prompts)-1].User
	mu.Unlock()
	if !strings.Contains(directPrompt, "今晚吃的牛肉面好香") {
		t.Fatalf("点名回复的上下文应包含之前的普通闲聊，实际 prompt=%s", directPrompt)
	}

	// ---- 场景 3：同一房间新鲜画面 + 两位不同观众同题弹幕主动接一句，且同一话题只接一次 ----
	t3 := clk.Advance(5 * time.Second)
	if err := a.Stores.Perception.SaveObservation(ctx, perception.Observation{
		ID: "obs-hat-1", ThreadID: threadID, Start: t3.Add(-3 * time.Second), End: t3.Add(-time.Second),
		Modality: perception.ModalityVideo, Scope: event.ScopeRoom, Summary: "桌上滚过一顶猫耳帽",
	}); err != nil {
		t.Fatal(err)
	}
	ingestLiveDanmaku(t, ctx, a, threadID, "hat-a", "v10", "甲", "猫耳帽好像要掉了", t3)
	ingestLiveDanmaku(t, ctx, a, threadID, "hat-b", "v11", "乙", "这顶猫耳帽真可爱", t3.Add(500*time.Millisecond))
	clk.Advance(time.Second)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy.countByChannel(event.ChannelLive) != 2 {
		t.Fatalf("新鲜画面+两位不同观众同题弹幕应主动接 1 句（累计 2 条），实际 %d", spy.countByChannel(event.ChannelLive))
	}
	proAct := spy.listByChannel(event.ChannelLive)[1]
	if proAct.AddresseeID != "" || proAct.ReplyToEventID != "" {
		t.Fatalf("房间主动接话动作应面向房间而非单人回复：%+v", proAct)
	}

	// 同一话题后续再来两位新观众 + 新画面继续出现「猫耳帽」：冷却期内不得再接第二句！
	t3More := clk.Advance(3 * time.Second)
	if err := a.Stores.Perception.SaveObservation(ctx, perception.Observation{
		ID: "obs-hat-2", ThreadID: threadID, Start: t3More.Add(-2 * time.Second), End: t3More.Add(-500 * time.Millisecond),
		Modality: perception.ModalityVideo, Scope: event.ScopeRoom, Summary: "桌上的猫耳帽还在晃",
	}); err != nil {
		t.Fatal(err)
	}
	ingestLiveDanmaku(t, ctx, a, threadID, "hat-c", "v12", "丙", "猫耳帽太萌了", t3More)
	ingestLiveDanmaku(t, ctx, a, threadID, "hat-d", "v13", "丁", "我也想要猫耳帽", t3More.Add(500*time.Millisecond))
	clk.Advance(time.Second)
	if tick, err := a.Tick(ctx); err != nil || tick.Opportunities != 0 || spy.countByChannel(event.ChannelLive) != 2 {
		t.Fatalf("同一话题「猫耳帽」只应接一次，实际 tick=%+v sent=%d err=%v", tick, spy.countByChannel(event.ChannelLive), err)
	}

	// 同存储重启后在冷却期内再来两位观众提「猫耳帽」，仍只接一次（不重复接话）。
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	a2, err := NewDemo(ctx, DemoOptions{
		SelfID:            "1000",
		SelfName:          "肥鱼",
		Now:               clk.Now,
		Backend:           shared,
		ActionSender:      spy,
		AutoApproveLive:   &autoTrue,
		LiveDirectOnly:    true,
		LiveRoomProactive: true,
		Script:            script,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Close(ctx)
	if err := a2.Room.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	t3Restart := clk.Advance(3 * time.Second)
	ingestLiveDanmaku(t, ctx, a2, threadID, "hat-e", "v14", "戊", "猫耳帽还在桌上", t3Restart)
	ingestLiveDanmaku(t, ctx, a2, threadID, "hat-f", "v15", "己", "快看猫耳帽", t3Restart.Add(500*time.Millisecond))
	clk.Advance(time.Second)
	if tick, err := a2.Tick(ctx); err != nil || tick.Opportunities != 0 || spy.countByChannel(event.ChannelLive) != 2 {
		t.Fatalf("重启后同一话题在冷却期内也不得重复接话：tick=%+v sent=%d err=%v", tick, spy.countByChannel(event.ChannelLive), err)
	}

	// ---- 场景 4：过期话题放弃（A: 超过 12s 证据窗口；B: 已排队但超过 2s 截止时间） ----
	// 4A：画面与弹幕均超过 12s 证据窗口 -> 不生成机会，不发弹幕。
	t4 := clk.Advance(20 * time.Second)
	staleTime := t4.Add(-attention.LiveEvidenceWindow - 3*time.Second)
	if err := a2.Stores.Perception.SaveObservation(ctx, perception.Observation{
		ID: "obs-stale-balloon", ThreadID: threadID, Start: staleTime.Add(-2 * time.Second), End: staleTime,
		Modality: perception.ModalityVideo, Scope: event.ScopeRoom, Summary: "背后飘过一只红气球",
	}); err != nil {
		t.Fatal(err)
	}
	ingestLiveDanmaku(t, ctx, a2, threadID, "stale-a", "v20", "庚", "红气球飘走了", staleTime)
	ingestLiveDanmaku(t, ctx, a2, threadID, "stale-b", "v21", "辛", "那只红气球真大", staleTime.Add(time.Second))
	if tick, err := a2.Tick(ctx); err != nil || tick.Opportunities != 0 || spy.countByChannel(event.ChannelLive) != 2 {
		t.Fatalf("超过证据窗口的过期话题必须放弃：tick=%+v sent=%d err=%v", tick, spy.countByChannel(event.ChannelLive), err)
	}

	// 4B：已入队的房间机会超过 FastDeadline（2s）-> 直接标记 expired 放弃，零模型调用，零发送，后续 tick 不重开。
	t4b := clk.Advance(5 * time.Second)
	if err := a2.Stores.Perception.SaveObservation(ctx, perception.Observation{
		ID: "obs-exp-boxcat", ThreadID: threadID, Start: t4b.Add(-2 * time.Second), End: t4b.Add(-time.Second),
		Modality: perception.ModalityVideo, Scope: event.ScopeRoom, Summary: "角落钻出一只纸箱猫",
	}); err != nil {
		t.Fatal(err)
	}
	evExpA := ingestLiveDanmaku(t, ctx, a2, threadID, "exp-a", "v22", "壬", "纸箱猫好搞笑", t4b)
	evExpB := ingestLiveDanmaku(t, ctx, a2, threadID, "exp-b", "v23", "癸", "快看那只纸箱猫", t4b.Add(200*time.Millisecond))
	expiredOpp := attention.Opportunity{
		ID: "opp-room-expired-boxcat", ThreadID: threadID, Channel: event.ChannelLive,
		Kind: attention.KindLiveRoom, ObservationID: "obs-exp-boxcat", Topic: "纸箱猫",
		Status: attention.StatusOpen, Mode: action.ModeFast,
		EventIDs: []string{evExpA.ID, evExpB.ID},
		Triggers: []attention.Trigger{
			{EventID: evExpA.ID, Text: evExpA.Text, ActorID: evExpA.ActorID, ActorName: evExpA.ActorName, OccurredAt: evExpA.OccurredAt},
			{EventID: evExpB.ID, Text: evExpB.Text, ActorID: evExpB.ActorID, ActorName: evExpB.ActorName, OccurredAt: evExpB.OccurredAt},
		},
		Reason:    "近期视觉与两位观众弹幕同含「纸箱猫」",
		Deadline:  t4b.Add(2 * time.Second),
		CreatedAt: t4b, UpdatedAt: t4b,
	}
	if err := a2.Stores.Attention.SaveOpportunity(ctx, expiredOpp); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	promptsBeforeExpire := len(prompts)
	mu.Unlock()
	// 推进时钟超过 2s 截止时间，再评估：必须直接过期放弃且不重开。
	clk.Advance(3 * time.Second)
	if tick, err := a2.Tick(ctx); err != nil || tick.Opportunities != 0 {
		t.Fatalf("已超截止时间的房间机会应直接放弃，实际 tick=%+v err=%v", tick, err)
	}
	savedExp, err := a2.Stores.Attention.GetOpportunity(ctx, expiredOpp.ID)
	if err != nil || savedExp.Status != attention.StatusExpired || savedExp.LastError != attention.ExpiredBeforeContext {
		t.Fatalf("过期房间机会应标记 expired/%s，实际 %+v err=%v", attention.ExpiredBeforeContext, savedExp, err)
	}
	mu.Lock()
	promptsAfterExpire := len(prompts)
	mu.Unlock()
	if promptsAfterExpire != promptsBeforeExpire || spy.countByChannel(event.ChannelLive) != 2 {
		t.Fatalf("过期话题放弃不得调模型或发弹幕：prompts=%d->%d sent=%d",
			promptsBeforeExpire, promptsAfterExpire, spy.countByChannel(event.ChannelLive))
	}
	// 再跑一轮 tick：即使画面与弹幕仍在 12s 内，已过期放弃的话题也不得重开。
	clk.Advance(time.Second)
	if tick, err := a2.Tick(ctx); err != nil || tick.Opportunities != 0 || spy.countByChannel(event.ChannelLive) != 2 {
		t.Fatalf("已过期放弃的话题不得再次重开：tick=%+v sent=%d err=%v", tick, spy.countByChannel(event.ChannelLive), err)
	}
}
