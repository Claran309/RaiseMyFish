package app

import (
	"context"
	"strings"
	"testing"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
)

func TestOwnerAliasWinsOverCrowdSuggestion(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 22, 30, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "alias-owner", ThreadID: "live:alias-social", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
		Text: "以后叫我叉叉大人", OccurredAt: now,
	})
	ingest(t, ctx, a, event.Event{
		ID: "alias-crowd", ThreadID: "live:alias-social", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", Kind: event.KindMessage,
		Text: "甲还是叫小哥吧，叉叉太正式", OccurredAt: now.Add(time.Second),
	})
	ingest(t, ctx, a, event.Event{
		ID: "alias-why", ThreadID: "live:alias-social", Channel: event.ChannelLive,
		ActorID: "u-c", ActorName: "丙", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "为什么叫他叉叉大人？", Salience: 1, OccurredAt: now.Add(2 * time.Second),
	})
	if err := a.Room.Wait(ctx, "live:alias-social"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := backend.Contexts.ListSnapshots(ctx, "live:alias-social", 10)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("缺少上下文：%v", err)
	}
	var aliasOK, socialOK bool
	for _, snapshot := range snaps {
		for _, pin := range snapshot.PinnedFacts {
			if pin.Kind == "alias" && pin.OwnerID == "u-a" && strings.Contains(pin.Text, "叉叉大人") {
				aliasOK = true
			}
			if strings.Contains(pin.Text, "小哥") {
				t.Fatalf("围观建议不得覆盖本人授权：%+v", snapshot.PinnedFacts)
			}
		}
		for _, observation := range snapshot.Social {
			if observation.Topic == "称呼" && observation.EntityID == "u-a" &&
				observation.Stance == "suggestion" && strings.Contains(observation.Summary, "小哥") {
				socialOK = true
			}
		}
	}
	if !aliasOK || !socialOK {
		t.Fatalf("alias 与 social_observation 未分离：alias=%v social=%v", aliasOK, socialOK)
	}
}

func TestPrivateAliasOverridesNewerGlobalAlias(t *testing.T) {
	ctx := context.Background()
	clock := newMutableClock(time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC))
	now := clock.Now()
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend,
		Now: clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "alias-private", ThreadID: "dm:u-alias", Channel: event.ChannelDM,
		ActorID: "u-alias", ActorName: "甲", Kind: event.KindMessage,
		Text: "以后叫我私密B", Scope: event.ScopeUserPrivate, OccurredAt: now,
	})
	ingest(t, ctx, a, event.Event{
		ID: "alias-global", ThreadID: "live:alias-global", Channel: event.ChannelLive,
		ActorID: "u-alias", ActorName: "甲", Kind: event.KindMessage,
		Text: "以后叫我公开C", OccurredAt: now.Add(time.Minute),
	})
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "alias-dm-ask", ThreadID: "dm:u-alias", Channel: event.ChannelDM,
		ActorID: "u-alias", ActorName: "甲", AddresseeID: "u-alias", Kind: event.KindMessage,
		Text: "我叫什么？", Scope: event.ScopeUserPrivate, OccurredAt: now.Add(2 * time.Minute),
	}, "fish", "u-alias", "alias-dm-ask"))
	ingest(t, ctx, a, event.Event{
		ID: "alias-live-ask", ThreadID: "live:alias-global", Channel: event.ChannelLive,
		ActorID: "u-other", ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼，他叫什么？", Salience: 1, OccurredAt: now.Add(2 * time.Minute),
	})
	if err := a.Room.Wait(ctx, "dm:u-alias"); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "live:alias-global"); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	dmSnaps, err := backend.Contexts.ListSnapshots(ctx, "dm:u-alias", 10)
	if err != nil || len(dmSnaps) == 0 {
		t.Fatalf("缺少私信上下文：%v", err)
	}
	if !hasAlias(dmSnaps, "私密B") {
		t.Fatalf("私信应使用线程称呼：%+v", dmSnaps[0].PinnedFacts)
	}
	liveSnaps, err := backend.Contexts.ListSnapshots(ctx, "live:alias-global", 10)
	if err != nil || len(liveSnaps) == 0 {
		t.Fatalf("缺少直播上下文：%v", err)
	}
	if !hasAlias(liveSnaps, "公开C") {
		t.Fatalf("直播应使用全局称呼：%+v", liveSnaps[0].PinnedFacts)
	}
	for _, snapshot := range liveSnaps {
		if hasAlias([]corecontext.Snapshot{snapshot}, "私密B") {
			t.Fatalf("私信称呼泄漏到直播：%+v", snapshot.PinnedFacts)
		}
	}
}

func hasAlias(snapshots []corecontext.Snapshot, alias string) bool {
	for _, snapshot := range snapshots {
		for _, pin := range snapshot.PinnedFacts {
			if pin.Kind == "alias" && strings.Contains(pin.Text, alias) {
				return true
			}
		}
	}
	return false
}
