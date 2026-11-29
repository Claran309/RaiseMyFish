package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/event"
)

func TestScenarioAliasWithoutSummarizer(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	sender := dryrun.New()
	script := llm.RuleReplier([]llm.Rule{
		{Contains: "为什么叫他 A", Reply: "是他自己让我叫 A 的。"},
	}, "我不太确定。")
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Sender: sender, Script: script,
		Now: clock, AutoApproveComment: true, AutoApproveDM: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	if _, err := a.Ingest(ctx, event.Event{
		ID: "e1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u-a", ActorName: "甲",
		Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ingest(ctx, event.Event{
		ID: "e2", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u-b", ActorName: "乙",
		AddresseeID: "fish", Kind: event.KindMessage, Text: "为什么叫他 A？", OccurredAt: now.Add(time.Second),
		ReceivedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	result, err := a.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Opportunities == 0 {
		t.Fatal("直接问题应产生回复机会")
	}
	if err := a.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("应只发送一条，得到 %+v", sender.Stats())
	}
	snapshots, err := a.Stores.Contexts.ListSnapshots(ctx, "room-1", 5)
	if err != nil || len(snapshots) == 0 {
		t.Fatalf("缺少上下文快照：%v", err)
	}
	foundAlias := false
	for _, pin := range snapshots[0].PinnedFacts {
		if strings.Contains(pin.Text, "A") {
			foundAlias = true
		}
	}
	if !foundAlias || !strings.Contains(snapshots[0].Rendered, "以后叫我 A") {
		t.Fatalf("快照没有同时包含结构化称呼与原始事件：%+v\n%s", snapshots[0].PinnedFacts, snapshots[0].Rendered)
	}
	// 第二次 tick 不应重复回复。
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("重复 tick 不应重复发送：%+v", sender.Stats())
	}
}
