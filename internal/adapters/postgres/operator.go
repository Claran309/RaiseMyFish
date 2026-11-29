package postgres

import (
	"context"
	"time"

	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"gorm.io/gorm"
)

// OperatorStore 实现 operator.Store。
type OperatorStore struct{ db *gorm.DB }

// SaveMessage 保存控制面消息。
func (s *OperatorStore) SaveMessage(ctx context.Context, msg operator.Message) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO operator_message(
		id,kind,question,answer,internal_fact,public_text,sensitivity,status,actor,created_at
	) VALUES (?,?,?,?,?,?,?,?,?,?)`, msg.ID, msg.Kind, msg.Question, msg.Answer,
		msg.InternalFact, msg.PublicText, msg.Sensitivity, msg.Status, msg.Actor, msg.CreatedAt).Error
}

// ListMessages 返回最近控制面消息。
func (s *OperatorStore) ListMessages(ctx context.Context, limit int) ([]operator.Message, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows []struct {
		ID           string
		Kind         string
		Question     string
		Answer       string
		InternalFact string
		PublicText   string
		Sensitivity  string
		Status       string
		Actor        string
		CreatedAt    time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,kind,question,answer,internal_fact,public_text,
		sensitivity,status,actor,created_at FROM operator_message ORDER BY created_at DESC LIMIT ?`,
		limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]operator.Message, 0, len(rows))
	for _, row := range rows {
		out = append(out, operator.Message{
			ID: row.ID, Kind: row.Kind, Question: row.Question, Answer: row.Answer,
			InternalFact: row.InternalFact, PublicText: row.PublicText,
			Sensitivity: row.Sensitivity, Status: row.Status, Actor: row.Actor, CreatedAt: row.CreatedAt,
		})
	}
	return out, nil
}

// SaveApproval 保存审批。
func (s *OperatorStore) SaveApproval(ctx context.Context, approval operator.Approval) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO approval(
		id,action_id,status,requested_at,decided_at,decided_by,reason
	) VALUES (?,?,?,?,?,?,?)
	ON CONFLICT (id) DO UPDATE SET status=EXCLUDED.status,decided_at=EXCLUDED.decided_at,
		decided_by=EXCLUDED.decided_by,reason=EXCLUDED.reason`,
		approval.ID, approval.ActionID, approval.Status, approval.RequestedAt,
		approval.DecidedAt, approval.DecidedBy, approval.Reason).Error
}

// GetApproval 返回审批。
func (s *OperatorStore) GetApproval(ctx context.Context, id string) (operator.Approval, error) {
	var row struct {
		ID          string
		ActionID    string
		Status      string
		RequestedAt time.Time
		DecidedAt   *time.Time
		DecidedBy   string
		Reason      string
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,action_id,status,requested_at,decided_at,decided_by,reason
		FROM approval WHERE id=?`, id).Scan(&row).Error; err != nil {
		return operator.Approval{}, err
	}
	if row.ID == "" {
		return operator.Approval{}, operator.ErrNotFound
	}
	return operator.Approval{
		ID: row.ID, ActionID: row.ActionID, Status: row.Status, RequestedAt: row.RequestedAt,
		DecidedAt: row.DecidedAt, DecidedBy: row.DecidedBy, Reason: row.Reason,
	}, nil
}

// ListApprovals 按状态列出审批。
func (s *OperatorStore) ListApprovals(ctx context.Context, status string, limit int) ([]operator.Approval, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows []struct {
		ID          string
		ActionID    string
		Status      string
		RequestedAt time.Time
		DecidedAt   *time.Time
		DecidedBy   string
		Reason      string
	}
	sql := `SELECT id,action_id,status,requested_at,decided_at,decided_by,reason FROM approval`
	args := []any{}
	if status != "" {
		sql += " WHERE status=?"
		args = append(args, status)
	}
	sql += " ORDER BY requested_at DESC LIMIT ?"
	args = append(args, limit)
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]operator.Approval, 0, len(rows))
	for _, row := range rows {
		out = append(out, operator.Approval{
			ID: row.ID, ActionID: row.ActionID, Status: row.Status, RequestedAt: row.RequestedAt,
			DecidedAt: row.DecidedAt, DecidedBy: row.DecidedBy, Reason: row.Reason,
		})
	}
	return out, nil
}

// AuditStore 实现 obs.AuditStore。
type AuditStore struct{ db *gorm.DB }

// AppendAudit 追加审计。
func (s *AuditStore) AppendAudit(ctx context.Context, entry obs.AuditEntry) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO audit_log(id,actor,action,subject,decision,detail,at)
		VALUES (?,?,?,?,?,?,?)`, entry.ID, entry.Actor, entry.Action, entry.Subject,
		entry.Decision, entry.Detail, entry.At).Error
}

// ListAudit 返回最近审计。
func (s *AuditStore) ListAudit(ctx context.Context, limit int) ([]obs.AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []struct {
		ID       string
		Actor    string
		Action   string
		Subject  string
		Decision string
		Detail   string
		At       time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,actor,action,subject,decision,detail,at
		FROM audit_log ORDER BY at DESC LIMIT ?`, limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]obs.AuditEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, obs.AuditEntry{
			ID: row.ID, Actor: row.Actor, Action: row.Action, Subject: row.Subject,
			Decision: row.Decision, Detail: row.Detail, At: row.At,
		})
	}
	return out, nil
}

var _ operator.Store = (*OperatorStore)(nil)
var _ obs.AuditStore = (*AuditStore)(nil)
