package inmem

import (
	"context"
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
)

// 内存门控审计由应用层独立维护，后端仅保存快照和尝试。
func (b *Backend) CleanupBatch(ctx context.Context, snapshot, _, attempt time.Time, limit int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	limit = min(500, max(0, limit))
	b.DB.mu.Lock()
	defer b.DB.mu.Unlock()
	snaps, tries := 0, 0
	for id, v := range b.DB.snapshots {
		if snaps >= limit {
			break
		}
		if v.CreatedAt.Before(snapshot) {
			delete(b.DB.snapshots, id)
			snaps++
		}
	}
	b.DB.attempts = slices.DeleteFunc(b.DB.attempts, func(d action.Attempt) bool {
		a := b.DB.actions[d.ActionID]
		if tries >= limit || !a.Status.Terminal() || d.FinishedAt == nil || !d.StartedAt.Before(attempt) || !d.FinishedAt.Before(attempt) || !a.CreatedAt.Before(attempt) || !a.UpdatedAt.Before(attempt) {
			return false
		}
		for _, at := range []*time.Time{a.CommittedAt, a.SentAt, a.AckedAt, a.NextRetryAt} {
			if at != nil && !at.Before(attempt) {
				return false
			}
		}
		tries++
		return true
	})
	return max(snaps, tries), nil
}

func (l *ActionLedger) RecentAcknowledged(ctx context.Context, since, until time.Time, limit int) ([]action.Action, error) {
	limit = min(512, max(limit, 0))
	out := make([]action.Action, 0, limit+1)
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	for _, a := range l.db.actions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !a.Said() || !a.AckedAt.After(since) || a.AckedAt.After(until) {
			continue
		}
		i, _ := slices.BinarySearchFunc(out, a, func(x, y action.Action) int {
			if c := x.AckedAt.Compare(*y.AckedAt); c != 0 {
				return c
			}
			return strings.Compare(x.ID, y.ID)
		})
		out = slices.Insert(out, i, a)
		if len(out) > limit {
			out = slices.Delete(out, 0, 1)
		}
	}
	return out, nil
}
