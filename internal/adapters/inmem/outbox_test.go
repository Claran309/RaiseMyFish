package inmem

import (
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestA2LeaseLimit(t *testing.T) {
	s := NewShadowStore()
	now := time.Now()
	s.cognitionNow = func() time.Time { return now }
	ctx := t.Context()
	if err := s.Enqueue(ctx, "peer", event.Event{ID: "e", ThreadID: "qq:group:g", Channel: event.ChannelQQ, Scope: event.ScopeRoom, ActorID: "peer", Text: "测试", OccurredAt: now}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.Claim(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(3 * time.Minute)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, event.ErrNotFound) || s.outbox.items[0].status != "dead" {
		t.Fatal("无限重领", err)
	}
}
