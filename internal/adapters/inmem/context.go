package inmem

import (
	"context"
	"sort"

	corecontext "RaiseMyFish/internal/core/context"
)

// ContextStore 实现 context.Store。
type ContextStore struct{ db *database }

// SaveSnapshot 保存上下文快照。
func (s *ContextStore) SaveSnapshot(ctx context.Context, snapshot corecontext.Snapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if _, exists := s.db.snapshots[snapshot.ID]; exists {
		return corecontext.ErrSnapshotExists
	}
	s.db.snapshots[snapshot.ID] = snapshot
	return nil
}

// GetSnapshot 返回上下文快照。
func (s *ContextStore) GetSnapshot(ctx context.Context, id string) (corecontext.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return corecontext.Snapshot{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	snapshot, ok := s.db.snapshots[id]
	if !ok {
		return corecontext.Snapshot{}, corecontext.ErrNotFound
	}
	return snapshot, nil
}

// ListSnapshots 返回线程最近快照。
func (s *ContextStore) ListSnapshots(ctx context.Context, threadID string, limit int) ([]corecontext.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]corecontext.Snapshot, 0)
	for _, snapshot := range s.db.snapshots {
		if threadID == "" || snapshot.ThreadID == threadID {
			out = append(out, snapshot)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
