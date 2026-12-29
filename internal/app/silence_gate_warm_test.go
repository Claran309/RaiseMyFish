package app

import (
	"context"
	"errors"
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

type warmFailActionStore struct {
	action.Ledger
	recent func(context.Context, time.Time, time.Time, int) ([]action.Action, error)
}

func (s warmFailActionStore) RecentAcknowledged(ctx context.Context, from, to time.Time, limit int) ([]action.Action, error) {
	return s.recent(ctx, from, to, limit)
}

func TestRunContinuesWhenWarmAcknowledgedFailsOrTimesOut(t *testing.T) {
	cases := []struct {
		name       string
		wantDetail string
		recent     func(context.Context, time.Time, time.Time, int) ([]action.Action, error)
	}{
		{
			name:       "query_error",
			wantDetail: "query_error",
			recent: func(context.Context, time.Time, time.Time, int) ([]action.Action, error) {
				return nil, errors.New("db transient error")
			},
		},
		{
			name:       "timeout",
			wantDetail: "timeout",
			recent: func(ctx context.Context, _, _ time.Time, _ int) ([]action.Action, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			now := time.Now().UTC()
			b := inmem.New()
			a, err := NewDemo(ctx, DemoOptions{Backend: b, Now: func() time.Time { return now }, SelfID: "fish", SelfName: "鱼"})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close(t.Context())
			a.Stores.Actions = warmFailActionStore{Ledger: b.Actions, recent: tc.recent}
			a.warmAckTimeout = 25 * time.Millisecond

			done := make(chan error, 1)
			go func() { done <- a.Run(ctx, time.Hour) }()
			select {
			case <-a.Started():
			case err := <-done:
				t.Fatalf("预热降级不应阻断启动：%v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("退出异常：%v", err)
			}
			if len(a.startupActions) != 0 {
				t.Fatalf("降级后 startupActions 应为空：%d", len(a.startupActions))
			}
			audits, err := a.Stores.Audit.ListAudit(t.Context(), 10)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, item := range audits {
				if item.Action == "startup.warm_actions_degraded" && item.Detail == tc.wantDetail {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("缺少脱敏降级审计（期望 %q）：%+v", tc.wantDetail, audits)
			}
		})
	}
}
