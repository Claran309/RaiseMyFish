package inmem

import (
	"context"
	"sort"
	"time"

	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/social"
)

// SceneStore 实现 scene.Store，并在保存快照时同步结构化事实。
type SceneStore struct {
	db      *database
	backend *Backend
}

// EnsureThread 注册线程。
func (s *SceneStore) EnsureThread(ctx context.Context, t scene.Thread) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if existing, ok := s.db.threads[t.ID]; ok {
		if t.Title != "" {
			existing.Title = t.Title
		}
		if t.RoomID != "" {
			existing.RoomID = t.RoomID
		}
		if t.PeerID != "" {
			existing.PeerID = t.PeerID
		}
		existing.UpdatedAt = t.UpdatedAt
		s.db.threads[t.ID] = existing
		return nil
	}
	s.db.threads[t.ID] = t
	return nil
}

// Load 读取场景快照。
func (s *SceneStore) Load(ctx context.Context, threadID string) (scene.Scene, error) {
	if err := ctx.Err(); err != nil {
		return scene.Scene{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	got, ok := s.db.scenes[threadID]
	if !ok {
		return scene.Scene{}, scene.ErrNotFound
	}
	return scene.Clone(got), nil
}

// Save 以乐观版本保存场景，并同步称呼/边界/承诺/社会观察。
func (s *SceneStore) Save(ctx context.Context, next scene.Scene, expectedVersion int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	return s.saveLocked(next, expectedVersion)
}

func (s *SceneStore) saveLocked(next scene.Scene, expectedVersion int64) error {
	currentVersion := int64(0)
	if current, ok := s.db.scenes[next.ThreadID]; ok {
		currentVersion = current.Version
	}
	if expectedVersion != currentVersion {
		return scene.ErrVersionConflict
	}
	s.db.scenes[next.ThreadID] = scene.Clone(next)
	s.db.aliases[next.ThreadID] = nil
	for _, alias := range next.Aliases {
		bucket := s.db.aliases[alias.ThreadID]
		replaced := false
		for i := range bucket {
			if bucket[i].ID == alias.ID {
				bucket[i] = alias
				replaced = true
				break
			}
		}
		if !replaced {
			bucket = append(bucket, alias)
		}
		s.db.aliases[alias.ThreadID] = bucket
	}
	s.db.boundaries[next.ThreadID] = append([]self.Boundary(nil), next.Boundaries...)
	s.db.commitments[next.ThreadID] = append([]self.Commitment(nil), next.Commitments...)
	s.db.social[next.ThreadID] = append([]social.Observation(nil), next.Social...)
	if t, ok := s.db.threads[next.ThreadID]; ok {
		if next.AsOf.After(t.UpdatedAt) {
			t.UpdatedAt = next.AsOf
		}
		s.db.threads[next.ThreadID] = t
	}
	return nil
}

// ListThreads 返回最近更新的线程。
func (s *SceneStore) ListThreads(ctx context.Context, limit int) ([]scene.Thread, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]scene.Thread, 0, len(s.db.threads))
	for _, t := range s.db.threads {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SocialStore 实现 social.Store。
type SocialStore struct{ db *database }

// RecentObservations 返回最近社会观察。
func (s *SocialStore) RecentObservations(ctx context.Context, threadID string, since time.Time, limit int) ([]social.Observation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	all := s.db.social[threadID]
	out := make([]social.Observation, 0, limit)
	for _, o := range all {
		if !since.IsZero() && o.WindowEnd.Before(since) {
			continue
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WindowEnd.Before(out[j].WindowEnd) })
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// SaveObservations 替换指定线程的社会观察。
func (s *SocialStore) SaveObservations(ctx context.Context, observations []social.Observation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	grouped := map[string][]social.Observation{}
	for _, o := range observations {
		grouped[o.ThreadID] = append(grouped[o.ThreadID], o)
	}
	for threadID, values := range grouped {
		s.db.social[threadID] = append([]social.Observation(nil), values...)
	}
	return nil
}
