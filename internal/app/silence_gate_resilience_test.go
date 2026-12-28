package app

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

// TestSilenceGateAsyncBoundedEnqueueDoesNotBlockIngest (F1 回归):
// 证明影子入队在下游存储完全阻塞时，App.Ingest 仍立即返回（绝不阻塞 V2 热路径），
// 队列满时按有界策略丢弃并记指标，关闭时受 ctx 优雅退出无 goroutine 泄漏。
func TestSilenceGateAsyncBoundedEnqueueDoesNotBlockIngest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		entered  = make(chan struct{}, 1)
		canceled = make(chan struct{}, 1)
	)
	demo, err := NewDemo(ctx, DemoOptions{
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		SilenceGate: &configv2.SilenceGate{
			Enabled:    true,
			ShadowMode: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()

	demo.silenceQueueCap = 2
	demo.silenceEnqueueOverride = func(enqCtx context.Context, _ string, _ event.Event) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-enqCtx.Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
		return enqCtx.Err()
	}

	runErr := make(chan error, 1)
	go func() { runErr <- demo.Run(ctx, 25*time.Millisecond) }()
	select {
	case <-demo.Started():
	case err := <-runErr:
		t.Fatalf("App.Run 提前退出: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("等待 App.Started 超时")
	}

	now := time.Now().UTC()
	// 连续投递 8 条事件（远超容量 2）：首条被消费者取出并阻塞在假入队器，后续填满队列后立刻丢弃，但 Ingest 绝不阻塞
	start := time.Now()
	for i := range 8 {
		if _, err := demo.Ingest(ctx, event.Event{
			ID: "evt-f1-block-" + string(rune('a'+i)), ThreadID: "live:room:77665",
			Channel: event.ChannelLive, Scope: event.ScopeRoom,
			ActorID: "熬夜煮泡面阿杰", ActorName: "熬夜煮泡面阿杰",
			Kind: event.KindMessage, Text: "测试非阻塞入队",
			OccurredAt: now.Add(time.Duration(i) * time.Millisecond),
		}); err != nil {
			t.Fatalf("Ingest 第 %d 条失败: %v", i, err)
		}
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("F1 违约：阻塞型影子入队器拖慢了 App.Ingest 热路径，耗时=%v", elapsed)
	}

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("后台入队消费者未消费首条事件")
	}
	if dropped := demo.Metrics.Snapshot().Dropped; dropped == 0 {
		t.Fatalf("队列满丢弃时应记录可观测丢弃指标，实际 Dropped=%d", dropped)
	}

	// 取消 ctx 后，阻塞中的消费者必须优雅退出且无泄漏
	cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后阻塞型入队器未收到取消信号")
	}
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("App.Run 退出报错: %v", err)
	}
}

type transientSceneRead struct {
	scene.Store
	failed atomic.Bool
}

func (s *transientSceneRead) Load(ctx context.Context, id string) (scene.Scene, error) {
	if id == "live:room:failure" && !s.failed.Swap(true) {
		return scene.Scene{}, errors.New("模拟快照瞬断")
	}
	return s.Store.Load(ctx, id)
}

// TestSilenceGateRecoversAfterTransientError (F2 回归):
// 注入一次可恢复快照读取失败导致 Gate.Run 返回错误后，startSilenceGate 须按 ctx 退避重启，
// 后续事件仍可被沉默门控正常消费并写入审计记录，绝不永久停摆。
func TestSilenceGateRecoversAfterTransientError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	demo, err := NewDemo(ctx, DemoOptions{
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		SilenceGate: &configv2.SilenceGate{
			Enabled:    true,
			ShadowMode: true,
		},
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "gate_fast" {
				return reasoner.Response{Text: `{"action":"SILENT","proposition":"","silence_reason":"casual_chat","utility_score":0.1}`}, nil
			}
			return reasoner.Response{Text: "我在听呢！"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()
	scenes := &transientSceneRead{Store: demo.Stores.Scenes}
	demo.Stores.Scenes = scenes
	demo.silenceRetryBase = 20 * time.Millisecond

	runErr := make(chan error, 1)
	go func() { runErr <- demo.Run(ctx, 25*time.Millisecond) }()
	select {
	case <-demo.Started():
	case err := <-runErr:
		t.Fatalf("App.Run 提前退出: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("等待 App.Started 超时")
	}

	now := time.Now().UTC()
	// 只向门控队列注入故障事件，避免并发叙事读取抢先消耗单次故障。
	if err := demo.Stores.Experiences.(*inmem.ShadowStore).Enqueue(ctx, "peer", event.Event{
		ID: "evt-f2-live-fail", ThreadID: "live:room:failure", Channel: event.ChannelLive, Scope: event.ScopeRoom,
		ActorID: "peer", Kind: event.KindMessage, Text: "今晚聊什么",
		OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// 等待首次瞬断错误被注入
	waitFor(t, 6*time.Second, func() bool {
		return scenes.failed.Load() && demo.Metrics.Snapshot().ActionsFailed > 0
	})

	// 2. 退避重启后，继续投递普通直播弹幕，验证门控循环未永久停摆且完整落审计
	if _, err := demo.Ingest(ctx, event.Event{
		ID: "evt-f2-after-recover", ThreadID: "live:room:77665",
		Channel: event.ChannelLive, Scope: event.ScopeRoom,
		ActorID: "晚风吹过南岸", ActorName: "晚风吹过南岸",
		Kind: event.KindMessage, Text: "今晚风真大呀",
		OccurredAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 5*time.Second, func() bool {
		for _, rec := range demo.SilenceAuditRecords() {
			if rec.ID == "evt-f2-after-recover" && rec.Shadow && rec.Action == "stay_silent" {
				return true
			}
		}
		return false
	})

	cancel()
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("App.Run 退出报错: %v", err)
	}
}

// TestReadSilenceSnapshotPeerResolved (F3 回归):
// 经过真实 App.readSilenceSnapshot 与 Gate.Evaluate 做正反对照：
// 1. 他人明确 ReplyTo 回答或紧随实质性同题回答 -> PeerResolved=true，命中 peer_resolved 且 Fast/Strong 均 0 调用；
// 2. 他人纯刷屏感叹或无关主题插话 -> PeerResolved=false。
func TestReadSilenceSnapshotPeerResolved(t *testing.T) {
	ctx := t.Context()
	demo, err := NewDemo(ctx, DemoOptions{SelfID: "fish-self", SelfName: "魔鱼"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()

	past := time.Now().UTC().Add(-time.Minute)

	// 正例 A：明确 ReplyTo 回复
	q1, err := demo.Ingest(ctx, event.Event{
		ID: "evt-f3-q1", ThreadID: "qq:group:周末骑行小队", Channel: event.ChannelQQ,
		Scope: event.ScopeRoom, ActorID: "雨天不带伞小林", ActorName: "雨天不带伞小林",
		Kind: event.KindMessage, Text: "周六骑行集合地点是在东门吗？",
		OccurredAt: past, ReceivedAt: past,
	})
	shadowCheck(t, err)
	_, err = demo.Ingest(ctx, event.Event{
		ID: "evt-f3-a1", ThreadID: "qq:group:周末骑行小队", Channel: event.ChannelQQ,
		Scope: event.ScopeRoom, ActorID: "图书馆占座老陈", ActorName: "图书馆占座老陈",
		ReplyTo: q1.Event.ID, Kind: event.KindMessage, Text: "在东门集合，八点半准时发车",
		OccurredAt: past.Add(3 * time.Second), ReceivedAt: past.Add(3 * time.Second),
	})
	shadowCheck(t, err)
	shadowCheck(t, demo.Room.Wait(ctx, "qq:group:周末骑行小队"))

	fast := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{Text: `{"action":"SPEAK","proposition":"在东门","utility_score":0.9}`}, nil
	}}
	strong := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{Text: "在东门集合哦"}, nil
	}}
	audit := newInmemSilenceAudit()
	gate, err := gatesilence.New(gatesilence.Options{
		Fast: fast, Strong: strong, Store: inmem.NewCooldowns(), Audit: audit,
		Read: demo.readSilenceSnapshot, Active: false,
	})
	shadowCheck(t, err)

	q1Ev := q1.Event
	q1Ev.ReceivedAt = past
	outA, err := gate.Evaluate(ctx, event.Delivery{Owner: q1Ev.ActorID, Event: q1Ev})
	shadowCheck(t, err)
	if outA.Action != "stay_silent" || outA.Reason != "peer_resolved" {
		t.Fatalf("F3 正例A(ReplyTo) 应命中 peer_resolved，实际: %+v", outA)
	}
	if len(fast.calls) != 0 || len(strong.calls) != 0 {
		t.Fatalf("F3 正例A 命中 peer_resolved 时 Fast/Strong 均应为 0 调用，实际 fast=%d strong=%d", len(fast.calls), len(strong.calls))
	}

	// 正例 B：无 ReplyTo 但紧随同题实质性回答
	q2, err := demo.Ingest(ctx, event.Event{
		ID: "evt-f3-q2", ThreadID: "live:room:星河夜航", Channel: event.ChannelLive,
		Scope: event.ScopeRoom, ActorID: "烤冷面加俩蛋", ActorName: "烤冷面加俩蛋",
		Kind: event.KindMessage, Text: "这首歌叫什么名字呀？",
		OccurredAt: past, ReceivedAt: past,
	})
	shadowCheck(t, err)
	_, err = demo.Ingest(ctx, event.Event{
		ID: "evt-f3-a2", ThreadID: "live:room:星河夜航", Channel: event.ChannelLive,
		Scope: event.ScopeRoom, ActorID: "晚风吹过南岸", ActorName: "晚风吹过南岸",
		Kind: event.KindMessage, Text: "这首歌叫星茶会",
		OccurredAt: past.Add(2 * time.Second), ReceivedAt: past.Add(2 * time.Second),
	})
	shadowCheck(t, err)
	shadowCheck(t, demo.Room.Wait(ctx, "live:room:星河夜航"))

	q2Ev := q2.Event
	q2Ev.ReceivedAt = past
	outB, err := gate.Evaluate(ctx, event.Delivery{Owner: q2Ev.ActorID, Event: q2Ev})
	shadowCheck(t, err)
	if outB.Action != "stay_silent" || outB.Reason != "peer_resolved" || len(fast.calls) != 0 || len(strong.calls) != 0 {
		t.Fatalf("F3 正例B(紧随同题回答) 应命中 peer_resolved 且 0 模型调用，实际 out=%+v fast=%d strong=%d", outB, len(fast.calls), len(strong.calls))
	}

	// 反例：刷屏感叹 + 无关主题插话 + 仅共享时间停用词("今晚") + 明确回复其他事件(ReplyTo != trigger.ID) -> PeerResolved 必须为 false
	q3, err := demo.Ingest(ctx, event.Event{
		ID: "evt-f3-q3", ThreadID: "qq:group:夜宵探店分队", Channel: event.ChannelQQ,
		Scope: event.ScopeRoom, ActorID: "海盐芝士泡芙", ActorName: "海盐芝士泡芙",
		Kind: event.KindMessage, Text: "西门那家烤冷面今晚开到几点呀？",
		OccurredAt: past, ReceivedAt: past,
	})
	shadowCheck(t, err)
	negEvents := []event.Event{
		{
			ID: "evt-f3-noise-a", ThreadID: "qq:group:夜宵探店分队", Channel: event.ChannelQQ,
			Scope: event.ScopeRoom, ActorID: "路过吃瓜阿明", ActorName: "路过吃瓜阿明",
			Kind: event.KindMessage, Text: "666666",
			OccurredAt: past.Add(1 * time.Second), ReceivedAt: past.Add(1 * time.Second),
		},
		{
			ID: "evt-f3-noise-b", ThreadID: "qq:group:夜宵探店分队", Channel: event.ChannelQQ,
			Scope: event.ScopeRoom, ActorID: "路过吃瓜阿明", ActorName: "路过吃瓜阿明",
			Kind: event.KindMessage, Text: "今晚我要加班，估计赶不上末班车了",
			OccurredAt: past.Add(2 * time.Second), ReceivedAt: past.Add(2 * time.Second),
		},
		{
			ID: "evt-f3-noise-c", ThreadID: "qq:group:夜宵探店分队", Channel: event.ChannelQQ,
			Scope: event.ScopeRoom, ActorID: "熬夜煮泡面阿杰", ActorName: "熬夜煮泡面阿杰",
			ReplyTo: "evt-unrelated-other-msg", Kind: event.KindMessage, Text: "西门烤冷面开到十一点半",
			OccurredAt: past.Add(3 * time.Second), ReceivedAt: past.Add(3 * time.Second),
		},
	}
	for _, ne := range negEvents {
		_, err = demo.Ingest(ctx, ne)
		shadowCheck(t, err)
	}
	shadowCheck(t, demo.Room.Wait(ctx, "qq:group:夜宵探店分队"))

	snapNeg, err := demo.readSilenceSnapshot(ctx, event.Delivery{Owner: q3.Event.ActorID, Event: q3.Event})
	shadowCheck(t, err)
	if snapNeg.PeerResolved {
		t.Fatalf("F3 反例(刷屏、仅共享时间停用词、指向其他事件的 ReplyTo) PeerResolved 必须为 false，实际为 true")
	}
}
