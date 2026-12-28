package inmem

import (
	"testing"

	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestRuntimeOwnerAndScope(t *testing.T) {
	s := NewRuntimeStore(NewShadowStore())
	a := person.Audience{Account: person.Account{Channel: event.ChannelQQ}, ThreadID: "qq:group:a", PersonID: "a"}
	k := c.RuntimeKey{Scope: event.ScopeRoom, Channel: a.Channel, ThreadID: a.ThreadID, OwnerID: a.PersonID}
	ctx := t.Context()
	if err := s.SaveArtifact(ctx, a, c.ToolArtifact{RuntimeKey: k, ID: "x", ToolName: "t", Content: "字"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCompaction(ctx, a, c.CompactionSnapshot{RuntimeKey: k, ID: "x", StartSeq: 1, EndSeq: 2}); err != nil {
		t.Fatal(err)
	}
	for _, other := range []c.RuntimeKey{{Scope: event.ScopePublic, Channel: k.Channel, ThreadID: k.ThreadID, OwnerID: k.OwnerID}, {Scope: k.Scope, Channel: k.Channel, ThreadID: k.ThreadID, OwnerID: "b"}} {
		a.PersonID = other.OwnerID
		if _, ok, err := s.ReadArtifact(ctx, a, other, "x", 0, 1); err != nil || ok {
			t.Fatal("产物隔离", err)
		}
		if rows, err := s.ListCompactions(ctx, a, other, 1); err != nil || len(rows) != 0 {
			t.Fatal("压缩隔离", err)
		}
	}
}
