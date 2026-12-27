package app

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

// TestV4M46SimulatedTimeRhythmIntervalPrivacyAndWording 模拟时间端到端回归：
// 1. App.NewDemo 虚拟时钟传入 UTC+8（内部转为 UTC），16:00 显示下午 16:00，21:00 显示晚上 21:00；
// 2. 同一 App 跨 14h 后再次收到消息（即使 Ingest 已登记当前事件），模型仍可靠看到同作用域上次互动间隔；
// 3. 绝不向公开场景泄漏私聊间隔，绝不跨人串用间隔；
// 4. 对话提示中清理“账本”等工程措辞。
func TestV4M46SimulatedTimeRhythmIntervalPrivacyAndWording(t *testing.T) {
	ctx := t.Context()
	locUTC8 := time.FixedZone("Asia/Shanghai", 8*3600)

	var mu sync.Mutex
	cur := time.Date(2026, 12, 27, 7, 0, 0, 0, locUTC8)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	setNow := func(ts time.Time) {
		mu.Lock()
		cur = ts
		mu.Unlock()
	}

	var prompts []string
	const selfID = "90001"
	sender := dryrun.NewWithClock(nowFn)
	demo, err := NewDemo(ctx, DemoOptions{
		SelfID:             selfID,
		SelfName:           "肥鱼",
		Now:                nowFn,
		Sender:             sender,
		AutoApproveDM:      true,
		AutoApproveComment: true,
		SelfPerception: &configv2.SelfPerception{
			Enabled:                   true,
			TimeZone:                  "Asia/Shanghai",
			HeartbeatSeconds:          60,
			RestartMinDowntimeSeconds: 300,
			ChannelDebounceSeconds:    30,
			ChannelSustainedSeconds:   60,
			RoutingWindowSeconds:      300,
			RoutingSustainedSeconds:   120,
		},
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			prompts = append(prompts, req.System+"\n"+req.User)
			return reasoner.Response{Text: "嗯，收到啦。"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewDemo 失败: %v", err)
	}
	defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()

	ingestAndTick := func(e event.Event) string {
		t.Helper()
		ts := nowFn()
		if e.OccurredAt.IsZero() {
			e.OccurredAt = ts
		}
		if e.ReceivedAt.IsZero() {
			e.ReceivedAt = ts
		}
		if _, err := demo.Ingest(ctx, e); err != nil {
			t.Fatalf("Ingest(%s) 失败: %v", e.ID, err)
		}
		if err := demo.Room.Wait(ctx, e.ThreadID); err != nil {
			t.Fatalf("Room.Wait(%s) 失败: %v", e.ThreadID, err)
		}
		before := len(prompts)
		if _, err := demo.Tick(ctx); err != nil {
			t.Fatalf("Tick(%s) 失败: %v", e.ID, err)
		}
		if len(prompts) <= before {
			t.Fatalf("事件 %s 未触发模型推理", e.ID)
		}
		return prompts[len(prompts)-1]
	}

	// 1. 07:00 UTC+8：用户 A 在私聊发第一条消息
	dmA1 := event.MarkDMInboundEligible(event.Event{
		ID: "dm:" + selfID + ":91001:101", ThreadID: "dm:" + selfID + ":91001",
		ActorID: "91001", ActorName: "阿木", Text: "早安肥鱼",
		OccurredAt: nowFn(), ReceivedAt: nowFn(),
	}, selfID, "91001", "101")
	_ = ingestAndTick(dmA1)

	// 2. 推进至 16:00 UTC+8：公屏用户 C 首次发言 -> 必须看到 下午 16:00（绝非 中午 或 08:00），且绝不泄漏私聊 A 的间隔
	setNow(time.Date(2026, 12, 27, 16, 0, 0, 0, locUTC8))
	p16Live := ingestAndTick(event.Event{
		ID: "live-c-1", DedupeKey: "live-c-1", Channel: event.ChannelLive, ThreadID: "live:room:900",
		ActorID: "user-c", ActorName: "路人甲", AddresseeID: selfID,
		Kind: event.KindMessage, Scope: event.ScopeRoom, Text: "肥鱼下午好呀", Salience: 1,
	})
	if !strings.Contains(p16Live, "2026-12-27 下午 16:00") {
		t.Fatalf("16:00 UTC+8 应渲染 2026-12-27 下午 16:00，实际:\n%s", p16Live)
	}
	if strings.Contains(p16Live, "2026-12-27 中午") || strings.Contains(p16Live, "12-27 08:00:00") {
		t.Fatalf("16:00 UTC+8 不得误判为中午或渲染 UTC 08:00:\n%s", p16Live)
	}
	if strings.Contains(p16Live, "9 小时") || strings.Contains(p16Live, "私聊") {
		t.Fatalf("公开房间首次发言绝不可泄漏用户 A 私聊互动间隔:\n%s", p16Live)
	}

	// 3. 推进至 21:00 UTC+8（距 07:00 恰好 14 小时，距 16:00 恰好 5 小时）：
	//    - 用户 A 回到私聊发消息 -> 必须看到 晚上 21:00 且明确包含 14 小时同作用域上次互动间隔
	//    - 用户 B 在 21:00 首次私聊 -> 绝不可串用用户 A 的 14 小时互动间隔
	//    - 用户 D 在 21:00 于公开房间首次发言 -> 绝不可声称“和对方同场互动 5 小时”，更不得泄漏私聊 14 小时
	setNow(time.Date(2026, 12, 27, 21, 0, 0, 0, locUTC8))
	dmA2 := event.MarkDMInboundEligible(event.Event{
		ID: "dm:" + selfID + ":91001:102", ThreadID: "dm:" + selfID + ":91001",
		ActorID: "91001", ActorName: "阿木", Text: "我又回来啦，隔了多久呀？",
		OccurredAt: nowFn(), ReceivedAt: nowFn(),
	}, selfID, "91001", "102")
	p21DMA := ingestAndTick(dmA2)
	if !strings.Contains(p21DMA, "2026-12-27 晚上 21:00") {
		t.Fatalf("21:00 UTC+8 应渲染 2026-12-27 晚上 21:00，实际:\n%s", p21DMA)
	}
	if strings.Contains(p21DMA, "2026-12-27 傍晚") || strings.Contains(p21DMA, "12-27 13:00:00") {
		t.Fatalf("21:00 UTC+8 不得误判为傍晚或渲染 UTC 13:00:\n%s", p21DMA)
	}
	if !strings.Contains(p21DMA, "距上次私聊互动约 14 小时") {
		t.Fatalf("跨 14h 同 App 同私聊作用域应向模型提供可靠的 14 小时上次互动间隔:\n%s", p21DMA)
	}

	dmB1 := event.MarkDMInboundEligible(event.Event{
		ID: "dm:" + selfID + ":91002:201", ThreadID: "dm:" + selfID + ":91002",
		ActorID: "91002", ActorName: "阿乙", Text: "你好肥鱼",
		OccurredAt: nowFn(), ReceivedAt: nowFn(),
	}, selfID, "91002", "201")
	p21DMB := ingestAndTick(dmB1)
	if strings.Contains(p21DMB, "14 小时") {
		t.Fatalf("用户 B 首次私聊绝不可泄漏用户 A 的 14 小时互动间隔:\n%s", p21DMB)
	}

	p21LiveD := ingestAndTick(event.Event{
		ID: "live-d-1", DedupeKey: "live-d-1", Channel: event.ChannelLive, ThreadID: "live:room:900",
		ActorID: "user-d", ActorName: "路人丁", AddresseeID: selfID,
		Kind: event.KindMessage, Scope: event.ScopeRoom, Text: "肥鱼晚上好呀", Salience: 1,
	})
	if strings.Contains(p21LiveD, "14 小时") || strings.Contains(p21LiveD, "和对方同场互动") {
		t.Fatalf("公屏新用户 D 不得串用他人同场互动或私聊 14 小时:\n%s", p21LiveD)
	}

	// 4. 清理对话提示中的“账本”等工程措辞
	for idx, p := range prompts {
		for _, bad := range []string{"账本", "已验证回执", "## temporal"} {
			if strings.Contains(p, bad) {
				t.Fatalf("第 %d 轮对话提示仍残留工程措辞 %q:\n%s", idx+1, bad, p)
			}
		}
	}
}
