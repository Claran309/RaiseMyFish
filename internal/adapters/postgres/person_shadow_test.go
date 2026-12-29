package postgres_test

import (
	"testing"
	"time"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestBindOwnerIdentities(t *testing.T) {
	_, s, _ := openIsolatedPGForExperience(t)
	ctx := t.Context()
	for _, ch := range []event.Channel{event.ChannelQQ, event.ChannelDM, event.ChannelComment, event.ChannelLive} {
		a := person.Account{Channel: ch, ExternalUserID: "legacy"}
		old, err := s.ResolveOrCreate(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := s.BindOwnerIdentities(ctx, ch, []string{" legacy ", "fresh", ""}); err != nil {
				t.Fatal(err)
			}
			for _, uid := range []string{"legacy", "fresh", "ordinary"} {
				a.ExternalUserID = uid
				v, err := s.ResolveOrCreate(ctx, a)
				if err != nil {
					t.Fatal(err)
				}
				owner := uid != "ordinary"
				if (v.PersonID == person.OwnerID) != owner || v.AllowPrivateChannel != (owner && (ch == event.ChannelQQ || ch == event.ChannelDM)) || uid == "legacy" && v.Version != old.Version+1 || uid != "legacy" && v.Version != 1 {
					t.Fatal(v)
				}
				again, err := s.ResolveOrCreate(ctx, a)
				if err != nil || again != v {
					t.Fatal(again, err)
				}
			}
		}
	}
}

func TestOwnerLegacyGrowth(t *testing.T) {
	store, s, svc := openIsolatedPGForExperience(t)
	ctx := t.Context()
	now := time.Now().UTC()
	a := person.Account{Channel: event.ChannelQQ, ExternalUserID: "legacy"}
	v, err := s.ResolveOrCreate(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.IngestExperience(ctx, c.ExperienceIngestInput{ID: "legacy-exp", SourceEventID: "legacy-event", SourceSeq: 1, OccurredAt: now.Add(-7 * time.Hour), Original: a, Access: person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: v.PersonID}, IngestSource: c.IngestInboundEvent, Body: "历史样本"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindOwnerIdentities(ctx, a.Channel, []string{a.ExternalUserID}); err != nil {
		t.Fatal(err)
	}
	got, err := pg.NewGrowthStore(store.DB).PollGrowthTriggers(ctx, now, 6*time.Hour, 10)
	if err != nil || len(got) != 1 || got[0].RawPayload != "历史样本" {
		t.Fatal(got, err)
	}
}
