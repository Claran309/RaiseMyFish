package silence

import (
	"context"
	"time"

	"RaiseMyFish/internal/core/event"
)

type Store interface {
	Load(context.Context, Room) (Budget, error)
	Reserve(context.Context, Room, time.Time, int64, int64) (Budget, bool, error)
	RecordDirect(context.Context, Room, time.Time, int64, int64) (Budget, error)
	Feedback(context.Context, Room, time.Time, bool) (Budget, error)
}

type Decision struct {
	ID, Owner, Stage, Action, Reason string
	Domain                           event.Domain
	Scope                            event.Scope
	Room                             Room
	Utility                          float64
	Shadow                           bool
	Latency                          time.Duration
}
type Audit interface{ Record(Decision) bool }
