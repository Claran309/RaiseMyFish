package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

func TestDMRouterRechecksSourceAgeBeforePlatformSend(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	log := inmem.New().EventLog
	router := newChannelRouter([]channel.Channel{&fakeChannel{name: event.ChannelDM}}, log, func() time.Time { return now })
	for _, item := range []struct {
		id  string
		at  time.Time
		old bool
	}{
		{"restored", now.Add(-24 * time.Hour), true},
		{"recent", now.Add(-time.Minute), false},
	} {
		_, err := log.Append(ctx, event.MarkDMInboundEligible(event.Event{
			ID: item.id, DedupeKey: item.id, Channel: event.ChannelDM, ThreadID: "dm:fish:u1",
			ActorID: "u1", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "测试私信", OccurredAt: item.at, ReceivedAt: now,
		}, "fish", "u1", item.id))
		if err != nil {
			t.Fatal(err)
		}
		_, err = router.Send(ctx, action.Action{Proposal: action.Proposal{
			Channel: event.ChannelDM, ThreadID: "dm:fish:u1", AddresseeID: "u1", ReplyToEventID: item.id,
		}})
		var blocked *action.Error
		if item.old {
			if !errors.As(err, &blocked) || blocked.Code != "stale_dm_before_send" || !blocked.Permanent {
				t.Fatalf("恢复到投递阶段的旧动作应在平台调用前结束：%v", err)
			}
		} else if err == nil || err.Error() != "not used" {
			t.Fatalf("近期私信应到达测试发送器：%v", err)
		}
	}
}

func TestChannelFailureIsIsolatedAndReconnects(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	flaky := &fakeChannel{name: event.ChannelLive, failuresLeft: 2}
	stable := &fakeChannel{name: event.ChannelDM}
	a.Channels = []channel.Channel{flaky, stable}
	a.ChannelRetryMin = 5 * time.Millisecond
	a.ChannelRetryMax = 20 * time.Millisecond
	a.ChannelHealthEvery = 5 * time.Millisecond
	runCtx, cancel := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- a.Run(runCtx, time.Hour) }()
	defer func() {
		cancel()
		if err := <-runDone; err != nil {
			t.Errorf("Run 退出错误：%v", err)
		}
		_ = a.Close(ctx)
	}()

	waitFor(t, 2*time.Second, func() bool {
		flakyState := a.runtime().status(event.ChannelLive)
		stableState := a.runtime().status(event.ChannelDM)
		return flakyState.Status == "active" && flakyState.Reconnects >= 2 && stableState.Status == "active"
	})
	if flaky.StartCalls() < 3 || stable.StartCalls() < 1 {
		t.Fatalf("通道应独立重试：flaky=%d stable=%d", flaky.StartCalls(), stable.StartCalls())
	}
	waitFor(t, 2*time.Second, func() bool {
		audits, err := a.Stores.Audit.ListAudit(ctx, 20)
		if err != nil {
			return false
		}
		var failed, recovered bool
		for _, entry := range audits {
			failed = failed || entry.Action == "channel_failed"
			recovered = recovered || entry.Action == "channel_recovered"
		}
		return failed && recovered
	})
	audits, err := a.Stores.Audit.ListAudit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	var failed, recovered bool
	for _, entry := range audits {
		failed = failed || entry.Action == "channel_failed"
		recovered = recovered || entry.Action == "channel_recovered"
	}
	if !failed || !recovered {
		t.Fatalf("通道故障/恢复必须审计：%+v", audits)
	}
}

func TestDBReadinessFailureFailsFast(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 10, 10, 0, 0, time.UTC)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.ReadyEvery = 10 * time.Millisecond
	a.Ready = func(context.Context) error { return errors.New("database unavailable") }
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- a.Run(runCtx, time.Hour) }()
	select {
	case err := <-runDone:
		if err == nil || !strings.Contains(err.Error(), "健康检查失败") {
			t.Fatalf("DB 健康检查失败应 fail fast：%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DB 健康检查失败未在期限内退出")
	}
	_ = a.Close(ctx)
}

type fakeChannel struct {
	mu           sync.Mutex
	name         event.Channel
	failuresLeft int
	startCalls   int
	running      bool
}

func (c *fakeChannel) Name() event.Channel { return c.name }

func (c *fakeChannel) Start(ctx context.Context, _ event.Ingestor) error {
	c.mu.Lock()
	c.startCalls++
	fail := c.failuresLeft > 0
	if fail {
		c.failuresLeft--
	}
	if !fail {
		c.running = true
	}
	c.mu.Unlock()
	if fail {
		return errors.New("fake channel start failure")
	}
	<-ctx.Done()
	c.mu.Lock()
	c.running = false
	c.mu.Unlock()
	return nil
}

func (c *fakeChannel) Send(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{}, errors.New("not used")
}

func (c *fakeChannel) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{}, errors.New("not used")
}

func (c *fakeChannel) Health() channel.Health {
	c.mu.Lock()
	defer c.mu.Unlock()
	return channel.Health{OK: c.running, Running: c.running}
}

func (c *fakeChannel) Close() error { return nil }

func (c *fakeChannel) StartCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.startCalls
}

var _ channel.Channel = (*fakeChannel)(nil)
