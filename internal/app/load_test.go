package app

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/room"
	"RaiseMyFish/internal/runtime/worker"
	"go.uber.org/zap"
)

func TestLoad600UsesRealRoomManagerAndWorkerPool(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 14, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backend := newTestBackend(now)
	sender := newLoadSender(3 * time.Millisecond)
	metrics := obs.NewMetrics(4096)
	persona := demoPersona()
	state, err := self.NewStateService(backend.Self, clock)
	if err != nil {
		t.Fatal(err)
	}
	actionPolicy := policy.DefaultActionPolicy()
	actionPolicy.AutoApproveLive = true
	dispatcher, err := action.NewDispatcher(backend.Actions, sender, actionPolicy, clock)
	if err != nil {
		t.Fatal(err)
	}
	factGuard := &operator.FactGuard{SelfID: "fish", Presence: backend.Self, Events: backend.EventLog, Now: clock}
	providers := contextproviders.All(contextproviders.Deps{
		Persona: persona, SelfID: "fish", Self: backend.Self, Memory: backend.Memory,
		FactGuard: factGuard, Now: clock,
	})
	compiler, err := corecontext.NewCompiler(providers, nil, 3000, clock)
	if err != nil {
		t.Fatal(err)
	}
	sink := &lateSink{}
	manager, err := room.NewManager(room.Deps{
		Events: backend.EventLog, Scenes: backend.Scenes, Self: backend.Self, Memory: backend.Memory,
		State: state, Attention: backend.Attention, Sink: sink, Metrics: metrics,
		Logger: zap.NewNop(), Clock: clock,
		Options: room.Options{
			SelfID: "fish", SelfName: "鱼", ActorQueue: 4096, AttentionMax: 12, OverloadQueue: 4,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	ingestor := &lateIngestor{manager: manager}
	fake := llm.NewFake(llm.RuleReplier(nil, "在。"))
	pool, err := worker.New(ctx, worker.Deps{
		Persona: persona, Compiler: compiler, Contexts: backend.Contexts, Events: backend.EventLog,
		Attention: backend.Attention, Dispatcher: dispatcher, Ingest: ingestor, Reasoner: fake,
		SelfID: "fish", SelfName: "鱼", Workers: 4, Queue: 4, Metrics: metrics,
		Logger: zap.NewNop(), Now: time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	sink.set(pool)

	start := time.Now()
	for i := 0; i < 600; i++ {
		at := now.Add(time.Duration(i) * time.Millisecond)
		if _, err := manager.Ingest(ctx, event.Event{
			ID: fmt.Sprintf("load-real-%d", i), ThreadID: "room-load-real",
			Channel: event.ChannelLive, ActorID: fmt.Sprintf("u-%02d", i%60),
			ActorName: fmt.Sprintf("观众%02d", i%60), AddresseeID: "fish",
			Kind: event.KindMessage, Text: fmt.Sprintf("第%d条消息", i), Salience: 1,
			OccurredAt: at, ReceivedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.Wait(ctx, "room-load-real"); err != nil {
		t.Fatal(err)
	}
	maxQueue := 0
	opportunities, deferred, dropped, busy := 0, 0, 0, 0
	for tick := 0; tick < 20; tick++ {
		result, err := manager.Evaluate(ctx, now.Add(time.Duration(tick*9)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		opportunities += result.Opportunities
		deferred += result.Deferred
		dropped += result.Dropped
		busy += result.Busy
		if depth := pool.QueueDepth(); depth > maxQueue {
			maxQueue = depth
		}
		if tick == 0 {
			t.Logf("room=%T worker=%T", manager, pool)
		}
	}
	for tick := 20; tick < 60; tick++ {
		result, err := manager.Evaluate(ctx, now.Add(time.Duration(tick*9)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		opportunities += result.Opportunities
		deferred += result.Deferred
		dropped += result.Dropped
		busy += result.Busy
		if depth := pool.QueueDepth(); depth > maxQueue {
			maxQueue = depth
		}
		if err := pool.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if result.Opportunities == 0 && result.Busy == 0 && result.Examined == 0 {
			break
		}
	}
	if err := pool.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	stats := sender.Stats()
	snapshot := metrics.Snapshot()
	latency := snapshot.Latency["reply_end_to_end"]
	if stats.Duplicates != 0 {
		t.Fatalf("不得重复发送：%+v", stats)
	}
	if maxQueue > 4 {
		t.Fatalf("worker 队列越界：%d", maxQueue)
	}
	if busy == 0 && deferred+dropped == 0 && stats.Sent == opportunities {
		t.Fatalf("队列满时必须明确 defer/busy/drop：opportunities=%d sent=%d", opportunities, stats.Sent)
	}
	if sender.MaxPerUser() != 1 {
		t.Fatalf("同一用户必须串行，实际并发峰值=%d", sender.MaxPerUser())
	}
	if sender.MaxActive() < 2 {
		t.Fatalf("跨用户应并行，实际全局并发峰值=%d", sender.MaxActive())
	}
	if latency.N == 0 || latency.P50 <= 0 || latency.P95 <= 0 {
		t.Fatalf("缺少延迟样本：%+v", latency)
	}
	if pool.Inflight() != 0 {
		t.Fatalf("压测结束后不应有未完成生成：%d", pool.Inflight())
	}
	t.Logf("600/min real room+worker: elapsed=%s sent=%d duplicate=%d opportunities=%d busy=%d deferred=%d dropped=%d max_queue=%d p50=%s p95=%s",
		time.Since(start), stats.Sent, stats.Duplicates, opportunities, busy, deferred, dropped,
		maxQueue, latency.P50, latency.P95)
}

type loadSender struct {
	base      *dryrun.Sender
	delay     time.Duration
	mu        sync.Mutex
	active    int
	maxActive int
	perUser   map[string]int
	maxPer    int
}

func newLoadSender(delay time.Duration) *loadSender {
	return &loadSender{base: dryrun.New(), delay: delay, perUser: map[string]int{}}
}

func (s *loadSender) Send(ctx context.Context, act action.Action) (action.Receipt, error) {
	s.mu.Lock()
	s.active++
	if s.active > s.maxActive {
		s.maxActive = s.active
	}
	s.perUser[act.AddresseeID]++
	if s.perUser[act.AddresseeID] > s.maxPer {
		s.maxPer = s.perUser[act.AddresseeID]
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.perUser[act.AddresseeID]--
		s.mu.Unlock()
	}()
	if s.delay > 0 {
		timer := time.NewTimer(s.delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return action.Receipt{}, ctx.Err()
		case <-timer.C:
		}
	}
	return s.base.Send(ctx, act)
}

func (s *loadSender) Verify(ctx context.Context, act action.Action) (action.Receipt, error) {
	return s.base.Verify(ctx, act)
}

func (s *loadSender) Stats() dryrun.Stats { return s.base.Stats() }

func (s *loadSender) MaxActive() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxActive
}

func (s *loadSender) MaxPerUser() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxPer
}

var _ action.Sender = (*loadSender)(nil)
