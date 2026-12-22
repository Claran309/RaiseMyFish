package inmem

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
)

var _ self.StateSnapshotStore = (*ShadowStore)(nil)

func cloneSnapshot(s self.StateSnapshot) self.StateSnapshot {
	if len(s.StateJSON) > 0 {
		s.StateJSON = append(json.RawMessage(nil), s.StateJSON...)
	}
	return s
}

// GetSnapshot 供受控后台生产者/消费者按确定性 key 读取快照。
func (s *ShadowStore) GetSnapshot(ctx context.Context, key string) (self.StateSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return self.StateSnapshot{}, err
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return self.StateSnapshot{}, self.ErrNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap, ok := s.selfSnapshots[key]
	if !ok {
		return self.StateSnapshot{}, self.ErrNotFound
	}
	return cloneSnapshot(snap), nil
}

// UpsertSnapshot 写入快照并在 state_hash 与作用域元数据未变化时零变更短路返回 Changed=false。
func (s *ShadowStore) UpsertSnapshot(ctx context.Context, snap self.StateSnapshot) (self.SnapshotSaveResult, error) {
	if err := ctx.Err(); err != nil {
		return self.SnapshotSaveResult{}, err
	}
	norm, err := snap.Normalize(s.outboxNow())
	if err != nil {
		return self.SnapshotSaveResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.selfSnapshots[norm.SnapshotKey]; ok {
		prevCopy := cloneSnapshot(prev)
		if prev.StateHash == norm.StateHash &&
			prev.Domain == norm.Domain &&
			prev.Scope == norm.Scope &&
			prev.OwnerPersonID == norm.OwnerPersonID &&
			prev.Channel == norm.Channel &&
			prev.ThreadID == norm.ThreadID {
			return self.SnapshotSaveResult{
				Snapshot: prevCopy,
				Changed:  false,
				Previous: &prevCopy,
			}, nil
		}
		s.selfSnapshots[norm.SnapshotKey] = cloneSnapshot(norm)
		return self.SnapshotSaveResult{
			Snapshot: cloneSnapshot(norm),
			Changed:  true,
			Previous: &prevCopy,
		}, nil
	}
	s.selfSnapshots[norm.SnapshotKey] = cloneSnapshot(norm)
	return self.SnapshotSaveResult{
		Snapshot: cloneSnapshot(norm),
		Changed:  true,
	}, nil
}

// CompareAndSwapSnapshot 仅在当前快照 state_hash 与 expectedHash 一致时原子更新，防止并发覆盖。
func (s *ShadowStore) CompareAndSwapSnapshot(ctx context.Context, expectedHash string, snap self.StateSnapshot) (self.SnapshotSaveResult, bool, error) {
	if err := ctx.Err(); err != nil {
		return self.SnapshotSaveResult{}, false, err
	}
	norm, err := snap.Normalize(s.outboxNow())
	if err != nil {
		return self.SnapshotSaveResult{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, exists := s.selfSnapshots[norm.SnapshotKey]
	if !exists {
		if expectedHash != "" {
			return self.SnapshotSaveResult{}, false, nil
		}
		s.selfSnapshots[norm.SnapshotKey] = cloneSnapshot(norm)
		return self.SnapshotSaveResult{Snapshot: cloneSnapshot(norm), Changed: true}, true, nil
	}
	prevCopy := cloneSnapshot(prev)
	if prev.StateHash != expectedHash {
		return self.SnapshotSaveResult{Snapshot: prevCopy, Changed: false, Previous: &prevCopy}, false, nil
	}
	if prev.StateHash == norm.StateHash &&
		prev.Domain == norm.Domain &&
		prev.Scope == norm.Scope &&
		prev.OwnerPersonID == norm.OwnerPersonID &&
		prev.Channel == norm.Channel &&
		prev.ThreadID == norm.ThreadID {
		return self.SnapshotSaveResult{Snapshot: prevCopy, Changed: false, Previous: &prevCopy}, true, nil
	}
	s.selfSnapshots[norm.SnapshotKey] = cloneSnapshot(norm)
	return self.SnapshotSaveResult{Snapshot: cloneSnapshot(norm), Changed: true, Previous: &prevCopy}, true, nil
}

// ListSnapshotsByDomain 供受控后台按域列举快照（按 updated_at DESC）。
func (s *ShadowStore) ListSnapshotsByDomain(ctx context.Context, domain event.Domain, limit int) ([]self.StateSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]self.StateSnapshot, 0)
	for _, snap := range s.selfSnapshots {
		if domain != "" && snap.Domain != domain {
			continue
		}
		out = append(out, cloneSnapshot(snap))
	}
	sortSnapshotsDesc(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListSnapshotsByPrefix 按 snapshot_key 升序分页扫描指定前缀快照，确保旧键永不被截断饿死。
func (s *ShadowStore) ListSnapshotsByPrefix(ctx context.Context, domain event.Domain, prefix, afterKey string, limit int) ([]self.StateSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]self.StateSnapshot, 0)
	for _, snap := range s.selfSnapshots {
		if domain != "" && snap.Domain != domain {
			continue
		}
		if !strings.HasPrefix(snap.SnapshotKey, prefix) || snap.SnapshotKey <= afterKey {
			continue
		}
		out = append(out, cloneSnapshot(snap))
	}
	slices.SortFunc(out, func(a, b self.StateSnapshot) int {
		return strings.Compare(a.SnapshotKey, b.SnapshotKey)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// GetVisibleSnapshot 在与 PG17 0021 FORCE RLS 对称的受众边界下读取快照。
func (s *ShadowStore) GetVisibleSnapshot(ctx context.Context, audience person.Audience, key string) (self.StateSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return self.StateSnapshot{}, err
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return self.StateSnapshot{}, self.ErrNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap, ok := s.selfSnapshots[key]
	if !ok {
		return self.StateSnapshot{}, self.ErrNotFound
	}
	verified := s.isVerifiedPrivateAudienceLocked(audience)
	if !self.SnapshotVisible(snap, audience, verified) {
		return self.StateSnapshot{}, self.ErrNotFound
	}
	return cloneSnapshot(snap), nil
}

// ListVisibleSnapshots 在与 PG17 0021 FORCE RLS 对称的受众边界下列举可见快照。
func (s *ShadowStore) ListVisibleSnapshots(ctx context.Context, audience person.Audience, domain event.Domain, limit int) ([]self.StateSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	verified := s.isVerifiedPrivateAudienceLocked(audience)
	out := make([]self.StateSnapshot, 0)
	for _, snap := range s.selfSnapshots {
		if domain != "" && snap.Domain != domain {
			continue
		}
		if !self.SnapshotVisible(snap, audience, verified) {
			continue
		}
		out = append(out, cloneSnapshot(snap))
	}
	sortSnapshotsDesc(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func sortSnapshotsDesc(list []self.StateSnapshot) {
	slices.SortFunc(list, func(a, b self.StateSnapshot) int {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.After(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.SnapshotKey, b.SnapshotKey)
	})
}
