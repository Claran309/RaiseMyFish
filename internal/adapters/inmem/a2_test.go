package inmem

import (
	"testing"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/viewer"
)

func TestA2Trust(t *testing.T) {
	s := NewShadowStore()
	var v person.OwnerPrivateTrust = s
	for range 2 {
		if err := v.EnsureOwnerPrivateTrust(t.Context(), event.ChannelQQ, []string{"owner"}); err != nil {
			t.Fatal(err)
		}
	}
	id, _, err := s.LookupIdentity(t.Context(), person.Account{Channel: event.ChannelQQ, ExternalUserID: "owner"})
	if err != nil || !id.AllowPrivateChannel || id.Version != 1 {
		t.Fatal(id, err)
	}
}

func TestA2RoomIsolation(t *testing.T) {
	backend := New()
	ctx := t.Context()
	if err := backend.Viewer.UpsertProfile(ctx, viewer.Profile{Scope: event.ScopeRoom, OwnerID: "a", Summary: "待对账"}); err != nil {
		t.Fatal(err)
	}
	for _, thread := range []string{"east", "west"} {
		if _, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, thread, "a"); err != viewer.ErrNotFound {
			t.Fatal(err)
		}
		if _, err := backend.Memory.Upsert(ctx, memory.Item{ID: "extract:room:a:identical", OwnerID: "a", ThreadID: thread, Scope: event.ScopeRoom, Content: "同一句话", SourceEventIDs: []string{thread}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, thread := range []string{"east", "west"} {
		q := memory.Query{Audience: event.Audience{ThreadID: thread, Channel: event.ChannelQQ, ActorID: "a"}, ThreadID: thread, Text: "同一句话"}
		got, err := backend.Memory.Search(ctx, q)
		if err != nil || len(got) != 1 || got[0].Item.SourceEventIDs[0] != thread {
			t.Fatalf("线程 %s 证据不独立 %v %v", thread, got, err)
		}
	}
}
