package inmem

import (
	"context"
	"maps"
	"sort"
	"time"

	"RaiseMyFish/internal/core/perception"
)

// PerceptionStore 实现 perception.Store。
type PerceptionStore struct{ db *database }

// SaveObservation 幂等保存观察。
func (s *PerceptionStore) SaveObservation(ctx context.Context, o perception.Observation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	o = perception.Normalize(o)
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	items := s.db.observations[o.ThreadID]
	for i := range items {
		if items[i].ID == o.ID {
			items[i] = o
			s.db.observations[o.ThreadID] = items
			return nil
		}
	}
	s.db.observations[o.ThreadID] = append(items, o)
	return nil
}

// RecentObservations 返回线程近期观察。
func (s *PerceptionStore) RecentObservations(ctx context.Context, threadID string, since time.Time, limit int) ([]perception.Observation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	items := append([]perception.Observation(nil), s.db.observations[threadID]...)
	out := make([]perception.Observation, 0, len(items))
	for _, item := range items {
		if item.End.Before(since) {
			continue
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].End.Before(out[j].End) })
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// PublicVisualObservations 在限量前按线程、可见性和视觉模态过滤。
func (s *PerceptionStore) PublicVisualObservations(ctx context.Context, q perception.VisualQuery) ([]perception.Observation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if q.Limit <= 0 {
		return nil, nil
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	var matches []perception.Observation
	for _, o := range s.db.observations[q.ThreadID] {
		if o.PublicVisualFor(q.ThreadID) && (q.ID == "" || o.ID == q.ID) &&
			!o.End.Before(q.Since) && (q.Until.IsZero() || !o.End.After(q.Until)) {
			matches = append(matches, o)
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].End.Equal(matches[j].End) {
			return matches[i].ID > matches[j].ID
		}
		return matches[i].End.After(matches[j].End)
	})
	return matches[:min(len(matches), q.Limit)], nil
}

var _ perception.Store = (*PerceptionStore)(nil)

// LoadWatchPreferences 返回开关副本，供启动时恢复。
func (s *PerceptionStore) LoadWatchPreferences(ctx context.Context) (map[perception.Modality]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	return maps.Clone(s.db.watchPreferences), nil
}

// SaveWatchPreference 只修改指定的一路。
func (s *PerceptionStore) SaveWatchPreference(ctx context.Context, modality perception.Modality, enabled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := perception.ValidateWatchModality(modality); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.watchPreferences[modality] = enabled
	return nil
}

var _ perception.ModalityPreferences = (*PerceptionStore)(nil)
