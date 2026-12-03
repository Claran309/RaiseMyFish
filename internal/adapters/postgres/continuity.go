package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"gorm.io/gorm"
)

// ContinuityStore 实现基于 PostgreSQL 的采集水位、平台已读状态与多端共享回复处理账本。
type ContinuityStore struct{ db *gorm.DB }

var _ channel.ContinuityStore = (*ContinuityStore)(nil)

type cursorRow struct {
	AccountID      string
	Channel        string
	TargetKey      string
	CursorSeq      string
	FrontierSeq    string
	PendingFromSeq string
	GapReason      string
	CursorTime     *time.Time
	Initialized    bool
	UpdatedAt      time.Time
}

func (r cursorRow) toDomain() channel.CursorRecord {
	var ct *time.Time
	if r.CursorTime != nil && !r.CursorTime.IsZero() {
		t := r.CursorTime.UTC()
		ct = &t
	}
	return channel.CursorRecord{
		AccountID:      r.AccountID,
		Channel:        event.Channel(r.Channel),
		TargetKey:      r.TargetKey,
		CursorSeq:      r.CursorSeq,
		FrontierSeq:    r.FrontierSeq,
		PendingFromSeq: r.PendingFromSeq,
		GapReason:      r.GapReason,
		CursorTime:     ct,
		Initialized:    r.Initialized,
		UpdatedAt:      r.UpdatedAt.UTC(),
	}
}

// LoadCursor 按账号、通道与目标读取采集水位。
func (s *ContinuityStore) LoadCursor(ctx context.Context, accountID string, ch event.Channel, targetKey string) (channel.CursorRecord, bool, error) {
	var row cursorRow
	err := s.db.WithContext(ctx).Raw(`
		SELECT account_id, channel, target_key, cursor_seq, frontier_seq, pending_from_seq, gap_reason, cursor_time, initialized, updated_at
		FROM channel_cursor
		WHERE account_id = ? AND channel = ? AND target_key = ?
	`, strings.TrimSpace(accountID), string(ch), strings.TrimSpace(targetKey)).Scan(&row).Error
	if err != nil {
		return channel.CursorRecord{}, false, err
	}
	if row.AccountID == "" {
		return channel.CursorRecord{}, false, nil
	}
	return row.toDomain(), true, nil
}

// ListCursors 列出指定账号或通道下的采集水位。
func (s *ContinuityStore) ListCursors(ctx context.Context, accountID string, ch event.Channel) ([]channel.CursorRecord, error) {
	var args []any
	var conds []string
	if acc := strings.TrimSpace(accountID); acc != "" {
		conds = append(conds, "account_id = ?")
		args = append(args, acc)
	}
	if ch != "" {
		conds = append(conds, "channel = ?")
		args = append(args, string(ch))
	}
	q := `SELECT account_id, channel, target_key, cursor_seq, frontier_seq, pending_from_seq, gap_reason, cursor_time, initialized, updated_at FROM channel_cursor`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY updated_at DESC, account_id, channel, target_key"
	var rows []cursorRow
	if err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]channel.CursorRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

// SaveCursor 在事务行锁内做单调防回退合并并持久化采集水位，
// 防止多采集端共享 PostgreSQL 时较晚完成的旧快照覆盖更靠前水位或清除已知缺口。
func (s *ContinuityStore) SaveCursor(ctx context.Context, rec channel.CursorRecord) error {
	acc := strings.TrimSpace(rec.AccountID)
	target := strings.TrimSpace(rec.TargetKey)
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = time.Now().UTC()
	}
	rec.AccountID = acc
	rec.TargetKey = target
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 使用事务级咨询锁覆盖首次插入并发竞争，再用 FOR UPDATE 锁定已有行。
		lockKey := fmt.Sprintf("cursor:%s:%s:%s", acc, string(rec.Channel), target)
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", lockKey).Error; err != nil {
			return err
		}
		var row cursorRow
		if err := tx.Raw(`
			SELECT account_id, channel, target_key, cursor_seq, frontier_seq, pending_from_seq, gap_reason, cursor_time, initialized, updated_at
			FROM channel_cursor
			WHERE account_id = ? AND channel = ? AND target_key = ?
			FOR UPDATE
		`, acc, string(rec.Channel), target).Scan(&row).Error; err != nil {
			return err
		}
		merged := rec
		if row.AccountID != "" {
			merged = channel.MergeCursorRecord(row.toDomain(), rec)
		}
		var ct any
		if merged.CursorTime != nil && !merged.CursorTime.IsZero() {
			t := merged.CursorTime.UTC()
			ct = t
		}
		return tx.Exec(`
			INSERT INTO channel_cursor(
				account_id, channel, target_key, cursor_seq, frontier_seq, pending_from_seq, gap_reason, cursor_time, initialized, updated_at
			) VALUES (?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (account_id, channel, target_key) DO UPDATE SET
				cursor_seq = EXCLUDED.cursor_seq,
				frontier_seq = EXCLUDED.frontier_seq,
				pending_from_seq = EXCLUDED.pending_from_seq,
				gap_reason = EXCLUDED.gap_reason,
				cursor_time = COALESCE(EXCLUDED.cursor_time, channel_cursor.cursor_time),
				initialized = EXCLUDED.initialized,
				updated_at = EXCLUDED.updated_at
		`, merged.AccountID, string(merged.Channel), merged.TargetKey,
			strings.TrimSpace(merged.CursorSeq), strings.TrimSpace(merged.FrontierSeq),
			strings.TrimSpace(merged.PendingFromSeq), strings.TrimSpace(merged.GapReason),
			ct, merged.Initialized, merged.UpdatedAt.UTC()).Error
	})
}

type readStateRow struct {
	AccountID   string
	Channel     string
	TargetKey   string
	AckSeq      string
	UnreadCount *int
	LastViewAt  *time.Time
	UpdatedAt   time.Time
}

func (r readStateRow) toDomain() channel.ReadStateRecord {
	var unread *int
	if r.UnreadCount != nil {
		v := *r.UnreadCount
		unread = &v
	}
	var lv *time.Time
	if r.LastViewAt != nil && !r.LastViewAt.IsZero() {
		t := r.LastViewAt.UTC()
		lv = &t
	}
	return channel.ReadStateRecord{
		AccountID:   r.AccountID,
		Channel:     event.Channel(r.Channel),
		TargetKey:   r.TargetKey,
		AckSeq:      r.AckSeq,
		UnreadCount: unread,
		LastViewAt:  lv,
		UpdatedAt:   r.UpdatedAt.UTC(),
	}
}

// SaveReadState 独立保存平台已读/查看水位。
func (s *ContinuityStore) SaveReadState(ctx context.Context, rec channel.ReadStateRecord) error {
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var lv any
	if rec.LastViewAt != nil && !rec.LastViewAt.IsZero() {
		t := rec.LastViewAt.UTC()
		lv = t
	}
	return s.db.WithContext(ctx).Exec(`
		INSERT INTO platform_read_state(
			account_id, channel, target_key, ack_seq, unread_count, last_view_at, updated_at
		) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (account_id, channel, target_key) DO UPDATE SET
			ack_seq = CASE WHEN EXCLUDED.ack_seq <> '' THEN EXCLUDED.ack_seq ELSE platform_read_state.ack_seq END,
			unread_count = COALESCE(EXCLUDED.unread_count, platform_read_state.unread_count),
			last_view_at = COALESCE(EXCLUDED.last_view_at, platform_read_state.last_view_at),
			updated_at = EXCLUDED.updated_at
	`, strings.TrimSpace(rec.AccountID), string(rec.Channel), strings.TrimSpace(rec.TargetKey),
		strings.TrimSpace(rec.AckSeq), rec.UnreadCount, lv, now).Error
}

// ListReadStates 列出平台已读状态快照。
func (s *ContinuityStore) ListReadStates(ctx context.Context, accountID string, ch event.Channel) ([]channel.ReadStateRecord, error) {
	var args []any
	var conds []string
	if acc := strings.TrimSpace(accountID); acc != "" {
		conds = append(conds, "account_id = ?")
		args = append(args, acc)
	}
	if ch != "" {
		conds = append(conds, "channel = ?")
		args = append(args, string(ch))
	}
	q := `SELECT account_id, channel, target_key, ack_seq, unread_count, last_view_at, updated_at FROM platform_read_state`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY updated_at DESC, account_id, channel, target_key"
	var rows []readStateRow
	if err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]channel.ReadStateRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

type inboundReplyRow struct {
	EventID           string
	AccountID         string
	Channel           string
	ThreadID          string
	TargetKey         string
	PlatformMsgID     string
	PlatformSeq       string
	ReadStatus        string
	Status            string
	ReasonCode        string
	ReasonDetail      string
	CursorSnapshot    string
	RemoteOutboundID  string
	RemoteOutboundSeq string
	ActionID          string
	ClaimedBy         string
	ClaimExpiresAt    *time.Time
	ManualOverride    bool
	OccurredAt        *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func (r inboundReplyRow) toDomain() channel.InboundReplyRecord {
	var ce, occ *time.Time
	if r.ClaimExpiresAt != nil && !r.ClaimExpiresAt.IsZero() {
		t := r.ClaimExpiresAt.UTC()
		ce = &t
	}
	if r.OccurredAt != nil && !r.OccurredAt.IsZero() {
		t := r.OccurredAt.UTC()
		occ = &t
	}
	return channel.InboundReplyRecord{
		EventID:           r.EventID,
		AccountID:         r.AccountID,
		Channel:           event.Channel(r.Channel),
		ThreadID:          r.ThreadID,
		TargetKey:         r.TargetKey,
		PlatformMsgID:     r.PlatformMsgID,
		PlatformSeq:       r.PlatformSeq,
		ReadStatus:        r.ReadStatus,
		Status:            channel.InboundReplyStatus(r.Status),
		ReasonCode:        r.ReasonCode,
		ReasonDetail:      r.ReasonDetail,
		CursorSnapshot:    r.CursorSnapshot,
		RemoteOutboundID:  r.RemoteOutboundID,
		RemoteOutboundSeq: r.RemoteOutboundSeq,
		ActionID:          r.ActionID,
		ClaimedBy:         r.ClaimedBy,
		ClaimExpiresAt:    ce,
		ManualOverride:    r.ManualOverride,
		OccurredAt:        occ,
		CreatedAt:         r.CreatedAt.UTC(),
		UpdatedAt:         r.UpdatedAt.UTC(),
	}
}

const inboundReplySelectSQL = `SELECT event_id, account_id, channel, thread_id, target_key, platform_msg_id, platform_seq,
	read_status, status, reason_code, reason_detail, cursor_snapshot, remote_outbound_id, remote_outbound_seq,
	action_id, claimed_by, claim_expires_at, manual_override, occurred_at, created_at, updated_at
	FROM inbound_reply_ledger`

// UpsertInboundReply 幂等登记入站回复处理账本。
// 已存在时不覆盖终态（replied_auto / manual_replied / ignored），但若新证据确认手机/网页已人工回复则升级为 manual_replied。
func (s *ContinuityStore) UpsertInboundReply(ctx context.Context, rec channel.InboundReplyRecord) (channel.InboundReplyRecord, bool, error) {
	now := rec.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	created := rec.CreatedAt.UTC()
	if created.IsZero() {
		created = now
	}
	readStatus := strings.TrimSpace(rec.ReadStatus)
	if readStatus == "" {
		readStatus = "unknown"
	}
	var occ any
	if rec.OccurredAt != nil && !rec.OccurredAt.IsZero() {
		t := rec.OccurredAt.UTC()
		occ = t
	}
	res := s.db.WithContext(ctx).Exec(`
		INSERT INTO inbound_reply_ledger(
			event_id, account_id, channel, thread_id, target_key, platform_msg_id, platform_seq,
			read_status, status, reason_code, reason_detail, cursor_snapshot,
			remote_outbound_id, remote_outbound_seq, action_id, manual_override, occurred_at, created_at, updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (event_id) DO NOTHING
	`, strings.TrimSpace(rec.EventID), strings.TrimSpace(rec.AccountID), string(rec.Channel),
		strings.TrimSpace(rec.ThreadID), strings.TrimSpace(rec.TargetKey), strings.TrimSpace(rec.PlatformMsgID),
		strings.TrimSpace(rec.PlatformSeq), readStatus, string(rec.Status),
		strings.TrimSpace(rec.ReasonCode), strings.TrimSpace(rec.ReasonDetail), strings.TrimSpace(rec.CursorSnapshot),
		strings.TrimSpace(rec.RemoteOutboundID), strings.TrimSpace(rec.RemoteOutboundSeq), strings.TrimSpace(rec.ActionID),
		rec.ManualOverride, occ, created, now)
	if res.Error != nil {
		return channel.InboundReplyRecord{}, false, res.Error
	}
	inserted := res.RowsAffected == 1
	if !inserted {
		// 重复采集时仅刷新已读观测与手机人工回复证据，不回退已有终态。
		if rec.Status == channel.InboundManualReplied {
			_ = s.db.WithContext(ctx).Exec(`
				UPDATE inbound_reply_ledger
				SET status = 'manual_replied',
				    read_status = CASE WHEN ? <> 'unknown' THEN ? ELSE read_status END,
				    remote_outbound_id = CASE WHEN ? <> '' THEN ? ELSE remote_outbound_id END,
				    remote_outbound_seq = CASE WHEN ? <> '' THEN ? ELSE remote_outbound_seq END,
				    reason_code = CASE WHEN ? <> '' THEN ? ELSE reason_code END,
				    reason_detail = CASE WHEN ? <> '' THEN ? ELSE reason_detail END,
				    updated_at = ?
				WHERE event_id = ? AND status IN ('pending_reply', 'needs_review')
			`, readStatus, readStatus, rec.RemoteOutboundID, rec.RemoteOutboundID,
				rec.RemoteOutboundSeq, rec.RemoteOutboundSeq, rec.ReasonCode, rec.ReasonCode,
				rec.ReasonDetail, rec.ReasonDetail, now, strings.TrimSpace(rec.EventID)).Error
		} else if readStatus != "unknown" {
			_ = s.db.WithContext(ctx).Exec(`
				UPDATE inbound_reply_ledger
				SET read_status = ?, updated_at = ?
				WHERE event_id = ? AND read_status <> ?
			`, readStatus, now, strings.TrimSpace(rec.EventID), readStatus).Error
		}
	}
	got, err := s.GetInboundReply(ctx, rec.EventID)
	if err != nil {
		return channel.InboundReplyRecord{}, inserted, err
	}
	return got, inserted, nil
}

// GetInboundReply 按事件 ID 查询处理账本记录。
func (s *ContinuityStore) GetInboundReply(ctx context.Context, eventID string) (channel.InboundReplyRecord, error) {
	var row inboundReplyRow
	if err := s.db.WithContext(ctx).Raw(inboundReplySelectSQL+" WHERE event_id = ?", strings.TrimSpace(eventID)).Scan(&row).Error; err != nil {
		return channel.InboundReplyRecord{}, err
	}
	if row.EventID == "" {
		return channel.InboundReplyRecord{}, channel.ErrContinuityNotFound
	}
	return row.toDomain(), nil
}

// ListInboundReplies 按条件列出处理账本记录。
func (s *ContinuityStore) ListInboundReplies(ctx context.Context, filter channel.InboundReplyFilter) ([]channel.InboundReplyRecord, error) {
	var args []any
	var conds []string
	if acc := strings.TrimSpace(filter.AccountID); acc != "" {
		conds = append(conds, "account_id = ?")
		args = append(args, acc)
	}
	if filter.Channel != "" {
		conds = append(conds, "channel = ?")
		args = append(args, string(filter.Channel))
	}
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, string(filter.Status))
	}
	if tid := strings.TrimSpace(filter.ThreadID); tid != "" {
		conds = append(conds, "thread_id = ?")
		args = append(args, tid)
	}
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := inboundReplySelectSQL
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY updated_at DESC, created_at DESC LIMIT ?"
	args = append(args, limit)
	var rows []inboundReplyRow
	if err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]channel.InboundReplyRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

// ClaimInboundReply 多端共享账本时原子抢占单条入站的生成/发送租约，防止两端同时生成或发送。
func (s *ContinuityStore) ClaimInboundReply(ctx context.Context, eventID, owner string, ttl time.Duration, now time.Time) (bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	expires := now.UTC().Add(ttl)
	res := s.db.WithContext(ctx).Exec(`
		UPDATE inbound_reply_ledger
		SET status = 'generating',
		    claimed_by = ?,
		    claim_expires_at = ?,
		    updated_at = ?
		WHERE event_id = ?
		  AND (
		      status = 'pending_reply'
		      OR (status = 'generating' AND (claim_expires_at IS NULL OR claim_expires_at <= ? OR claimed_by = ?))
		  )
	`, strings.TrimSpace(owner), expires, now.UTC(), strings.TrimSpace(eventID), now.UTC(), strings.TrimSpace(owner))
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected == 1, nil
}

// ReleaseInboundReply 释放生成租约并回写状态（如重试时退回 pending_reply，或失败转 needs_review）。
func (s *ContinuityStore) ReleaseInboundReply(ctx context.Context, eventID, owner string, nextStatus channel.InboundReplyStatus, reasonCode, reasonDetail string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.db.WithContext(ctx).Exec(`
		UPDATE inbound_reply_ledger
		SET status = ?,
		    claimed_by = '',
		    claim_expires_at = NULL,
		    reason_code = CASE WHEN ? <> '' THEN ? ELSE reason_code END,
		    reason_detail = CASE WHEN ? <> '' THEN ? ELSE reason_detail END,
		    updated_at = ?
		WHERE event_id = ? AND status = 'generating' AND (claimed_by = ? OR ? = '')
	`, string(nextStatus), reasonCode, reasonCode, reasonDetail, reasonDetail, now.UTC(), strings.TrimSpace(eventID), strings.TrimSpace(owner), strings.TrimSpace(owner)).Error
}

// MarkInboundReplied 标记本机已自动回复并收到平台确认回执。
func (s *ContinuityStore) MarkInboundReplied(ctx context.Context, eventID, actionID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.db.WithContext(ctx).Exec(`
		UPDATE inbound_reply_ledger
		SET status = 'replied_auto',
		    action_id = ?,
		    claimed_by = '',
		    claim_expires_at = NULL,
		    updated_at = ?
		WHERE event_id = ? AND status <> 'manual_replied'
	`, strings.TrimSpace(actionID), now.UTC(), strings.TrimSpace(eventID)).Error
}

// MarkInboundManualReplied 标记该入站已被手机/网页或操作者人工处理。
func (s *ContinuityStore) MarkInboundManualReplied(ctx context.Context, eventID, outboundID, outboundSeq, reasonCode, reasonDetail string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.db.WithContext(ctx).Exec(`
		UPDATE inbound_reply_ledger
		SET status = 'manual_replied',
		    remote_outbound_id = CASE WHEN ? <> '' THEN ? ELSE remote_outbound_id END,
		    remote_outbound_seq = CASE WHEN ? <> '' THEN ? ELSE remote_outbound_seq END,
		    reason_code = CASE WHEN ? <> '' THEN ? ELSE reason_code END,
		    reason_detail = CASE WHEN ? <> '' THEN ? ELSE reason_detail END,
		    claimed_by = '',
		    claim_expires_at = NULL,
		    updated_at = ?
		WHERE event_id = ? AND status NOT IN ('replied_auto')
	`, outboundID, outboundID, outboundSeq, outboundSeq, reasonCode, reasonCode, reasonDetail, reasonDetail, now.UTC(), strings.TrimSpace(eventID)).Error
}

// MarkInboundManualRepliedBeforeSeq 当检测到同账号在手机/网页发出的后续出站时，
// 将同一会话中序号早于该出站、且尚未自动回复的待处理入站统一标为人工已处理。
func (s *ContinuityStore) MarkInboundManualRepliedBeforeSeq(ctx context.Context, accountID string, ch event.Channel, targetKey, outboundSeq, outboundID, reasonCode, reasonDetail string, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	seq := strings.TrimSpace(outboundSeq)
	if seq == "" {
		return 0, nil
	}
	res := s.db.WithContext(ctx).Exec(`
		UPDATE inbound_reply_ledger
		SET status = 'manual_replied',
		    remote_outbound_id = ?,
		    remote_outbound_seq = ?,
		    reason_code = ?,
		    reason_detail = ?,
		    claimed_by = '',
		    claim_expires_at = NULL,
		    updated_at = ?
		WHERE account_id = ?
		  AND channel = ?
		  AND target_key = ?
		  AND status IN ('pending_reply', 'needs_review')
		  AND platform_seq <> ''
		  AND (length(platform_seq) < length(?) OR (length(platform_seq) = length(?) AND platform_seq < ?))
	`, strings.TrimSpace(outboundID), seq, strings.TrimSpace(reasonCode), strings.TrimSpace(reasonDetail), now.UTC(),
		strings.TrimSpace(accountID), string(ch), strings.TrimSpace(targetKey), seq, seq, seq)
	if res.Error != nil {
		return 0, res.Error
	}
	return res.RowsAffected, nil
}

// MarkInboundNeedsReview 将入站记录标记为待核对（如投递结果 unknown 或远端状态无法证实）。
func (s *ContinuityStore) MarkInboundNeedsReview(ctx context.Context, eventID, reasonCode, reasonDetail string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.db.WithContext(ctx).Exec(`
		UPDATE inbound_reply_ledger
		SET status = 'needs_review',
		    reason_code = ?,
		    reason_detail = ?,
		    claimed_by = '',
		    claim_expires_at = NULL,
		    updated_at = ?
		WHERE event_id = ? AND status NOT IN ('replied_auto', 'manual_replied')
	`, strings.TrimSpace(reasonCode), strings.TrimSpace(reasonDetail), now.UTC(), strings.TrimSpace(eventID)).Error
}

// ResolveInboundReply 执行操作者在面板对「待核对 / 手动关闭积压」记录的明确处理决定。
func (s *ContinuityStore) ResolveInboundReply(ctx context.Context, eventID string, decision channel.InboundResolveDecision, actor, reason string, now time.Time) (channel.InboundReplyRecord, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "operator"
	}
	reason = strings.TrimSpace(reason)
	cur, err := s.GetInboundReply(ctx, eventID)
	if err != nil {
		return channel.InboundReplyRecord{}, err
	}
	if cur.Status == channel.InboundRepliedAuto {
		return cur, fmt.Errorf("该入站已完成自动回复（action=%s），无需重复处理", cur.ActionID)
	}
	var nextStatus channel.InboundReplyStatus
	var reasonCode, reasonDetail string
	manualOverride := cur.ManualOverride
	switch decision {
	case channel.ResolveReply:
		nextStatus = channel.InboundPendingReply
		reasonCode = "manual_selected_reply"
		reasonDetail = "操作者（" + actor + "）在面板明确选择回复该积压/待核对消息"
		if reason != "" {
			reasonDetail += "：" + reason
		}
		manualOverride = true
	case channel.ResolveManualReplied:
		nextStatus = channel.InboundManualReplied
		reasonCode = "operator_marked_manual_replied"
		reasonDetail = "操作者（" + actor + "）确认已人工处理"
		if reason != "" {
			reasonDetail += "：" + reason
		}
	case channel.ResolveIgnore:
		nextStatus = channel.InboundIgnored
		reasonCode = "operator_ignored"
		reasonDetail = "操作者（" + actor + "）明确选择忽略该消息"
		if reason != "" {
			reasonDetail += "：" + reason
		}
	default:
		return channel.InboundReplyRecord{}, fmt.Errorf("未知处理决定：%s", decision)
	}
	result := s.db.WithContext(ctx).Exec(`
		UPDATE inbound_reply_ledger
		SET status = ?,
		    reason_code = ?,
		    reason_detail = ?,
		    manual_override = ?,
		    claimed_by = '',
		    claim_expires_at = NULL,
		    updated_at = ?
		WHERE event_id = ?
		  AND status <> 'replied_auto'
		  AND (NOT ? OR (status = 'needs_review' AND reason_code <> 'delivery_unknown'))
	`, string(nextStatus), reasonCode, reasonDetail, manualOverride, now.UTC(), strings.TrimSpace(eventID), decision == channel.ResolveReply)
	if result.Error != nil {
		return channel.InboundReplyRecord{}, result.Error
	}
	if result.RowsAffected == 0 {
		return cur, errors.New("该消息已处理、正在处理或有未知投递回执")
	}
	return s.GetInboundReply(ctx, eventID)
}
