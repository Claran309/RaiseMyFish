package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
)

func TestScenarioSocialObservationNotUserFact(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 20, 30, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock,
		Backend: backend, Script: llm.RuleReplier(nil, "嗯。"), AutoApproveDM: true, AutoApproveComment: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{ID: "p1", ThreadID: "room-1", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage, Text: "大家好", OccurredAt: now})
	ingest(t, ctx, a, event.Event{ID: "p2", ThreadID: "room-1", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", Kind: event.KindMessage, Text: "甲有点偏颇", OccurredAt: now.Add(time.Second)})
	if err := a.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	sc, err := a.Room.Snapshot(ctx, "room-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Social) != 1 || sc.Social[0].EntityID != "u-a" {
		t.Fatalf("旁观争议应写入 social observation：%+v", sc.Social)
	}
	rel, err := a.Stores.Self.GetRelationship(ctx, "room-1", "u-a")
	if err != nil || rel.InteractionCount == 0 || rel.Familiarity <= 0 {
		t.Fatalf("参与者关系未更新：%+v %v", rel, err)
	}
	results, err := a.Stores.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "room-1"},
		ThreadID: "room-1", Text: "偏颇", Now: now, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("围观争议不得自动写用户事实：%+v", results)
	}
}

func TestScenarioDMDoesNotEnterLiveContext(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 23, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backend := newTestBackend(now)
	seed, err := backend.Memory.Upsert(ctx, memory.Item{
		ID: "secret-1", Kind: memory.KindFact, Scope: event.ScopeUserPrivate,
		OwnerID: "u-secret", ThreadID: "dm-1", Content: "秘密词是鲸鱼", Authority: memory.AuthorityFact,
		Importance: 0.9, Confidence: 0.9, ValidFrom: now, Status: memory.StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if seed.ID == "" {
		t.Fatal("私密记忆未写入")
	}
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock,
		Backend: backend, Script: llm.RuleReplier(nil, "嗯。"), AutoApproveDM: true, AutoApproveComment: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{ID: "dm1", ThreadID: "dm-1", Channel: event.ChannelDM,
		ActorID: "u-secret", ActorName: "秘密", Kind: event.KindMessage, Text: "秘密词是鲸鱼",
		Scope: event.ScopeUserPrivate, OccurredAt: now})
	ingest(t, ctx, a, event.Event{ID: "live1", ThreadID: "room-1", Channel: event.ChannelLive,
		ActorID: "u-x", ActorName: "路人", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鲸鱼是什么梗？", OccurredAt: now.Add(time.Second)})
	if err := a.Room.Wait(ctx, "dm-1"); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := a.Stores.Contexts.ListSnapshots(ctx, "room-1", 1)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("缺少公开上下文：%v", err)
	}
	if strings.Contains(snaps[0].Rendered, "秘密词") {
		t.Fatalf("私信内容泄漏进直播上下文：\n%s", snaps[0].Rendered)
	}
	for _, item := range snaps[0].MemoryBrief.Items {
		if item.Scope == event.ScopeUserPrivate {
			t.Fatalf("公开上下文出现私密 memory：%+v", item)
		}
	}
}

func TestScenario600PerMinuteBounded(t *testing.T) {
	ctx := context.Background()
	clock := time.Now
	now := clock().UTC()
	sender := inmemDryrun()
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock,
		Sender: sender, Workers: 8, Queue: 512,
		Script: llm.RuleReplier(nil, "在。"), AutoApproveDM: true, AutoApproveComment: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	start := time.Now()
	for i := 0; i < 600; i++ {
		user := i % 60
		at := now.Add(time.Duration(i) * time.Millisecond)
		if _, err := a.Ingest(ctx, event.Event{
			ID: fmt.Sprintf("load-%d", i), ThreadID: "room-load", Channel: event.ChannelLive,
			ActorID: fmt.Sprintf("u-%02d", user), ActorName: fmt.Sprintf("观众%02d", user),
			AddresseeID: "fish", Kind: event.KindMessage,
			Text: fmt.Sprintf("鱼你在吗？第%d条", i), OccurredAt: at, ReceivedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Room.Wait(ctx, "room-load"); err != nil {
		t.Fatal(err)
	}
	sc, err := a.Room.Snapshot(ctx, "room-load")
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Recent) > 100 || len(sc.OpenQuestions) > 40 {
		t.Fatalf("场景必须保持有界：recent=%d questions=%d", len(sc.Recent), len(sc.OpenQuestions))
	}
	deferred, dropped, opportunities := 0, 0, 0
	for i := 0; i < 12; i++ {
		result, err := a.Tick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		opportunities += result.Opportunities
		deferred += result.Deferred
		dropped += result.Dropped
		if result.Opportunities == 0 {
			break
		}
	}
	stats := sender.Stats()
	snapshot := a.Metrics.Snapshot()
	if stats.Duplicates != 0 {
		t.Fatalf("不得重复发送：%+v", stats)
	}
	if opportunities == 0 || opportunities > 40 {
		t.Fatalf("机会数应有界且非零：%d", opportunities)
	}
	if deferred+dropped == 0 && stats.Sent >= 600 {
		t.Fatal("600 条输入不应全部生成，必须体现注意力取舍")
	}
	if snapshot.Latency["reply_end_to_end"].N == 0 {
		t.Fatalf("缺少生成延迟样本：%+v", snapshot.Latency)
	}
	t.Logf("600/min: elapsed=%s sent=%d duplicated=%d opportunities=%d deferred=%d dropped=%d p50=%s p95=%s",
		time.Since(start), stats.Sent, stats.Duplicates, opportunities, deferred, dropped,
		snapshot.Latency["reply_end_to_end"].P50, snapshot.Latency["reply_end_to_end"].P95)
}

func TestScenarioVectorFailureKeepsPinnedAlias(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 23, 30, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock, Backend: backend,
		Memory: failingSearch{Repository: backend.Memory}, Script: llm.RuleReplier(nil, "在。"),
		AutoApproveDM: true, AutoApproveComment: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{ID: "v1", ThreadID: "room-1", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now})
	ingest(t, ctx, a, event.Event{ID: "v2", ThreadID: "room-1", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "为什么叫他 A？", OccurredAt: now.Add(time.Second)})
	if err := a.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := a.Stores.Contexts.ListSnapshots(ctx, "room-1", 1)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("缺少上下文：%v", err)
	}
	if !snaps[0].MemoryBrief.Degraded {
		t.Fatal("向量检索故障应显式降级")
	}
	found := false
	for _, pin := range snaps[0].PinnedFacts {
		if strings.Contains(pin.Text, "A") {
			found = true
		}
	}
	if !found {
		t.Fatalf("向量故障时结构化称呼仍必须可用：%+v", snaps[0].PinnedFacts)
	}
}

type failingSearch struct{ memory.Repository }

func (f failingSearch) Search(context.Context, memory.Query) ([]memory.Scored, error) {
	return nil, errors.New("向量索引不可用")
}
