package app

import (
	"context"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
)

func TestRunWarmsRecentAcknowledgementsBeforeAttention(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	b := inmem.New()
	p := action.Proposal{ID: "prior", IdempotencyKey: "prior", ThreadID: "room", Channel: event.ChannelLive, Text: "测试", AddresseeID: "u"}
	if _, _, err := b.Actions.Propose(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Actions.Authorize(ctx, p.ID, action.Decision{Allowed: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Actions.ClaimSend(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Actions.RecordReceipt(ctx, action.Receipt{ActionID: p.ID, Verified: true, ReceivedAt: now.Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	a, err := NewDemo(ctx, DemoOptions{Backend: b, Now: func() time.Time { return now }, SelfID: "fish", SelfName: "鱼"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, time.Hour) }()
	select {
	case <-a.Started():
	case err := <-done:
		t.Fatalf("启动提前结束 %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if _, err := a.Room.Ingest(ctx, event.Event{ID: "next", ThreadID: p.ThreadID, Channel: p.Channel, ActorID: "u", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage, Text: "鱼，你好吗？", OccurredAt: now, ReceivedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, p.ThreadID); err != nil {
		t.Fatal(err)
	}
	res, err := a.Room.Evaluate(ctx, now)
	if err != nil || res.Deferred != 1 || res.Opportunities != 0 {
		t.Fatalf("重启后冷却 %+v %v", res, err)
	}
}
