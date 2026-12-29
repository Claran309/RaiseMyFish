package app

import (
	"context"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
)

func TestEpisodeDisabledAdvancesCursor(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 21, 30, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	events := []event.Event{
		{ID: "ep-a", ThreadID: "live:episode", Channel: event.ChannelLive,
			ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
			Text: "我喜欢猫，答应明天一起看直播", OccurredAt: now},
		{ID: "ep-b", ThreadID: "live:episode", Channel: event.ChannelLive,
			ActorID: "u-b", ActorName: "乙", Kind: event.KindMessage,
			Text: "我也开心，不过刚才有点争论", OccurredAt: now.Add(time.Second)},
	}
	for _, item := range events {
		ingest(t, ctx, a, item)
	}
	if err := a.Room.Wait(ctx, "live:episode"); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 100); err != nil {
		t.Fatal(err)
	}
	found, err := backend.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:episode"},
		ThreadID: "live:episode", Kinds: []memory.Kind{memory.KindEpisode},
		Now: now, Limit: 10,
	})
	if err != nil || len(found) != 0 {
		t.Fatalf("旧流水账仍在写入 %v %v", found, err)
	}
	seq, err := backend.Memory.LoadMemoryExtractSeq(ctx, memoryExtractKey)
	if err != nil || seq < 2 || a.Metrics.Snapshot().MemoryEpisodes != 0 {
		t.Fatalf("游标或指标异常 %d %v", seq, err)
	}
}

func TestClaimBudgetIsBoundedPerOwnerAndTopic(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 9, 45, 0, 0, time.UTC)
	backend := newTestBackend(now)
	budget := newExtractBudget(backend.Memory, nil, now)
	topics := []string{"猫", "狗", "游戏", "音乐"}
	allowed := 0
	for i, topic := range topics {
		if budget.Allow(ctx, memory.ExtractionCandidate{
			Kind: memory.KindClaim, OwnerID: "u-claim", Topic: topic,
			Content: "claim-" + string(rune('a'+i)),
		}) {
			allowed++
		}
	}
	if allowed != 3 {
		t.Fatalf("claim 每 owner 应限制 3 条，实际 %d", allowed)
	}
	if budget.Allow(ctx, memory.ExtractionCandidate{
		Kind: memory.KindClaim, OwnerID: "u-claim", Topic: "音乐",
		Content: "same-topic",
	}) {
		t.Fatal("claim 同主题不得无限增长")
	}
}
