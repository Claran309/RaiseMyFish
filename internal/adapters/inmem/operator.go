package inmem

import (
	"context"
	"sort"

	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
)

// OperatorStore 实现 operator.Store。
type OperatorStore struct{ db *database }

// SaveMessage 保存主人消息。
func (s *OperatorStore) SaveMessage(ctx context.Context, msg operator.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.operatorMessages = append(s.db.operatorMessages, msg)
	return nil
}

// ListMessages 返回最近主人消息。
func (s *OperatorStore) ListMessages(ctx context.Context, limit int) ([]operator.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := append([]operator.Message(nil), s.db.operatorMessages...)
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SaveApproval 保存审批。
func (s *OperatorStore) SaveApproval(ctx context.Context, approval operator.Approval) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.approvals[approval.ID] = approval
	return nil
}

// GetApproval 返回审批。
func (s *OperatorStore) GetApproval(ctx context.Context, id string) (operator.Approval, error) {
	if err := ctx.Err(); err != nil {
		return operator.Approval{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	a, ok := s.db.approvals[id]
	if !ok {
		return operator.Approval{}, operator.ErrNotFound
	}
	return a, nil
}

// ListApprovals 按状态列出审批。
func (s *OperatorStore) ListApprovals(ctx context.Context, status string, limit int) ([]operator.Approval, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]operator.Approval, 0, len(s.db.approvals))
	for _, a := range s.db.approvals {
		if status == "" || a.Status == status {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RequestedAt.After(out[j].RequestedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// AuditStore 实现 obs.AuditStore。
type AuditStore struct{ db *database }

// AppendAudit 追加审计。
func (s *AuditStore) AppendAudit(ctx context.Context, entry obs.AuditEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.audits = append(s.db.audits, entry)
	return nil
}

// ListAudit 返回最近审计。
func (s *AuditStore) ListAudit(ctx context.Context, limit int) ([]obs.AuditEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := append([]obs.AuditEntry(nil), s.db.audits...)
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
