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
	// 普通冷却期间，RecordDirect 放宽普通冷却与令牌桶，且保留既有冷却退避并单调推进水位。
	cd, err := st.Feedback(ctx, k, now.Add(2*s.Gap), true)
	if err != nil || cd.Check(now.Add(2*s.Gap+time.Second), 3) != "cooldown" {
		t.Fatal(cd, err)
	}
	if _, ok, err := st.Reserve(ctx, k, now.Add(2*s.Gap+time.Second), 3, 3); ok || err != nil {
		t.Fatalf("普通冷却期内 Reserve 应被拦截: ok=%v err=%v", ok, err)
	}
	directB, err := st.RecordDirect(ctx, k, now.Add(2*s.Gap+time.Second), 5, 5)
	if err != nil || directB.RoomSeq != 5 || !directB.CooldownUntil.Equal(cd.CooldownUntil) {
		t.Fatalf("RecordDirect 应放行直呼并保留普通冷却: %+v err=%v", directB, err)
	}
	directOlderSeq, err := st.RecordDirect(ctx, k, now.Add(2*s.Gap+2*time.Second), 4, 4)
	if err != nil || directOlderSeq.RoomSeq != 5 {
		t.Fatalf("RecordDirect 水位不得倒退: %+v err=%v", directOlderSeq, err)
	}
}
