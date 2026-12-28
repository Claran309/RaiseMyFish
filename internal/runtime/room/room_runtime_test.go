package room_test

import (
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/runtime/room"
)

func TestA2ChannelSelf(t *testing.T) {
	b := inmem.New()
	now := time.Now()
	ctx := t.Context()
	m, err := room.NewManager(room.Deps{Scenes: b.Scenes, Events: b.EventLog, Attention: b.Attention, Sink: discardSink{}, Options: room.Options{SelfID: "bili", ChannelSelfIDs: map[event.Channel]string{event.ChannelQQ: "qqbot"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.WarmRecent(ctx, room.WarmOptions{AutoReplySince: now}); err != nil {
		t.Fatal(err)
	}
	for i, at := range []time.Time{now.Add(-time.Second), now} {
		id := []string{"old", "new"}[i]
		thread := "qq:group:" + id
		ingestEvent(t, ctx, m, event.Event{ID: id, Channel: event.ChannelQQ, ThreadID: thread, Kind: event.KindMessage, ActorID: "peer", AddresseeID: "qqbot", Text: "你好", OccurredAt: at, Scope: event.ScopeRoom})
		if err := m.Wait(ctx, thread); err != nil {
			t.Fatal(err)
		}
		sc, err := m.Snapshot(ctx, thread)
		if err != nil || len(sc.Mentions) != 1 {
			t.Fatal("点名未投影", err)
		}
		r, err := m.Evaluate(ctx, now)
		if err != nil || r.Opportunities != i {
			t.Fatal(i, r, err)
		}
	}
}
