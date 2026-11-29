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
		inj.RevokedAt = &at
	}
	inj.UpdatedAt = at
	s.db.injections[id] = inj
	return inj, nil
}

var _ corecontext.InjectionStore = (*InjectionStore)(nil)
