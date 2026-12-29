package silence

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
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
