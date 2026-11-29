package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
)

func TestEpisodeKeepsRealSourceEventsAndEvidence(t *testing.T) {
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
	if err != nil || len(found) != 1 {
		t.Fatalf("缺少 episode：%+v %v", found, err)
	}
	item := found[0].Item
	if len(item.SourceEventIDs) != 2 || item.SourceEventIDs[0] != "ep-a" ||
		item.SourceEventIDs[1] != "ep-b" {
		t.Fatalf("episode 未保存真实 source ids：%+v", item.SourceEventIDs)
	}
	if strings.Contains(item.Content, "共 2 条可见消息") ||
		!strings.Contains(item.Content, "答应明天一起看直播") {
		t.Fatalf("episode 不应只是统计句：%s", item.Content)
	}
	evidence, err := backend.Memory.Evidence(ctx, item.ID)
	if err != nil || len(evidence) != 2 {
		t.Fatalf("episode 证据缺失：%+v %v", evidence, err)
	}
	for _, value := range evidence {
		if value.Method != "deterministic_episode" || value.Quote == "" {
			t.Fatalf("证据不可审计：%+v", value)
		}
	}
}

func TestEpisodeBudgetStopsUnboundedGrowth(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 9, 30, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	for i := 0; i < 3; i++ {
		hour := now.Add(time.Duration(i) * time.Hour)
		topics := [][]string{{"猫"}, {"狗"}, {"游戏"}}[i]
		ingest(t, ctx, a, event.Event{
			ID: "budget-a-" + string(rune('1'+i)), ThreadID: "live:episode-budget",
			Channel: event.ChannelLive, ActorID: "u-a", ActorName: "甲",
			Kind: event.KindMessage, Text: "聊" + topics[0], Tags: topics, OccurredAt: hour,
		})
		ingest(t, ctx, a, event.Event{
			ID: "budget-b-" + string(rune('1'+i)), ThreadID: "live:episode-budget",
			Channel: event.ChannelLive, ActorID: "u-b", ActorName: "乙",
			Kind: event.KindMessage, Text: "我也聊" + topics[0], Tags: topics,
			OccurredAt: hour.Add(time.Second),
		})
	}
	if err := a.Room.Wait(ctx, "live:episode-budget"); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if got := a.Metrics.Snapshot().MemoryEpisodes; got != 2 {
		t.Fatalf("Episode 主题预算应只写 2 条，得到 %d", got)
	}
	if got := a.Metrics.Snapshot().MemoryBudgeted; got != 1 {
		t.Fatalf("超预算 Episode 应记 budgeted，得到 %d", got)
	}
	found, err := backend.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:episode-budget"},
		ThreadID: "live:episode-budget", Kinds: []memory.Kind{memory.KindEpisode},
		Now: now, Limit: 20,
	})
	if err != nil || len(found) != 2 {
		t.Fatalf("Episode 数量未受预算约束：%+v %v", found, err)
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
