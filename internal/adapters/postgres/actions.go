package postgres

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"gorm.io/gorm"
)

// ActionStore 实现 action.Ledger。
type ActionStore struct{ db *gorm.DB }

type actionRow struct {
	ID                string
	IdempotencyKey    string
	ThreadID          string
	Channel           string
	OpportunityID     string
	ActorID           string
	AddresseeID       string
	ReplyToEventID    string
	Text              string
	Mode              string
	Status            string
	ContextSnapshotID string
	Risk              string
	PolicyCode        string
	PolicyReason      string
	FailureCode       string
	Attempts          int
	NextRetryAt       *time.Time
	LastError         string
	EvidenceEventIDs  stringArray
	Metadata          []byte
	CreatedAt         time.Time
	UpdatedAt         time.Time
	CommittedAt       *time.Time
	SentAt            *time.Time
	AckedAt           *time.Time
}

func (r actionRow) toDomain() action.Action {
	return action.Action{
		Proposal: action.Proposal{
			ID: r.ID, IdempotencyKey: r.IdempotencyKey, ThreadID: r.ThreadID,
			Channel: event.Channel(r.Channel), OpportunityID: r.OpportunityID, ActorID: r.ActorID,
			AddresseeID: r.AddresseeID, ReplyToEventID: r.ReplyToEventID, Text: r.Text,
			Mode: action.Mode(r.Mode), ContextSnapshotID: r.ContextSnapshotID,
			EvidenceEventIDs: []string(r.EvidenceEventIDs), Metadata: json.RawMessage(r.Metadata),
		},
		Status: action.Status(r.Status), Risk: r.Risk, PolicyCode: r.PolicyCode,
		PolicyReason: r.PolicyReason, FailureCode: r.FailureCode, Attempts: r.Attempts,
		NextRetryAt: r.NextRetryAt, LastError: r.LastError, CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt, CommittedAt: r.CommittedAt, SentAt: r.SentAt, AckedAt: r.AckedAt,
	}
}

const actionSelectSQL = `SELECT id,idempotency_key,thread_id,channel,opportunity_id,actor_id,
	addressee_id,reply_to_event_id,text,mode,status,context_snapshot_id,risk,policy_code,
	policy_reason,failure_code,attempts,next_retry_at,last_error,evidence_event_ids,created_at,updated_at,committed_at,sent_at,acked_at
	,metadata
	FROM action`

// Propose 幂等写入动作。
func (s *ActionStore) Propose(ctx context.Context, p action.Proposal) (action.Action, bool, error) {
	now := time.Now().UTC()
	metadata := "{}"
	if len(p.Metadata) > 0 && json.Valid(p.Metadata) {
		metadata = string(p.Metadata)
	}
	result := s.db.WithContext(ctx).Exec(`INSERT INTO action(
		id,idempotency_key,thread_id,channel,opportunity_id,actor_id,addressee_id,reply_to_event_id,
		text,mode,status,context_snapshot_id,evidence_event_ids,metadata,created_at,updated_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?::jsonb,?,?)
	ON CONFLICT (idempotency_key) DO NOTHING`,
		p.ID, p.IdempotencyKey, p.ThreadID, string(p.Channel), p.OpportunityID, p.ActorID,
		p.AddresseeID, p.ReplyToEventID, p.Text, string(p.Mode), string(action.StatusProposed),
		p.ContextSnapshotID, stringArray(p.EvidenceEventIDs), metadata, now, now)
	if result.Error != nil {
		return action.Action{}, false, result.Error
	}
	act, err := s.GetByKey(ctx, p.IdempotencyKey)
	if err != nil {
		return action.Action{}, false, err
	}
	return act, result.RowsAffected == 1, nil
}

// Get 返回动作。
func (s *ActionStore) Get(ctx context.Context, id string) (action.Action, error) {
	var row actionRow
	if err := s.db.WithContext(ctx).Raw(actionSelectSQL+" WHERE id=?", id).Scan(&row).Error; err != nil {
		return action.Action{}, err
	}
	if row.ID == "" {
		return action.Action{}, action.ErrNotFound
	}
	return row.toDomain(), nil
}

// GetByKey 按幂等键返回动作。
func (s *ActionStore) GetByKey(ctx context.Context, key string) (action.Action, error) {
	var row actionRow
	if err := s.db.WithContext(ctx).Raw(actionSelectSQL+" WHERE idempotency_key=?", key).Scan(&row).Error; err != nil {
		return action.Action{}, err
	}
	if row.ID == "" {
		return action.Action{}, action.ErrNotFound
	}
	return row.toDomain(), nil
}

// Authorize 原子写入策略结果。
func (s *ActionStore) Authorize(ctx context.Context, id string, d action.Decision) (action.Action, error) {
	now := time.Now().UTC()
	var status string
	committed := false
	switch {
	case !d.Allowed && !d.RequiresApproval:
		status = string(action.StatusRejected)
	case d.RequiresApproval:
		status = string(action.StatusWaitingApproval)
	default:
		status = string(action.StatusCommitted)
		committed = true
	}
	err := s.db.WithContext(ctx).Exec(`UPDATE action SET status=?,risk=?,policy_code=?,policy_reason=?,
		updated_at=?,committed_at=CASE WHEN ? THEN ? ELSE committed_at END
		WHERE id=? AND status IN ('proposed','waiting_approval')`,
		status, d.Risk, d.Code, d.Reason, now, committed, now, id).Error
	if err != nil {
		return action.Action{}, err
	}
	return s.Get(ctx, id)
}

// ClaimSend 把 committed 原子迁移到 sending，并增加尝试次数。
func (s *ActionStore) ClaimSend(ctx context.Context, id string) (action.Action, bool, error) {
	now := time.Now().UTC()
	result := s.db.WithContext(ctx).Exec(`UPDATE action SET status='sending',attempts=attempts+1,updated_at=?
		WHERE id=? AND status='committed'`, now, id)
	if result.Error != nil {
		return action.Action{}, false, result.Error
	}
	act, err := s.Get(ctx, id)
	if err != nil {
		return action.Action{}, false, err
	}
	return act, result.RowsAffected == 1, nil
}

// RecordAttempt 保存投递尝试。
func (s *ActionStore) RecordAttempt(ctx context.Context, a action.Attempt) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO delivery_attempt(
		id,action_id,number,status,channel,request_hash,platform_msg_id,error_code,started_at,finished_at
	) VALUES (?,?,?,?,?,?,?,?,?,?)`, a.ID, a.ActionID, a.Number, a.Status, string(a.Channel),
		a.RequestHash, a.PlatformMsgID, a.ErrorCode, a.StartedAt, a.FinishedAt).Error
}

// RecordReceipt 保存验证回执并置为 acked。
func (s *ActionStore) RecordReceipt(ctx context.Context, r action.Receipt) (action.Action, error) {
	if !r.Verified {
		return s.Get(ctx, r.ActionID)
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO receipt(action_id,platform_msg_id,verified,evidence,received_at)
			VALUES (?,?,?,?,?) ON CONFLICT (action_id) DO NOTHING`,
			r.ActionID, r.PlatformMsgID, r.Verified, r.Evidence, r.ReceivedAt).Error; err != nil {
			return err
		}
		return tx.Exec(`UPDATE action SET status='acked',acked_at=?,sent_at=COALESCE(sent_at,?),updated_at=?
			WHERE id=? AND status IN ('sending','unknown','retry_wait','committed')`,
			r.ReceivedAt, r.ReceivedAt, r.ReceivedAt, r.ActionID).Error
	})
	if err != nil {
		return action.Action{}, err
	}
	return s.Get(ctx, r.ActionID)
}

// MarkFailure 按分类写入退避、未知或死信。
func (s *ActionStore) MarkFailure(ctx context.Context, id string, failure action.Failure) (action.Action, error) {
	now := time.Now().UTC()
	status := string(action.StatusDead)
	var next *time.Time
	switch {
	case failure.Unknown:
		status = string(action.StatusUnknown)
	case failure.Retryable:
		status = string(action.StatusRetryWait)
		value := failure.RetryAt
		if value.IsZero() {
			value = now.Add(time.Second)
		}
		next = &value
	case failure.Permanent:
		status = string(action.StatusDead)
	default:
		status = string(action.StatusDead)
	}
	if err := s.db.WithContext(ctx).Exec(`UPDATE action SET status=?,failure_code=?,last_error=?,
		next_retry_at=?,updated_at=? WHERE id=? AND status <> 'acked'`,
		status, failure.Code, failure.Code, next, now, id).Error; err != nil {
		return action.Action{}, err
	}
	return s.Get(ctx, id)
}

// ClaimRetry 原子领取到期的 retry_wait。
func (s *ActionStore) ClaimRetry(ctx context.Context, id string, now time.Time) (action.Action, bool, error) {
	result := s.db.WithContext(ctx).Exec(`UPDATE action SET status='committed',updated_at=?
		WHERE id=? AND status='retry_wait' AND (next_retry_at IS NULL OR next_retry_at<=?)`,
		now.UTC(), id, now.UTC())
	if result.Error != nil {
		return action.Action{}, false, result.Error
	}
	act, err := s.Get(ctx, id)
	if err != nil {
		return action.Action{}, false, err
	}
	return act, result.RowsAffected == 1, nil
}

// Resume 在游标之后返回需要核验或继续退避重试的一页动作。
func (s *ActionStore) Resume(ctx context.Context, after action.ResumeCursor, limit int) ([]action.Action, error) {
	if limit <= 0 {
		limit = 100
	}
	query := actionSelectSQL + ` WHERE (status IN ('sending','unknown')
		OR (status='retry_wait' AND (next_retry_at IS NULL OR next_retry_at<=now())))`
	var args []any
	if after.ID != "" {
		query += " AND (created_at,id) > (?,?)"
		args = append(args, after.CreatedAt, after.ID)
	}
	query += " ORDER BY created_at ASC, id ASC LIMIT ?"
	args = append(args, limit)
	var rows []actionRow
	if err := s.db.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]action.Action, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

// ListUnsettledAcks 查询待补账的已确认动作，也覆盖升级前已持久化的回执。
func (s *ActionStore) ListUnsettledAcks(ctx context.Context, limit int) ([]action.Action, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []actionRow
	if err := s.db.WithContext(ctx).Raw(actionSelectSQL+` WHERE status='acked' AND acked_at IS NOT NULL
		AND EXISTS (SELECT 1 FROM receipt r WHERE r.action_id=action.id AND r.verified)
		AND (NOT EXISTS (SELECT 1 FROM event_log e WHERE e.dedupe_key=? || action.id)
		  OR EXISTS (SELECT 1 FROM reply_opportunity o WHERE o.id=action.opportunity_id AND o.status<>'completed'))
		ORDER BY created_at ASC, id ASC LIMIT ?`, action.AckedEventKey(""), limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]action.Action, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

var _ action.Ledger = (*ActionStore)(nil)

// ListActions 按状态列出动作。
func (s *ActionStore) ListActions(ctx context.Context, status action.Status, limit int) ([]action.Action, error) {
	if limit <= 0 {
		limit = 100
	}
	sql := actionSelectSQL
	args := []any{}
	if status != "" {
		sql += " WHERE status=?"
		args = append(args, string(status))
	}
	sql += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)
	var rows []actionRow
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]action.Action, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

// GetReceipt 实现 action.Inspector：查询动作回执。
func (s *ActionStore) GetReceipt(ctx context.Context, actionID string) (action.Receipt, bool, error) {
	var row struct {
		ActionID      string
		PlatformMsgID string
		Verified      bool
		Evidence      string
		ReceivedAt    time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT action_id,platform_msg_id,verified,evidence,received_at
		FROM receipt WHERE action_id=?`, actionID).Scan(&row).Error; err != nil {
		return action.Receipt{}, false, err
	}
	if row.ActionID == "" {
		return action.Receipt{}, false, nil
	}
	return action.Receipt{
		ActionID:      row.ActionID,
		PlatformMsgID: row.PlatformMsgID,
		Verified:      row.Verified,
		Evidence:      row.Evidence,
		ReceivedAt:    row.ReceivedAt,
	}, true, nil
}

// ListAttempts 实现 action.Inspector：查询动作投递尝试记录。
func (s *ActionStore) ListAttempts(ctx context.Context, actionID string) ([]action.Attempt, error) {
	var rows []struct {
		ID            string
		ActionID      string
		Number        int
		Status        string
		Channel       string
		RequestHash   string
		PlatformMsgID string
		ErrorCode     string
		StartedAt     time.Time
		FinishedAt    *time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,action_id,number,status,channel,request_hash,
		platform_msg_id,error_code,started_at,finished_at
		FROM delivery_attempt WHERE action_id=? ORDER BY number ASC, started_at ASC LIMIT 50`, actionID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]action.Attempt, 0, len(rows))
	for _, row := range rows {
		out = append(out, action.Attempt{
			ID:            row.ID,
			ActionID:      row.ActionID,
			Number:        row.Number,
			Status:        row.Status,
			Channel:       event.Channel(row.Channel),
			RequestHash:   row.RequestHash,
			PlatformMsgID: row.PlatformMsgID,
			ErrorCode:     row.ErrorCode,
			StartedAt:     row.StartedAt,
			FinishedAt:    row.FinishedAt,
		})
	}
	return out, nil
}

// ListDMRepliesByTarget 实现 action.DMReplyLookup。
func (s *ActionStore) ListDMRepliesByTarget(ctx context.Context, replyToEventID, canonicalKey string) ([]action.Action, error) {
	return s.ListRepliesByTarget(ctx, event.ChannelDM, replyToEventID, canonicalKey)
}

// ListRepliesByTarget 实现 action.ReplyTargetLookup，按通道与目标入站事件或幂等键查询既有回复动作。
func (s *ActionStore) ListRepliesByTarget(ctx context.Context, ch event.Channel, replyToEventID, canonicalKey string) ([]action.Action, error) {
	replyToEventID = strings.TrimSpace(replyToEventID)
	canonicalKey = strings.TrimSpace(canonicalKey)
	if replyToEventID == "" && canonicalKey == "" {
		return nil, nil
	}
	var rows []actionRow
	if err := s.db.WithContext(ctx).Raw(
		actionSelectSQL+` WHERE channel=? AND ((? <> '' AND reply_to_event_id=?) OR (? <> '' AND idempotency_key=?)) ORDER BY created_at ASC`,
		string(ch), replyToEventID, replyToEventID, canonicalKey, canonicalKey,
	).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]action.Action, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

var _ action.Lister = (*ActionStore)(nil)
var _ action.Inspector = (*ActionStore)(nil)
var _ action.DMReplyLookup = (*ActionStore)(nil)

// RecentAcknowledged 只取已有核验回执的动作，按确认时间升序回放。
func (s *ActionStore) RecentAcknowledged(ctx context.Context, since, until time.Time, limit int) ([]action.Action, error) {
	var rows []actionRow
	err := s.db.WithContext(ctx).Raw(`SELECT id,thread_id,channel,addressee_id,text,status,acked_at FROM action
WHERE status='acked' AND acked_at>? AND acked_at<=?
ORDER BY acked_at DESC,id DESC LIMIT ?`, since, until, min(512, max(limit, 0))).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]action.Action, len(rows))
	for i, r := range rows {
		out[len(rows)-1-i] = r.toDomain()
	}
	return out, nil
}
