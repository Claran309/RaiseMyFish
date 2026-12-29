package worker

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/toolruntime"
	"testing"
	"time"
)

func TestH1ShortTurns(t *testing.T) {
	b := inmem.New()
	ctx := t.Context()
	p := Pool{deps: Deps{Now: time.Now, Events: b.EventLog, Temporal: b.Shadow(), Compactions: inmem.NewRuntimeStore(b.Shadow()), CompactionSoftWatermark: 28000, CompactionTailTurns: 14, MaxPromptTokens: 32000, SummaryModel: foldModel{text: "{\"Summary\":\"短聊\"}"}}, compactor: &compactor{jobs: make(chan compactJob, 1)}}
	r := c.Request{ThreadID: "qq:group:test", Audience: event.Audience{ThreadID: "qq:group:test", Channel: event.ChannelQQ, ActorID: "peer"}, SelfID: "fish"}
	r.Scene = scene.New(scene.Thread{ID: r.ThreadID, Channel: event.ChannelQQ})
	for i := 1; i <= 125; i++ {
		a, err := b.EventLog.Append(ctx, event.Event{Channel: event.ChannelQQ, ThreadID: r.ThreadID, ActorID: "peer", Kind: event.KindMessage, Scope: event.ScopeRoom, Text: "短句", OccurredAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		r.EventSeq = a.Event.Seq
		r.Scene = scene.Apply(r.Scene, a.Event, "fish")
		p.scheduleCompaction(r, c.Snapshot{})
		if i == 80 && len(p.compactor.jobs) != 1 {
			t.Error("未触发压缩")
		}
	}
	if len(r.Scene.Recent) != 125 {
		t.Error("过早淘汰")
	}
	select {
	case j := <-p.compactor.jobs:
		if err := p.compact(ctx, j); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("未调度")
	}
	u, k, err := toolruntime.RuntimeAudience(ctx, p.deps.Temporal, r)
	if err != nil {
		t.Fatal(err)
	}
	x, ok, err := p.deps.Compactions.LatestCompaction(ctx, u, k)
	if err != nil || !ok || x.EndSeq == 0 {
		t.Fatal(ok, err)
	}
}
