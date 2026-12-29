package room_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/room"
)

type discardSink struct{}

func (discardSink) Submit(context.Context, attention.Opportunity, scene.Scene) error { return nil }

func TestActorEvictionIsBoundedAndReentryRecovers(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	backend := inmem.New()
	clock := func() time.Time { return now }
	backend.DB.SetNow(clock)
	manager := newTestManager(t, backend, clock, 20*time.Millisecond)
	defer manager.Close()

	const threads = 40
	for i := 0; i < threads; i++ {
		threadID := fmt.Sprintf("room-evict-%02d", i)
		text := "普通消息"
		if i == 0 {
			text = "以后叫我 A"
		}
		ingestEvent(t, ctx, manager, event.Event{
			ID: threadID + "-1", ThreadID: threadID, Channel: event.ChannelLive,
			ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
			Text: text, OccurredAt: now, ReceivedAt: now,
		})
		if err := manager.Wait(ctx, threadID); err != nil {
			t.Fatal(err)
		}
	}
	if got := manager.ActorCount(); got != threads {
		t.Fatalf("actors 写入后应为 %d，实际 %d", threads, got)
	}
	for range 3 {
		now = now.Add(9 * time.Millisecond)
		if _, err := manager.Evaluate(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	if manager.ActorCount() != 0 {
		t.Error("定时评估不应刷新空闲时间")
	}
	now = now.Add(time.Hour)
	if _, err := manager.Evaluate(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := manager.ActorCount(); got != 0 {
		t.Fatalf("空闲 actor 应被淘汰，实际仍有 %d", got)
	}

	reentry := now.Add(time.Second)
	ingestEvent(t, ctx, manager, event.Event{
		ID: "room-evict-00-2", ThreadID: "room-evict-00", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", Kind: event.KindMessage,
		Text: "还在吗？", OccurredAt: reentry, ReceivedAt: reentry,
	})
	if err := manager.Wait(ctx, "room-evict-00"); err != nil {
		t.Fatal(err)
	}
	sc, err := manager.Snapshot(ctx, "room-evict-00")
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Aliases) == 0 {
		t.Fatal("淘汰后重新进入应从持久化快照恢复称呼")
	}
	if len(sc.Participants) < 2 {
		t.Fatalf("重新进入后应保留旧参与者：%+v", sc.Participants)
	}
}

func TestWarmPrioritizesOpenQuestionWithinBound(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 5, 0, 0, 0, time.UTC)
	backend := inmem.New()
	clock := func() time.Time { return now }
	backend.DB.SetNow(clock)
	first := newTestManager(t, backend, clock, time.Hour)
	for i := 0; i < 6; i++ {
		threadID := fmt.Sprintf("room-warm-%d", i)
		text := "普通消息"
		if i == 1 {
			text = "以后叫我 A"
		}
		ingestEvent(t, ctx, first, event.Event{
			ID: threadID + "-1", ThreadID: threadID, Channel: event.ChannelLive,
			ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
			Text: text, OccurredAt: now, ReceivedAt: now,
		})
		if i == 5 {
			ingestEvent(t, ctx, first, event.Event{
				ID: threadID + "-2", ThreadID: threadID, Channel: event.ChannelLive,
				ActorID: "u-b", ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage,
				Text: "为什么叫他 A？", OccurredAt: now.Add(time.Second), ReceivedAt: now.Add(time.Second),
			})
		}
		if err := first.Wait(ctx, threadID); err != nil {
			t.Fatal(err)
		}
	}
	first.Close()

	second := newTestManager(t, backend, clock, time.Hour)
	defer second.Close()
	result, err := second.WarmRecent(ctx, room.WarmOptions{MaxThreads: 1, ScanThreads: 16})
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 1 || second.ActorCount() != 1 {
		t.Fatalf("warm 应有界恢复一个线程：result=%+v actors=%d", result, second.ActorCount())
	}
	sc, err := second.Snapshot(ctx, "room-warm-5")
	if err != nil {
		t.Fatal(err)
	}
	if len(scene.OpenQuestionsFor(sc)) == 0 {
		t.Fatalf("应优先恢复带未结问题的线程：%+v", sc)
	}
}

func TestWarmSkipsCorruptThread(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 6, 0, 0, 0, time.UTC)
	backend := inmem.New()
	clock := func() time.Time { return now }
	backend.DB.SetNow(clock)
	first := newTestManager(t, backend, clock, time.Hour)
	for _, id := range []string{"room-good", "room-bad"} {
		ingestEvent(t, ctx, first, event.Event{
			ID: id + "-1", ThreadID: id, Channel: event.ChannelLive,
			ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
			Text: "普通消息", OccurredAt: now, ReceivedAt: now,
		})
		if err := first.Wait(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	first.Close()

	manager, err := room.NewManager(room.Deps{
		Events: backend.EventLog, Scenes: corruptScenes{Store: backend.Scenes, bad: "room-bad"},
		Projections: backend.Scenes,
		Self:        backend.Self, Memory: backend.Memory, Attention: backend.Attention,
		Sink: discardSink{}, Clock: clock,
		Options: room.Options{SelfID: "fish", SelfName: "鱼", ActorIdleTTL: time.Hour},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	result, err := manager.WarmRecent(ctx, room.WarmOptions{MaxThreads: 8, ScanThreads: 16})
	if err != nil {
		t.Fatalf("单线程损坏不应拖垮启动恢复：%v", err)
	}
	if len(result.Skipped) != 1 || result.Skipped[0] != "room-bad" {
		t.Fatalf("损坏线程应被记录并跳过：%+v", result)
	}
	if result.Recovered != 1 {
		t.Fatalf("健康线程应恢复：%+v", result)
	}
}

type corruptScenes struct {
	scene.Store
	bad string
}

func (s corruptScenes) Load(ctx context.Context, threadID string) (scene.Scene, error) {
	if threadID == s.bad {
		return scene.Scene{}, errors.New("损坏的场景快照")
	}
	return s.Store.Load(ctx, threadID)
}

func newTestManager(t *testing.T, backend *inmem.Backend, clock func() time.Time, ttl time.Duration) *room.Manager {
	t.Helper()
	state, err := self.NewStateService(backend.Self, clock)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := room.NewManager(room.Deps{
		Events: backend.EventLog, Scenes: backend.Scenes, Self: backend.Self, Memory: backend.Memory,
		State: state, Attention: backend.Attention, Sink: discardSink{}, Clock: clock,
		Options: room.Options{
			SelfID: "fish", SelfName: "鱼", ActorIdleTTL: ttl,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func ingestEvent(t *testing.T, ctx context.Context, manager *room.Manager, e event.Event) {
	t.Helper()
	if _, err := manager.Ingest(ctx, e); err != nil {
		t.Fatal(err)
	}
}

func TestProjectionRecoversOrderedBacklogWithoutDuplicate(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 26, 7, 0, 0, 0, time.UTC)
	backend := inmem.New()
	var last event.Event
	for i := range 503 {
		result, err := backend.EventLog.Append(ctx, event.Event{
			ID: fmt.Sprintf("projection-%d", i), ThreadID: "room-projection",
			Channel: event.ChannelLive, ActorID: "actor-projection", Kind: event.KindMessage,
			Text: "测试消息", OccurredAt: now, ReceivedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		last = result.Event
	}
	manager := newTestManager(t, backend, func() time.Time { return now }, time.Hour)
	t.Cleanup(manager.Close)
	result, err := manager.WarmRecent(ctx, room.WarmOptions{})
	if err != nil || result.CatchupEvents != 503 {
		t.Errorf("预热应跨页完成，结果 %+v，错误 %v", result, err)
	}
	if err := manager.DispatchPersisted(ctx, last); err != nil {
		t.Fatal(err)
	}
	if err := manager.Wait(ctx, last.ThreadID); err != nil {
		t.Fatal(err)
	}
	rel, err := backend.Self.GetRelationship(ctx, last.ThreadID, last.ActorID)
	if err != nil || rel.InteractionCount != 503 {
		t.Fatalf("每条事件应投影一次，关系 %+v，错误 %v", rel, err)
	}
}

func TestProjectionDoesNotWriteGlobalFallback(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	backend := inmem.New()
	global := self.Relationship{ActorID: "actor-projection", DisplayName: "公开名", Summary: "公开摘要", UpdatedAt: now}
	if err := backend.Self.SaveRelationship(ctx, global); err != nil {
		t.Fatal(err)
	}
	manager := newTestManager(t, backend, func() time.Time { return now }, time.Hour)
	t.Cleanup(manager.Close)
	ingestEvent(t, ctx, manager, event.Event{
		ID: "projection-private", ThreadID: "dm-projection", Channel: event.ChannelDM,
		ActorID: global.ActorID, ActorName: "私聊名", Kind: event.KindMessage,
		OccurredAt: now, ReceivedAt: now,
	})
	if err := manager.Wait(ctx, "dm-projection"); err != nil {
		t.Fatal(err)
	}
	got, err := backend.Self.GetRelationship(ctx, "", global.ActorID)
	if err != nil || got != global {
		t.Fatalf("全局关系应逐字段保持一致，关系 %+v，错误 %v", got, err)
	}
}

func TestWarmActorCooldown(t *testing.T) {
	now := time.Now()
	at := now.Add(-time.Second)
	b := inmem.New()
	m := newTestManager(t, b, func() time.Time { return now }, time.Hour)
	defer m.Close()
	m.WarmActions([]action.Action{{Proposal: action.Proposal{ThreadID: "one", Channel: event.ChannelLive, AddresseeID: "u"}, Status: action.StatusAcked, AckedAt: &at}})
	for _, id := range []string{"one", "two"} {
		ingestEvent(t, t.Context(), m, event.Event{ID: id, ThreadID: id, Channel: event.ChannelLive, ActorID: "u", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage, Text: "鱼，你好吗？", OccurredAt: now, ReceivedAt: now})
		if err := m.Wait(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	res, err := m.Evaluate(t.Context(), now)
	if err != nil || res.Deferred != 1 || res.Opportunities != 1 {
		t.Fatalf("预热冷却 %+v %v", res, err)
	}
}

func TestActorCapacity(t *testing.T) {
	b := inmem.New()
	m, err := room.NewManager(room.Deps{Events: b.EventLog, Scenes: b.Scenes, Attention: b.Attention, Sink: discardSink{}, Options: room.Options{ActorLimit: 2}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for i := range 5 {
		id := fmt.Sprintf("thread-%d", i)
		ingestEvent(t, t.Context(), m, event.Event{ID: id, ThreadID: id, Channel: event.ChannelLive, ActorID: "u", Kind: event.KindMessage, Text: "测试", OccurredAt: time.Now()})
		if err := m.Wait(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if m.ActorCount() != min(i+1, 2) {
			t.Fatalf("容量 %d", m.ActorCount())
		}
	}
}
