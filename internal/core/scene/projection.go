package scene

import (
	"context"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
)

// Projection 是一个事件的场景快照及必须随快照提交的投影。
type Projection struct {
	Scene            Scene
	ExpectedVersion  int64
	Event            event.Event
	SelfID           string
	ApplyState       bool
	CountInteraction bool
	Facts            []memory.Item
}

// ProjectionStore 原子提交单个事件的全部投影，以场景版本做并发比较。
type ProjectionStore interface {
	CommitProjection(context.Context, Projection) error
	// PendingProjectionThreads 分页返回上界内仍有事件未提交的线程，按线程 ID 升序。
	PendingProjectionThreads(ctx context.Context, afterThreadID string, throughSeq int64, limit int) ([]Thread, error)
}
