package inmem

import (
	"context"
	"sort"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
)

// InjectionStore 实现 corecontext.InjectionStore。
type InjectionStore struct{ db *database }

// SaveInjection 保存或更新临时注入。
func (s *InjectionStore) SaveInjection(ctx context.Context, inj corecontext.TemporaryInjection) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if previous, exists := s.db.injections[inj.ID]; exists {
		if previous.RevokedAt != nil || inj.UpdatedAt.Before(previous.UpdatedAt) {
			return corecontext.ErrInjectionConflict
		}
		if version, ok := previous.ClosedVersion(inj.UpdatedAt, "edited"); ok {
			s.db.injectionHistory = append(s.db.injectionHistory, version)
		}
	}
	s.db.injections[inj.ID] = inj
	return nil
}

// GetInjection 返回单条临时注入。
func (s *InjectionStore) GetInjection(ctx context.Context, id string) (corecontext.TemporaryInjection, error) {
	if err := ctx.Err(); err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	inj, ok := s.db.injections[id]
	if !ok {
		return corecontext.TemporaryInjection{}, corecontext.ErrInjectionNotFound
	}
	return inj, nil
}

// ListActiveInjections 返回指定线程在指定时刻生效中的临时注入，按创建时间升序。
func (s *InjectionStore) ListActiveInjections(ctx context.Context, threadID string, now time.Time) ([]corecontext.TemporaryInjection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return []corecontext.TemporaryInjection{}, nil
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]corecontext.TemporaryInjection, 0)
	for _, inj := range s.db.injections {
		if inj.ThreadID == threadID && inj.ActiveAt(now) {
			out = append(out, inj)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// ListInjections 返回所有或按线程过滤的临时注入，按更新时间倒序。
func (s *InjectionStore) ListInjections(ctx context.Context, threadID string, limit int) ([]corecontext.TemporaryInjection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	threadID = strings.TrimSpace(threadID)
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]corecontext.TemporaryInjection, 0, len(s.db.injections))
	for _, inj := range s.db.injections {
		if threadID != "" && inj.ThreadID != threadID {
			continue
		}
		out = append(out, inj)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// RevokeInjection 立即撤回临时注入。
func (s *InjectionStore) RevokeInjection(ctx context.Context, id string, at time.Time) (corecontext.TemporaryInjection, error) {
	if err := ctx.Err(); err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	if at.IsZero() {
		at = s.db.currentTime()
	}
	at = at.UTC()
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	inj, ok := s.db.injections[id]
	if !ok {
		return corecontext.TemporaryInjection{}, corecontext.ErrInjectionNotFound
	}
	if inj.RevokedAt == nil {
		if version, exists := inj.ClosedVersion(at, "revoked"); exists {
			s.db.injectionHistory = append(s.db.injectionHistory, version)
		}
		inj.RevokedAt = &at
		inj.UpdatedAt = at
	}
	s.db.injections[id] = inj
	return inj, nil
}

// ListInjectionHistory 查询指定线程已结束的注入版本。
func (s *InjectionStore) ListInjectionHistory(ctx context.Context, threadID string, now time.Time, limit int) ([]corecontext.InjectionVersion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	threadID = strings.TrimSpace(threadID)
	out := []corecontext.InjectionVersion{}
	if threadID == "" {
		return out, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if now.IsZero() {
		now = s.db.currentTime()
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	for _, version := range s.db.injectionHistory {
		if version.ThreadID == threadID && !version.EndedAt.After(now) {
			out = append(out, version)
		}
	}
	for _, inj := range s.db.injections {
		if inj.ThreadID == threadID && inj.RevokedAt == nil && !inj.ExpiresAt.After(now) {
			if version, ok := inj.ClosedVersion(inj.ExpiresAt, "expired"); ok {
				out = append(out, version)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EndedAt.Equal(out[j].EndedAt) {
			return out[i].InjectionID > out[j].InjectionID
		}
		return out[i].EndedAt.After(out[j].EndedAt)
	})
	return out[:min(len(out), limit)], nil
}

var _ corecontext.InjectionStore = (*InjectionStore)(nil)
