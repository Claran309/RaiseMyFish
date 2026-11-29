package postgres

import (
	"context"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"gorm.io/gorm"
)

// AttentionStore 实现 attention.Store。
type AttentionStore struct{ db *gorm.DB }

type opportunityRow struct {
	ID            string
	ThreadID      string
	Channel       string
	Kind          string
	ObservationID string
	AddresseeID   string
	AddresseeName string
	Topic         string
	Salience      float64
	Deadline      time.Time
	Mode          string
	Status        string
	Reason        string
	MergeReason   string
	Attempts      int
	NextRetryAt   *time.Time
	LastError     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (row opportunityRow) toDomain() attention.Opportunity {
	return attention.Opportunity{
		ID: row.ID, ThreadID: row.ThreadID, Channel: event.Channel(row.Channel),
		Kind: attention.OpportunityKind(row.Kind), ObservationID: row.ObservationID,
		AddresseeID: row.AddresseeID, AddresseeName: row.AddresseeName, Topic: row.Topic,
		Salience: row.Salience, Deadline: row.Deadline, Mode: action.Mode(row.Mode),
		Status: attention.Status(row.Status), Reason: row.Reason, MergeReason: row.MergeReason,
		Attempts: row.Attempts, NextRetryAt: row.NextRetryAt, LastError: row.LastError,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

const opportunitySelectSQL = `SELECT id,thread_id,channel,addressee_id,addressee_name,topic,
	salience,deadline,mode,status,reason,merge_reason,attempts,next_retry_at,last_error,
	created_at,updated_at,kind,observation_id FROM reply_opportunity`

// SaveOpportunity 幂等保存机会、触发投影与关联事件。
func (s *AttentionStore) SaveOpportunity(ctx context.Context, o attention.Opportunity) error {
	if o.UpdatedAt.IsZero() {
		o.UpdatedAt = o.CreatedAt
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Exec(`INSERT INTO reply_opportunity(
			id,thread_id,channel,addressee_id,addressee_name,topic,salience,deadline,mode,status,reason,
			merge_reason,attempts,next_retry_at,last_error,created_at,updated_at,kind,observation_id
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET status=EXCLUDED.status,salience=EXCLUDED.salience,
			reason=EXCLUDED.reason,merge_reason=EXCLUDED.merge_reason,attempts=EXCLUDED.attempts,
			next_retry_at=EXCLUDED.next_retry_at,last_error=EXCLUDED.last_error,updated_at=EXCLUDED.updated_at,
			kind=EXCLUDED.kind,observation_id=EXCLUDED.observation_id
		WHERE reply_opportunity.kind<>? AND EXCLUDED.kind<>?`,
			o.ID, o.ThreadID, string(o.Channel), o.AddresseeID, o.AddresseeName, o.Topic,
			o.Salience, o.Deadline, string(o.Mode), string(o.Status), o.Reason, o.MergeReason,
			o.Attempts, o.NextRetryAt, o.LastError, o.CreatedAt, o.UpdatedAt, o.Kind, o.ObservationID,
			attention.KindLiveRoom, attention.KindLiveRoom)
		if result.Error != nil || result.RowsAffected == 0 {
			// 已存在的房间证据组不能被新 tick 重置、延长截止或改写来源。
			return result.Error
		}
		for ordinal, trigger := range o.Triggers {
			if trigger.EventID == "" {
				continue
			}
			if err := tx.Exec(`INSERT INTO reply_opportunity_event(opportunity_id,event_id)
				VALUES (?,?) ON CONFLICT DO NOTHING`, o.ID, trigger.EventID).Error; err != nil {
				return err
			}
			if err := tx.Exec(`INSERT INTO reply_opportunity_trigger(
				opportunity_id,ordinal,event_id,text,actor_id,actor_name,occurred_at
			) VALUES (?,?,?,?,?,?,?) ON CONFLICT (opportunity_id,ordinal) DO UPDATE SET
				event_id=EXCLUDED.event_id,text=EXCLUDED.text,actor_id=EXCLUDED.actor_id,
				actor_name=EXCLUDED.actor_name,occurred_at=EXCLUDED.occurred_at`,
				o.ID, ordinal, trigger.EventID, trigger.Text, trigger.ActorID,
				trigger.ActorName, trigger.OccurredAt).Error; err != nil {
				return err
			}
		}
		for _, eventID := range o.EventIDs {
			if err := tx.Exec(`INSERT INTO reply_opportunity_event(opportunity_id,event_id)
				VALUES (?,?) ON CONFLICT DO NOTHING`, o.ID, eventID).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// AddEvent 关联事件。
func (s *AttentionStore) AddEvent(ctx context.Context, opportunityID, eventID string) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO reply_opportunity_event(opportunity_id,event_id)
		VALUES (?,?) ON CONFLICT DO NOTHING`, opportunityID, eventID).Error
}

// OpenOpportunities 返回指定线程尚未终态且不处于退避等待的机会。
func (s *AttentionStore) OpenOpportunities(ctx context.Context, threadID string, limit int) ([]attention.Opportunity, error) {
	if limit <= 0 {
		limit = 20
	}
	var rows []opportunityRow
	if err := s.db.WithContext(ctx).Raw(opportunitySelectSQL+`
		WHERE thread_id=? AND status IN ('open','claimed','retry_wait') ORDER BY created_at ASC LIMIT ?`,
		threadID, limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]attention.Opportunity, 0, len(rows))
	for _, row := range rows {
		op, err := s.hydrate(ctx, row)
		if err != nil {
			return nil, err
		}
		out = append(out, op)
	}
	return out, nil
}

func (s *AttentionStore) hydrate(ctx context.Context, row opportunityRow) (attention.Opportunity, error) {
	op := row.toDomain()
	if err := s.db.WithContext(ctx).Raw(`SELECT event_id FROM reply_opportunity_event
		WHERE opportunity_id=? ORDER BY event_id`, op.ID).Scan(&op.EventIDs).Error; err != nil {
		return attention.Opportunity{}, err
	}
	var triggers []struct {
		EventID    string
		Text       string
		ActorID    string
		ActorName  string
		OccurredAt time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT event_id,text,actor_id,actor_name,occurred_at
		FROM reply_opportunity_trigger WHERE opportunity_id=? ORDER BY ordinal`, op.ID).Scan(&triggers).Error; err != nil {
		return attention.Opportunity{}, err
	}
	for _, trigger := range triggers {
		op.Triggers = append(op.Triggers, attention.Trigger{
			EventID: trigger.EventID, Text: trigger.Text, ActorID: trigger.ActorID,
			ActorName: trigger.ActorName, OccurredAt: trigger.OccurredAt,
		})
	}
	return op, nil
}

// MarkOpportunity 更新状态。
func (s *AttentionStore) MarkOpportunity(ctx context.Context, id string, status attention.Status, reason ...string) error {
	lastError := ""
	if len(reason) > 0 {
		lastError = reason[0]
	}
	return s.db.WithContext(ctx).Exec(`UPDATE reply_opportunity SET status=?,updated_at=now(),
		last_error=CASE WHEN ?<>'' THEN ? ELSE last_error END,
		next_retry_at=CASE WHEN ? IN ('completed','dead','expired','rejected') THEN NULL ELSE next_retry_at END
		WHERE id=? AND (?<>'expired' OR status='claimed')`, string(status), lastError, lastError, string(status), id, string(status)).Error
}

// ClaimOpportunity 原子领取 open/到期 retry_wait。
func (s *AttentionStore) ClaimOpportunity(ctx context.Context, id string, now time.Time) (attention.Opportunity, bool, error) {
	result := s.db.WithContext(ctx).Exec(`UPDATE reply_opportunity SET status='claimed',updated_at=?
		WHERE id=? AND (status='open' OR (status='retry_wait' AND (next_retry_at IS NULL OR next_retry_at<=?)))`,
		now.UTC(), id, now.UTC())
	if result.Error != nil {
		return attention.Opportunity{}, false, result.Error
	}
	op, err := s.GetOpportunity(ctx, id)
	if err != nil {
		return attention.Opportunity{}, false, err
	}
	return op, result.RowsAffected == 1, nil
}

// RetryOpportunity 在原机会上退避，不创建重复机会。
func (s *AttentionStore) RetryOpportunity(ctx context.Context, id, code string, next time.Time) (attention.Opportunity, error) {
	if err := s.db.WithContext(ctx).Exec(`UPDATE reply_opportunity
		SET status='retry_wait',attempts=attempts+1,last_error=?,next_retry_at=?,updated_at=now()
		WHERE id=? AND status NOT IN ('completed','dead','expired','rejected')`,
		code, next.UTC(), id).Error; err != nil {
		return attention.Opportunity{}, err
	}
	return s.GetOpportunity(ctx, id)
}

// DueRetries 返回到期的退避机会。
func (s *AttentionStore) DueRetries(ctx context.Context, now time.Time, limit int) ([]attention.Opportunity, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows []opportunityRow
	if err := s.db.WithContext(ctx).Raw(opportunitySelectSQL+`
		WHERE status='retry_wait' AND (next_retry_at IS NULL OR next_retry_at<=?)
		ORDER BY next_retry_at ASC,updated_at ASC LIMIT ?`, now.UTC(), limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]attention.Opportunity, 0, len(rows))
	for _, row := range rows {
		op, err := s.hydrate(ctx, row)
		if err != nil {
			return nil, err
		}
		out = append(out, op)
	}
	return out, nil
}

// RecoverPending 把崩溃遗留的 open/claimed 机会放回退避队列。
func (s *AttentionStore) RecoverPending(ctx context.Context, olderThan time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	sql := `UPDATE reply_opportunity SET status='retry_wait',last_error='recovered_after_restart',
		next_retry_at=now(),updated_at=now() WHERE id IN (
			SELECT id FROM reply_opportunity WHERE status IN ('open','claimed')`
	args := []any{}
	if !olderThan.IsZero() {
		sql += " AND updated_at<=?"
		args = append(args, olderThan.UTC())
	}
	sql += " ORDER BY updated_at ASC LIMIT ?)"
	args = append(args, limit)
	result := s.db.WithContext(ctx).Exec(sql, args...)
	return int(result.RowsAffected), result.Error
}

// GetOpportunity 返回单个机会。
func (s *AttentionStore) GetOpportunity(ctx context.Context, id string) (attention.Opportunity, error) {
	var row opportunityRow
	if err := s.db.WithContext(ctx).Raw(opportunitySelectSQL+" WHERE id=?", id).Scan(&row).Error; err != nil {
		return attention.Opportunity{}, err
	}
	if row.ID == "" {
		return attention.Opportunity{}, attention.ErrNotFound
	}
	return s.hydrate(ctx, row)
}

// ListOpportunities 按状态列出机会。
func (s *AttentionStore) ListOpportunities(ctx context.Context, status attention.Status, limit int) ([]attention.Opportunity, error) {
	if limit <= 0 {
		limit = 100
	}
	sql := opportunitySelectSQL
	args := []any{}
	if status != "" {
		sql += " WHERE status=?"
		args = append(args, string(status))
	}
	sql += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)
	var rows []opportunityRow
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]attention.Opportunity, 0, len(rows))
	for _, row := range rows {
		op, err := s.hydrate(ctx, row)
		if err != nil {
			return nil, err
		}
		out = append(out, op)
	}
	return out, nil
}

// EventIDs 只返回终态收口的事件，临时失败与重试机会不阻塞事件。
func (s *AttentionStore) EventIDs(ctx context.Context, threadID string) (map[string]struct{}, error) {
	var ids []string
	if err := s.db.WithContext(ctx).Raw(`SELECT DISTINCT e.event_id
		FROM reply_opportunity_event e JOIN reply_opportunity o ON o.id=e.opportunity_id
		WHERE o.thread_id=? AND o.status IN ('completed','dead','expired','rejected')`,
		threadID).Scan(&ids).Error; err != nil {
		return nil, err
	}
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out, nil
}

var _ attention.Store = (*AttentionStore)(nil)
