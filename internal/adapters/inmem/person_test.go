package inmem

import (
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestShadowErasureAtRest(t *testing.T) {
	s := NewShadowStore()
	ctx := t.Context()
	v, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	p := c.Projection{ID: "view", Status: c.Active, Access: person.Access{Scope: event.ScopePublic}, Body: "旧摘要"}
	for i, id := range []string{"first", "second"} {
		e := c.ExperienceEvent{ID: id, SourceEventID: id, SourceSeq: int64(i + 1), Original: v.Account, PersonID: v.PersonID, BindingVersion: v.Version, Access: p.Access, Status: c.Active, Body: "合成原文", EventAuthenticity: c.RecordedInbound, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim}
		if err := s.RecordExperience(ctx, e); err != nil {
			t.Fatal(err)
		}
		p.EvidenceIDs = append(p.EvidenceIDs, c.Evidence{ID: id, BindingVersion: v.Version})
	}
	if err := s.UpsertEpisode(ctx, c.ParentEpisode{Projection: p}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertUnit(ctx, c.CognitionUnit{Projection: p, Kind: c.EpisodicNote}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		if err := s.ApplyTombstone(ctx, c.RedactionTombstone{SourceEventID: id, Operation: c.PrivacyDelete, OperatorID: person.OwnerID, At: time.Unix(1, 0), Reason: c.PrivacyRequest}); err != nil {
			t.Fatal(err)
		}
		if s.experiences[id].Body != "" || s.experiences[id].Status != c.Redacted || len(s.reverse[id]) != 0 {
			t.Fatal("影子经历或索引残留")
		}
		for _, v := range s.views {
			if v.Body != "" {
				t.Fatal("派生正文仍在存储中")
			}
		}
	}
}
