package inmem_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/event"
	s "RaiseMyFish/internal/core/silence"
)

func TestGateContracts(t *testing.T) {
	ctx := t.Context()
	store := inmem.New().EventLog
	for _, e := range []event.Event{{Text: "今天播多久"}, {Domain: event.System, Kind: event.KindRouteDegraded, Text: "Strong→Fast", RawPayload: []byte("堆栈")}} {
		e.Channel, e.ThreadID = event.ChannelLive, "星河夜航"
		a, err := store.Append(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.Get(ctx, a.Event.ID)
		if err != nil || got.Domain == "" || got.RawPayload != nil || got.Text == "Strong→Fast" {
			t.Fatal(got, err)
		}
	}
	var st s.Store = inmem.NewCooldowns()
	k := s.Room{Channel: event.ChannelLive, Thread: "星河夜航"}
	var wg sync.WaitGroup
	var n atomic.Int32
	now := time.Now()
	for range 32 {
		wg.Go(func() {
			_, ok, err := st.Reserve(ctx, k, now, 1, 1)
			if err != nil {
				t.Error(err)
			}
			if ok {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatal(n.Load())
	}
	b, ok, err := st.Reserve(ctx, k, now.Add(s.Gap), 2, 1)
	if err != nil || !ok || b.Check(now.Add(2*s.Gap), 1) != "self_turns" {
		t.Fatal(b, ok, err)
	}
}
