package postgres_test

import (
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/event"
)

func TestA2PGLeaseLimit(t *testing.T) {
	_, s := openSingleConnIsolatedPGForRLS(t)
	now := time.Now().UTC()
	ctx := t.Context()
	if err := s.Enqueue(ctx, "peer", event.Event{ID: "lease-a2", ThreadID: "qq:group:g", Channel: event.ChannelQQ, Scope: event.ScopeRoom, ActorID: "peer", Text: "测试", OccurredAt: now}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		_, err := s.Claim(postgres.WithSimNow(ctx, now.Add(time.Duration(i)*3*time.Minute)))
		if i <= 3 && err != nil || i == 4 && !errors.Is(err, event.ErrNotFound) {
			t.Fatal(i, err)
		}
	}
}

func TestClaimSkipsExhaustedHead(t *testing.T) {
	_, s := openSingleConnIsolatedPGForRLS(t)
	now := time.Now().UTC()
	enqueue := func(id string, at time.Time) {
		if err := s.Enqueue(postgres.WithSimNow(t.Context(), at), "peer", event.Event{ID: id, DedupeKey: id, ThreadID: "qq:group:g", Channel: event.ChannelQQ, Scope: event.ScopeRoom, ActorID: "peer", Text: "测试", OccurredAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("exhausted", now)
	for i := 1; i <= event.MaxDeliveryAttempts; i++ {
		if _, err := s.Claim(postgres.WithSimNow(t.Context(), now.Add(time.Duration(i)*3*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("ready", now.Add(12*time.Minute))
	d, err := s.Claim(postgres.WithSimNow(t.Context(), now.Add(15*time.Minute)))
	if err != nil || d.Event.ID != "ready" {
		t.Fatal(d.Event.ID, err)
	}
}
