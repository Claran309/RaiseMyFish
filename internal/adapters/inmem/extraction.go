package inmem

import (
	"context"
	"sort"
	"time"

	"RaiseMyFish/internal/core/memory"
)

// LoadMemoryExtractSeq 读取事件提炼游标。
func (s *MemoryStore) LoadMemoryExtractSeq(ctx context.Context, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	return s.db.extractCursor[key], nil
}

// SaveMemoryExtractSeq 推进提炼游标。
func (s *MemoryStore) SaveMemoryExtractSeq(ctx context.Context, key string, seq int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.extractCursor[key] = seq
	return nil
}

// ListRecentByOwner 返回用户近期长期记忆。
func (s *MemoryStore) ListRecentByOwner(ctx context.Context, ownerID string, since time.Time, limit int) ([]memory.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]memory.Item, 0)
	for _, item := range s.db.memories {
		if item.OwnerID != ownerID || item.Status != memory.StatusActive || item.UpdatedAt.Before(since) {
			continue
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

var _ memory.ExtractionCursorStore = (*MemoryStore)(nil)
var _ memory.OwnerTimeline = (*MemoryStore)(nil)
