package app

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/memory"
)

type pendingFixture struct {
	*inmem.MemoryStore
	n int
}

func (p pendingFixture) PendingEmbeddings(context.Context, string, int) ([]memory.EmbeddingPending, error) {
	out := make([]memory.EmbeddingPending, p.n)
	for i := range out {
		out[i].ID = fmt.Sprint(i)
	}
	return out, nil
}

func TestQueuedBounds(t *testing.T) {
	b := inmem.New()
	now := time.Now()
	a := &App{Now: func() time.Time { return now }, Stores: Stores{Jobs: b.Jobs, Memory: pendingFixture{b.Memory, 1025}}, Embedder: &fakeEmbedder{}}
	if err := a.initJobs(); err != nil {
		t.Fatal(err)
	}
	if err := a.enqueuePendingEmbeddings(t.Context(), 1025); err != nil {
		t.Fatal(err)
	}
	if len(a.queuedJobs) != 1024 {
		t.Errorf("队列键 %d", len(a.queuedJobs))
	}
	now = now.Add(24 * time.Hour)
	a.Stores.Memory = pendingFixture{b.Memory, 1}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := a.enqueuePendingEmbeddings(t.Context(), 1); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(a.queuedJobs) != 1 {
		t.Errorf("过期后队列键 %d", len(a.queuedJobs))
	}
}
