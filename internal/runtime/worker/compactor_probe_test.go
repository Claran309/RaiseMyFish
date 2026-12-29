package worker

import (
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/toolruntime"
	"go.uber.org/zap"
)

func TestCompactionProbe(t *testing.T) {
	for _, tc := range []struct {
		name           string
		elapsed        time.Duration
		tokens         int
		wantProbe, low bool
	}{
		{"冷却中", 6*time.Hour - time.Second, 7999, false, false},
		{"冷却到期", 6 * time.Hour, 100, true, false},
		{"增量到线", time.Minute, 8000, true, false},
		{"低收益长尾", time.Minute, 9000, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			b := inmem.New()
			now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
			p := Pool{deps: Deps{Now: func() time.Time { return now }, Logger: zap.NewNop(), Events: b.EventLog, Temporal: b.Shadow(), Compactions: inmem.NewRuntimeStore(b.Shadow()), CompactionTailTurns: 14, CompactionSoftWatermark: 28000, MaxPromptTokens: 32000, SummaryModel: foldModel{text: "{\"Summary\":\"短\"}"}}, compactor: &compactor{jobs: make(chan compactJob, 2)}}
			r := c.Request{ThreadID: "qq:group:test", Audience: event.Audience{ThreadID: "qq:group:test", Channel: event.ChannelQQ, ActorID: "peer"}, SelfID: "fish"}
			r.Scene = scene.New(scene.Thread{ID: r.ThreadID, Channel: event.ChannelQQ})
			add := func(tokens int) {
				t.Helper()
				a, err := b.EventLog.Append(ctx, event.Event{Channel: event.ChannelQQ, ThreadID: r.ThreadID, ActorID: "peer", Kind: event.KindMessage, Scope: event.ScopeRoom, Text: strings.Repeat("字", 2*(tokens-2)), OccurredAt: now})
				if err != nil {
					t.Fatal(err)
				}
				r.EventSeq = a.Event.Seq
				r.Scene = scene.Apply(r.Scene, a.Event, "fish")
			}
			add(3)
			u, k, err := toolruntime.RuntimeAudience(ctx, p.deps.Temporal, r)
			if err != nil {
				t.Fatal(err)
			}
			prev := c.CompactionSnapshot{RuntimeKey: k, ID: "old", StartSeq: r.EventSeq, EndSeq: r.EventSeq, ThrashCount: 3, CreatedAt: now.Add(-tc.elapsed), SummaryText: strings.Repeat("旧", 200), CompactedTokenCount: 100}
			if tc.low {
				p.deps.SummaryModel = nil
			}
			if err := p.deps.Compactions.SaveCompaction(ctx, u, prev); err != nil {
				t.Fatal(err)
			}
			for range 14 {
				add(4)
			}
			add(tc.tokens - 14*4)
			p.prepareHistory(ctx, &r)
			p.scheduleCompaction(r, c.Snapshot{})
			p.scheduleCompaction(r, c.Snapshot{})
			if !tc.wantProbe {
				if len(p.compactor.jobs) != 0 {
					t.Fatal("冷却期误调度")
				}
				if err := p.compact(ctx, compactJob{req: r, fixed: 30000}); err != nil {
					t.Fatal(err)
				}
				p.prepareHistory(ctx, &r)
				if r.Compaction.ID != prev.ID {
					t.Fatal("后台绕过冷却")
				}
				return
			}
			if len(p.compactor.jobs) != 1 {
				t.Fatalf("试探调度次数 %d", len(p.compactor.jobs))
			}
			j := <-p.compactor.jobs
			p.compactOne(ctx, j)
			p.prepareHistory(ctx, &r)
			x := r.Compaction
			if x.EndSeq != prev.EndSeq+1 || !x.CreatedAt.Equal(now) {
				t.Fatalf("快照未刷新 %d %v", x.EndSeq, x.CreatedAt)
			}
			if !tc.low {
				if x.ThrashCount != 0 {
					t.Fatal("未恢复")
				}
				return
			}
			if x.ThrashCount < 3 {
				t.Fatal("低收益误恢复")
			}
			add(4)
			p.scheduleCompaction(r, c.Snapshot{})
			if len(p.compactor.jobs) != 0 {
				t.Fatal("重复计入已试探的长尾")
			}
			if err := p.compact(ctx, compactJob{req: r, fixed: 30000}); err != nil {
				t.Fatal(err)
			}
			p.prepareHistory(ctx, &r)
			if r.Compaction.ID != x.ID {
				t.Fatal("后台重复试探")
			}
			add(7996)
			p.scheduleCompaction(r, c.Snapshot{})
			if len(p.compactor.jobs) != 1 {
				t.Fatal("新一轮增量未放行")
			}
		})
	}
}
