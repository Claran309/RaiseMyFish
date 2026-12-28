package app

import (
	"context"
	"strings"
	"testing"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/reasoner"
)

func TestRoomPreferenceStaysScopedAlongsidePrivateHistory(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 21, 0, 0, 0, time.UTC)
	backend := newTestBackend(now)
	script := func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			return reasoner.Response{Text: `{"action":"final","final":"我记得你的偏好。"}`}, nil
		}
		return reasoner.Response{Text: "嗯。"}, nil
	}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend,
		Now: func() time.Time { return now }, Script: script,
		AutoApproveComment: true, AutoApproveDM: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "comment-cat", ThreadID: "comment:u-a", Channel: event.ChannelComment,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
		Text: "我喜欢猫", Scope: event.ScopeRoom, OccurredAt: now,
	})
	ingest(t, ctx, a, event.Event{
		ID: "dm-dog", ThreadID: "dm:u-a", Channel: event.ChannelDM,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
		Text: "我喜欢狗", Scope: event.ScopeUserPrivate, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "comment:u-a"); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "dm:u-a"); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 100); err != nil {
		t.Fatal(err)
	}
	items, err := backend.Memory.ListRecentByOwner(ctx, "u-a", now.Add(-time.Hour), 20)
	if err != nil {
		t.Fatal(err)
	}
	var roomOK, privateOK bool
	for _, item := range items {
		if item.Kind != memory.KindPreference {
			continue
		}
		if strings.Contains(item.Content, "喜欢猫") && item.ThreadID == "comment:u-a" && item.Scope == event.ScopeRoom {
			roomOK = true
		}
		if strings.Contains(item.Content, "喜欢狗") && item.ThreadID == "dm:u-a" &&
			item.Scope == event.ScopeUserPrivate {
			privateOK = true
		}
	}
	if !roomOK || !privateOK {
		t.Fatalf("房间/私密线程作用域错误：%+v", items)
	}

	ingest(t, ctx, a, event.Event{
		ID: "live-ask", ThreadID: "live:cross", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼，我喜欢什么？", Salience: 1, OccurredAt: now.Add(time.Second),
	})
	if err := a.Room.Wait(ctx, "live:cross"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	liveSnaps, err := backend.Contexts.ListSnapshots(ctx, "live:cross", 10)
	if err != nil || len(liveSnaps) == 0 {
		t.Fatalf("缺少直播上下文：%v", err)
	}
	liveText := joinRendered(liveSnaps)
	if strings.Contains(liveText, "喜欢猫") {
		t.Fatalf("评论线程偏好泄漏到直播：\n%s", liveText)
	}
	if strings.Contains(liveText, "喜欢狗") {
		t.Fatalf("私信偏好泄漏到直播：\n%s", liveText)
	}

	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "dm-ask", ThreadID: "dm:u-a", Channel: event.ChannelDM,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "u-a", Kind: event.KindMessage,
		Text: "我喜欢什么？", Scope: event.ScopeUserPrivate, OccurredAt: now.Add(2 * time.Second),
	}, "fish", "u-a", "dm-ask"))
	if err := a.Room.Wait(ctx, "dm:u-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	dmSnaps, err := backend.Contexts.ListSnapshots(ctx, "dm:u-a", 10)
	if err != nil || len(dmSnaps) == 0 {
		t.Fatalf("缺少私信上下文：%v", err)
	}
	dmText := joinRendered(dmSnaps)
	if strings.Contains(dmText, "喜欢猫") || !strings.Contains(dmText, "喜欢狗") {
		t.Fatalf("私信应保留当前历史并隔离评论线程：\n%s", dmText)
	}
}

func joinRendered(snapshots []corecontext.Snapshot) string {
	parts := make([]string, 0, len(snapshots))
	for _, snapshot := range snapshots {
		parts = append(parts, snapshot.Rendered)
	}
	return strings.Join(parts, "\n")
}
