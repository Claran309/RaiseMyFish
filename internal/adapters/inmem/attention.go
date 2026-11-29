package inmem

import (
	"context"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/core/attention"
)

// AttentionStore 实现 attention.Store。
type AttentionStore struct{ db *database }

// SaveOpportunity 幂等保存机会。
func (s *AttentionStore) SaveOpportunity(ctx context.Context, o attention.Opportunity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if existing, ok := s.db.opportunities[o.ID]; ok && (o.Kind == attention.KindLiveRoom || existing.Kind == attention.KindLiveRoom) {
		return nil
	}
	o.UpdatedAt = s.db.currentTime()
	s.db.opportunities[o.ID] = o
	if s.db.opportunityEvents[o.ID] == nil {
		s.db.opportunityEvents[o.ID] = map[string]struct{}{}
	}
	for _, id := range o.EventIDs {
		s.db.opportunityEvents[o.ID][id] = struct{}{}
	}
	return nil
}

// AddEvent 把事件并入机会。
func (s *AttentionStore) AddEvent(ctx context.Context, opportunityID, eventID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	o, ok := s.db.opportunities[opportunityID]
	if !ok {
		return attention.ErrNotFound
	}
	for _, id := range o.EventIDs {
		if id == eventID {
			return nil
		}
	}
	o.EventIDs = append(o.EventIDs, eventID)
	s.db.opportunities[opportunityID] = o
	if s.db.opportunityEvents[opportunityID] == nil {
		s.db.opportunityEvents[opportunityID] = map[string]struct{}{}
	}
	s.db.opportunityEvents[opportunityID][eventID] = struct{}{}
	return nil
}

// OpenOpportunities 返回指定线程的未结机会。
func (s *AttentionStore) OpenOpportunities(ctx context.Context, threadID string, limit int) ([]attention.Opportunity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]attention.Opportunity, 0)
	for _, o := range s.db.opportunities {
		if o.ThreadID != threadID || o.Status.Terminal() {
			continue
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// MarkOpportunity 更新机会状态。
func (s *AttentionStore) MarkOpportunity(ctx context.Context, id string, status attention.Status, reason ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	o, ok := s.db.opportunities[id]
	if !ok {
		return attention.ErrNotFound
	}
	if status == attention.StatusExpired {
		if o.Status != attention.StatusClaimed {
			return nil
		}
		o.NextRetryAt = nil
	}
	o.Status = status
	if len(reason) > 0 && strings.TrimSpace(reason[0]) != "" {
		o.LastError = strings.TrimSpace(reason[0])
	}
	o.UpdatedAt = time.Now().UTC()
	s.db.opportunities[id] = o
	return nil
}

// ClaimOpportunity 原子领取 open/到期 retry_wait，避免重复提交。
func (s *AttentionStore) ClaimOpportunity(ctx context.Context, id string, now time.Time) (attention.Opportunity, bool, error) {
	if err := ctx.Err(); err != nil {
		return attention.Opportunity{}, false, err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	o, ok := s.db.opportunities[id]
	if !ok {
		return attention.Opportunity{}, false, attention.ErrNotFound
	}
	if o.Status == attention.StatusClaimed || o.Status.Terminal() {
		return o, false, nil
	}
	if o.Status == attention.StatusRetryWait {
		if o.NextRetryAt != nil && o.NextRetryAt.After(now) {
			return o, false, nil
		}
	} else if o.Status != attention.StatusOpen {
		return o, false, nil
	}
	o.Status = attention.StatusClaimed
	o.UpdatedAt = now.UTC()
	s.db.opportunities[id] = o
	return o, true, nil
}

// RetryOpportunity 在原机会上记录失败与下次重试时间。
func (s *AttentionStore) RetryOpportunity(ctx context.Context, id, code string, next time.Time) (attention.Opportunity, error) {
	if err := ctx.Err(); err != nil {
		return attention.Opportunity{}, err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	o, ok := s.db.opportunities[id]
	if !ok {
		return attention.Opportunity{}, attention.ErrNotFound
	}
	if o.Status.Terminal() {
		return o, nil
	}
	o.Attempts++
	o.Status = attention.StatusRetryWait
	o.LastError = code
	next = next.UTC()
	o.NextRetryAt = &next
	o.UpdatedAt = s.db.currentTime()
	s.db.opportunities[id] = o
	return o, nil
}

// DueRetries 返回已经到达退避时间的 retry_wait 机会。
func (s *AttentionStore) DueRetries(ctx context.Context, now time.Time, limit int) ([]attention.Opportunity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]attention.Opportunity, 0)
	for _, o := range s.db.opportunities {
		if o.Status != attention.StatusRetryWait || (o.NextRetryAt != nil && o.NextRetryAt.After(now)) {
			continue
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].UpdatedAt.Before(out[j].UpdatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// RecoverPending 把崩溃遗留的 open/claimed 机会放回退避队列。
func (s *AttentionStore) RecoverPending(ctx context.Context, olderThan time.Time, limit int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if limit <= 0 {
		limit = 100
	}
	next := s.db.currentTime()
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	n := 0
	for id, o := range s.db.opportunities {
		if o.Status != attention.StatusOpen && o.Status != attention.StatusClaimed {
			continue
		}
		if !olderThan.IsZero() && o.UpdatedAt.After(olderThan) {
			continue
		}
		o.Status = attention.StatusRetryWait
		o.LastError = "recovered_after_restart"
		o.NextRetryAt = &next
		o.UpdatedAt = next
		s.db.opportunities[id] = o
		n++
		if n >= limit {
			break
		}
	}
	return n, nil
}

// GetOpportunity 返回单个机会。
func (s *AttentionStore) GetOpportunity(ctx context.Context, id string) (attention.Opportunity, error) {
	if err := ctx.Err(); err != nil {
		return attention.Opportunity{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	o, ok := s.db.opportunities[id]
	if !ok {
		return attention.Opportunity{}, attention.ErrNotFound
	}
	return o, nil
}

// ListOpportunities 按状态列出机会。
func (s *AttentionStore) ListOpportunities(ctx context.Context, status attention.Status, limit int) ([]attention.Opportunity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]attention.Opportunity, 0)
	for _, o := range s.db.opportunities {
		if status != "" && o.Status != status {
			continue
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// EventIDs 返回线程已经终态收口的事件；可重试机会不会阻塞后续处理。
func (s *AttentionStore) EventIDs(ctx context.Context, threadID string) (map[string]struct{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := map[string]struct{}{}
	for id, o := range s.db.opportunities {
		if o.ThreadID != threadID || !o.Status.Terminal() {
			continue
		}
		for eventID := range s.db.opportunityEvents[id] {
			out[eventID] = struct{}{}
		}
	}
	return out, nil
}
