package app

import (
	"context"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/room"
)

type blockedWarm struct {
	scene.Store
	entered chan struct{}
}

func (b blockedWarm) ListThreads(ctx context.Context, _ int) ([]scene.Thread, error) {
	close(b.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

type warmSink struct{}

func (warmSink) Submit(context.Context, attention.Opportunity, scene.Scene) error { return nil }

func TestA2WaitForWarm(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	b := inmem.New()
	block := blockedWarm{b.Scenes, make(chan struct{})}
	m, err := room.NewManager(room.Deps{Scenes: block, Projections: b.Scenes, Events: b.EventLog, Attention: b.Attention, Sink: warmSink{}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	a := &App{Room: m, Now: time.Now, startedDone: make(chan struct{}), warmDone: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, time.Hour) }()
	select {
	case <-block.entered:
	case <-ctx.Done():
		t.Fatal("未预热")
	}
	select {
	case <-a.Started():
		t.Error("预热中已放行")
	case <-time.After(30 * time.Millisecond):
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
