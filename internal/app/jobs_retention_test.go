package app

import (
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/runtime/jobs"
)

func TestRetentionJob(t *testing.T) {
	b := inmem.New()
	now := time.Now()
	a, err := NewDemo(t.Context(), DemoOptions{Backend: b, Now: func() time.Time { return now }, SelfID: "fish", SelfName: "鱼"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(t.Context())
	a.Config.Retention.ContextSnapshotDays = 7
	if err := b.Contexts.SaveSnapshot(t.Context(), corecontext.Snapshot{ID: "old", CreatedAt: now.Add(-8 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := a.handleCleanupJob(t.Context(), jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Contexts.GetSnapshot(t.Context(), "old"); !errors.Is(err, corecontext.ErrNotFound) {
		t.Fatalf("过期快照未删除 %v", err)
	}
}
