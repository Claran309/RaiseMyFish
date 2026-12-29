package inmem

import (
	"context"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/self"
)

func TestRelationshipAffectsMemoryScore(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	backend := New()
	backend.DB.SetNow(func() time.Time { return now })
	if err := backend.Self.SaveRelationship(ctx, self.Relationship{
		ThreadID: "room-1", ActorID: "u1", DisplayName: "甲",
		Familiarity: 1, Trust: 1, Affinity: 1, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Memory.Upsert(ctx, memory.Item{
		ID: "m1", Kind: memory.KindPreference, Scope: event.ScopeRoom, OwnerID: "u1",
		ThreadID: "room-1", Content: "喜欢猫", Authority: memory.AuthorityFact,
		Importance: 0.8, Confidence: 0.9, Strength: 1, ValidFrom: now, Status: memory.StatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	results, err := backend.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "room-1", ActorID: "u1"},
		ThreadID: "room-1", Text: "猫", Now: now, Limit: 5,
	})
	if err != nil || len(results) != 1 {
		t.Fatalf("记忆检索失败：%+v %v", results, err)
	}
	if results[0].Relationship <= 0 {
		t.Fatalf("关系分不得恒为 0：%+v", results[0])
	}
}

func TestVerifiedRoomSearchParity(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	backend := New()
	backend.DB.SetNow(func() time.Time { return now })
	items := []memory.Item{
		{ID: "bili-own", Kind: memory.KindEpisode, Scope: event.ScopeRoom, OwnerID: "2002", ThreadID: "live:100", Content: "直播间看鱼", Authority: memory.AuthorityFact, Importance: 0.8, Confidence: 0.9, Strength: 1, ValidFrom: now, Status: memory.StatusActive},
		{ID: "bili-other", Kind: memory.KindEpisode, Scope: event.ScopeRoom, OwnerID: "3003", ThreadID: "live:100", Content: "别人在直播间看鱼", Authority: memory.AuthorityFact, Importance: 0.8, Confidence: 0.9, Strength: 1, ValidFrom: now, Status: memory.StatusActive},
		{ID: "qq-same-id", Kind: memory.KindEpisode, Scope: event.ScopeRoom, OwnerID: "2002", ThreadID: "qq:group:99", Content: "QQ群看鱼", Authority: memory.AuthorityFact, Importance: 0.8, Confidence: 0.9, Strength: 1, ValidFrom: now, Status: memory.StatusActive},
	}
	for _, it := range items {
		if _, err := backend.Memory.Upsert(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	got, err := backend.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:1:2002", ActorID: "2002", Private: true, PrivateVerified: true},
		ThreadID: "dm:1:2002", Text: "看鱼", Now: now, Limit: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Item.ID != "bili-own" {
		t.Fatalf("VerifiedDM 应仅召回本人同平台房间记忆，实际：%+v", got)
	}
}
