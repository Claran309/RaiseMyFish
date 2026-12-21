package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	pg "RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	gate "RaiseMyFish/internal/runtime/silence"
)

type gateModel struct{}

func (gateModel) Generate(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
	if r.Purpose == "gate_fast" {
		return reasoner.Response{Text: `{"action":"SPEAK","proposition":"今晚有流星","utility_score":0.9}`}, nil
	}
	return reasoner.Response{Text: "一起看看今晚的流星吧！"}, nil
}

// 主动屏蔽通知，验证真实数据库空轮询后仍能捞到事件。
type quietQueue struct {
	*pg.ShadowStore
	ready chan struct{}
}

func (q quietQueue) Listen(ctx context.Context, _ chan<- struct{}) error {
	<-ctx.Done()
	return ctx.Err()
}

func (q quietQueue) NextDue(ctx context.Context) (time.Time, error) {
	at, err := q.ShadowStore.NextDue(ctx)
	select {
	case q.ready <- struct{}{}:
	default:
	}
	return at, err
}

func TestPG17SilentPipelinePoll(t *testing.T) {
	store, s := openSingleConnIsolatedPGForRLS(t)
	a := pg.NewGateAudit(store.DB)
	defer a.Close()
	g, err := gate.New(gate.Options{Fast: gateModel{}, Strong: gateModel{}, Store: s, Audit: a, Read: func(context.Context, event.Delivery) (gate.Snapshot, error) {
		return gate.Snapshot{Seq: 1, System: "静态人格"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	q := quietQueue{s, make(chan struct{}, 1)}
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx, q, nil) }()
	wait := func() {
		select {
		case <-q.ready:
		case err := <-done:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wait()
	e := event.Event{ID: "evt-meteor", Scope: event.ScopeRoom, Channel: event.ChannelLive, Text: "星星真亮", ThreadID: "星河夜航"}
	if _, err := store.Events.AppendQueued(ctx, "", e); err == nil {
		t.Fatal("无归属应回滚")
	}
	if _, err := store.Events.Get(ctx, e.ID); !errors.Is(err, event.ErrNotFound) {
		t.Fatal("队列写入失败却保留了事件", err)
	}
	if res, err := store.Events.AppendQueued(ctx, "海盐泡芙", e); err != nil || !res.Inserted {
		t.Fatal(err)
	}
	wait()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := store.DB.Raw("SELECT count(*) FROM gate_decision_log WHERE shadow_mode AND event_id=?", e.ID).Row().Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
}
