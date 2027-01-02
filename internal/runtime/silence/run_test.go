package silence

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	s "RaiseMyFish/internal/core/silence"
)

type shadowQueue struct {
	event.Queue
	d    event.Delivery
	done bool
}

func (q *shadowQueue) Claim(context.Context) (event.Delivery, error) { return q.d, nil }

func (q *shadowQueue) Finish(_ context.Context, d event.Delivery, _ time.Time) error {
	q.d = d
	q.done = true
	return nil
}

func TestA2ShadowPrivate(t *testing.T) {
	g, d, f, m, _ := fixture(t)
	d.Event.Scope = event.ScopeUserPrivate
	d.Event.Channel = event.ChannelQQ
	d.Event.ThreadID = "qq:bot:private:peer"
	q := &shadowQueue{d: d}
	if err := g.step(t.Context(), q, nil); err != nil || !q.done || len(f.calls)+len(m.calls) != 0 {
		t.Fatal("私聊进入影子决策", err)
	}
}

func TestA2TerminalFailure(t *testing.T) {
	for _, tc := range []struct {
		attempts        int
		permanent, dead bool
	}{{1, true, true}, {2, false, false}, {3, false, true}} {
		g, d, _, _, _ := fixture(t)
		d.Attempts = tc.attempts
		failure := &action.Error{Code: "fixture", Permanent: tc.permanent}
		g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) { return Snapshot{}, failure }
		q := &shadowQueue{d: d}
		err := g.step(t.Context(), q, nil)
		if !errors.Is(err, failure) || q.done != tc.dead || q.d.Dead != tc.dead {
			t.Fatal(tc, err, q.done)
		}
	}
}

type busyQueue struct {
	event.Queue
	calls int
}

func (q *busyQueue) Claim(context.Context) (event.Delivery, error) {
	q.calls++
	return event.Delivery{}, event.ErrNotFound
}
func (*busyQueue) NextDue(context.Context) (time.Time, error) { return time.Now(), nil }
func (*busyQueue) Listen(ctx context.Context, _ chan<- struct{}) error {
	<-ctx.Done()
	return ctx.Err()
}
func TestBusyQueueBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		q := &busyQueue{}
		if err := (&Gate{}).Run(ctx, q, nil); !errors.Is(err, context.DeadlineExceeded) || q.calls > 5 {
			t.Fatal(err, q.calls)
		}
	})
}

type batchQueue struct {
	event.Queue
	pending []event.Delivery
	start   time.Time
	mu      sync.Mutex
	done    map[string]int
}

func (q *batchQueue) Claim(context.Context) (event.Delivery, error) {
	if len(q.pending) == 0 || time.Now().Before(q.pending[0].Event.ReceivedAt) {
		return event.Delivery{}, event.ErrNotFound
	}
	d := q.pending[0]
	q.pending = q.pending[1:]
	return d, nil
}
func (q *batchQueue) Finish(_ context.Context, d event.Delivery, _ time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.done[d.Owner]++
	return nil
}
func TestFreezeBatch(t *testing.T) {
	for _, text := range []string{"求帮助", "123", "别走啊"} {
		if s.ShortNoise(text) {
			t.Fatal(text)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		g, d, fast, strong, audit := fixture(t)
		g.opts.Direct = func(e event.Event) bool { return e.AddresseeID != "" }
		g.opts.Read = func(_ context.Context, d event.Delivery) (Snapshot, error) {
			return Snapshot{Seq: 1, PeerSeq: 1, Direct: g.opts.Direct(d.Event)}, nil
		}
		q := &batchQueue{start: time.Now(), done: map[string]int{}}
		for i, group := range []string{"a", "a", "b", "b", "c", "d"} {
			x := d
			x.Event.Channel = event.ChannelQQ
			x.Event.ThreadID = "qq:group:" + group
			x.Owner = string(rune('a' + i))
			x.Event.ID = x.Owner
			x.Event.Text = "群消息" + x.Owner
			x.Event.ReceivedAt = q.start.Add(time.Duration(i) * time.Millisecond)
			if i == 4 {
				x.Event.AddresseeID = "bot"
				x.Event.ActorID = "peer"
			}
			if i == 5 {
				x.Event.ReceivedAt = q.start.Add(time.Second)
			}
			q.pending = append(q.pending, x)
		}
		if err := g.step(t.Context(), q, nil); err != nil {
			t.Fatal(err)
		}
		if len(q.pending) != 1 || len(q.done) != 5 || len(fast.calls) != 2 || len(strong.calls) != 3 {
			t.Fatal(len(q.pending), q.done, len(fast.calls), len(strong.calls))
		}
		for _, call := range fast.calls {
			if strings.Count(call.User, "群消息") != 2 || strings.Contains(call.User, "群消息a") != strings.Contains(call.User, "群消息b") {
				t.Fatal("跨群或遗漏")
			}
		}
		n := 0
		for _, row := range audit.items() {
			if row.Reason == "batched" {
				n++
			}
		}
		if n != 2 {
			t.Fatal(n)
		}
		time.Sleep(time.Second)
		if err := g.step(t.Context(), q, nil); err != nil || len(fast.calls) != 3 || len(strong.calls) != 4 || len(q.done) != 6 {
			t.Fatal(err, q.done, len(fast.calls), len(strong.calls))
		}
		for _, v := range q.done {
			if v != 1 {
				t.Fatal("重复完成")
			}
		}
	})
}
