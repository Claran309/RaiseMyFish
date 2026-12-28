package pg

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

// RequestPreempt 由 System 1 异步发起抢占标记并广播 NOTIFY，不阻塞前台对话。
func (s *Store) RequestPreempt(ctx context.Context, ownerPersonID, sessionID, reason string) (Session, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return Session{}, fmt.Errorf("%w: session_id 不能为空", ErrInvalidArgument)
	}
	var out Session
	err := s.withTenantWriteTx(ctx, ownerPersonID, func(tx *gorm.DB) error {
		sess, err := lockSessionForUpdate(tx, strings.TrimSpace(ownerPersonID), sid)
		if err != nil {
			return err
		}
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		if sess.Status != SessionStatusLeasedRunning && sess.Status != SessionStatusPreempting {
			return fmt.Errorf("%w: 仅 leased_running/preempting 会话可抢占，当前 %s", ErrInvalidTransition, sess.Status)
		}
		row := tx.Raw(`
			UPDATE autonomous_sessions
			SET status = 'preempting',
			    preempt_requested_at = COALESCE(preempt_requested_at, ?),
			    preempt_reason = ?,
			    updated_at = ?
			WHERE owner_person_id = ? AND id = ?
			RETURNING `+sessionSelectCols,
			now, strings.TrimSpace(reason), now, sess.OwnerPersonID, sess.ID,
		).Row()
		updated, err := scanSession(row)
		if err != nil {
			return fmt.Errorf("标记会话抢占失败: %w", err)
		}
		if err := tx.Exec("SELECT pg_notify('autonomous_preempt', ?)", sess.OwnerPersonID+":"+sess.ID).Error; err != nil {
			return fmt.Errorf("发送抢占通知失败: %w", err)
		}
		out = updated
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	return out, nil
}

// GetHandoffBrief 为 System 1 提供基于部分索引的低延迟近况点查。
func (s *Store) GetHandoffBrief(ctx context.Context, ownerPersonID string) (HandoffBrief, bool, error) {
	var (
		out   HandoffBrief
		found bool
	)
	err := s.withTenantReadTx(ctx, ownerPersonID, func(tx *gorm.DB) error {
		row := tx.Raw(`
			SELECT id, world_id, status, handoff_brief, updated_at
			FROM autonomous_sessions
			WHERE owner_person_id = ?
			  AND status IN ('leased_running', 'preempting', 'paused_handoff')
			ORDER BY updated_at DESC
			LIMIT 1`,
			strings.TrimSpace(ownerPersonID),
		).Row()
		err := row.Scan(&out.SessionID, &out.WorldID, &out.Status, &out.HandoffBrief, &out.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读取前台抢占近况失败: %w", err)
		}
		out.UpdatedAt = out.UpdatedAt.UTC()
		found = true
		return nil
	})
	if err != nil {
		return HandoffBrief{}, false, err
	}
	return out, found, nil
}

// SaveCheckpoint 在校验围栏与租约有效后落盘断点游标与 handoff_brief。
func (s *Store) SaveCheckpoint(ctx context.Context, params SaveCheckpointParams) (Session, error) {
	sid := strings.TrimSpace(params.SessionID)
	if sid == "" || params.FencingToken <= 0 {
		return Session{}, fmt.Errorf("%w: session_id 与 fencing_token 必填", ErrInvalidArgument)
	}
	if params.StepSeq < 0 || params.ActiveElapsedDeltaMS < 0 {
		return Session{}, fmt.Errorf("%w: step_seq 与 active_elapsed_delta_ms 不能为负", ErrInvalidArgument)
	}
	cpJSON, err := normalizeJSONObject(params.CheckpointJSON)
	if err != nil {
		return Session{}, err
	}

	var out Session
	err = s.withTenantWriteTx(ctx, params.OwnerPersonID, func(tx *gorm.DB) error {
		if err := lockBudgetOwner(tx, strings.TrimSpace(params.OwnerPersonID)); err != nil {
			return err
		}
		sess, err := lockSessionForUpdate(tx, strings.TrimSpace(params.OwnerPersonID), sid)
		if err != nil {
			return err
		}
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		if err := checkSessionLeaseGuard(sess, now, params.FencingToken, params.LeaseOwner, true); err != nil {
			return err
		}
		if err := chargeActiveTime(tx, sess, now, params.ActiveElapsedDeltaMS); err != nil {
			return err
		}
		nextElapsed := sess.ActiveElapsedMS + params.ActiveElapsedDeltaMS
		if nextElapsed > sess.ActiveMSBudgetLimit {
			return fmt.Errorf("%w: 累计活跃时长超限", ErrBudgetExceeded)
		}
		brief := sess.HandoffBrief
		if params.HandoffBrief != nil {
			brief = *params.HandoffBrief
		}
		row := tx.Raw(`
			UPDATE autonomous_sessions
			SET checkpoint_json = ?::jsonb,
			    handoff_brief = ?,
			    step_seq = GREATEST(step_seq, ?),
			    active_elapsed_ms = ?,
			    updated_at = ?
			WHERE owner_person_id = ? AND id = ? AND fencing_token = ?
			RETURNING `+sessionSelectCols,
			cpJSON, brief, params.StepSeq, nextElapsed, now,
			sess.OwnerPersonID, sess.ID, params.FencingToken,
		).Row()
		updated, err := scanSession(row)
		if err != nil {
			return fmt.Errorf("保存会话断点快照失败: %w", err)
		}
		out = updated
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	return out, nil
}

// TransitionSessionStatus 执行受控状态迁移，强制校验合法路径、围栏令牌与租约未过期。
func (s *Store) TransitionSessionStatus(ctx context.Context, params TransitionSessionParams) (Session, error) {
	sid := strings.TrimSpace(params.SessionID)
	target := strings.TrimSpace(params.TargetStatus)
	if sid == "" || target == "" {
		return Session{}, fmt.Errorf("%w: session_id 与 target_status 必填", ErrInvalidArgument)
	}
	if params.ActiveElapsedDeltaMS < 0 {
		return Session{}, fmt.Errorf("%w: active_elapsed_delta_ms 不能为负", ErrInvalidArgument)
	}
	var cpOverride string
	if len(params.CheckpointJSON) > 0 {
		var err error
		cpOverride, err = normalizeJSONObject(params.CheckpointJSON)
		if err != nil {
			return Session{}, err
		}
	}

	var out Session
	err := s.withTenantWriteTx(ctx, params.OwnerPersonID, func(tx *gorm.DB) error {
		if err := lockBudgetOwner(tx, strings.TrimSpace(params.OwnerPersonID)); err != nil {
			return err
		}
		sess, err := lockSessionForUpdate(tx, strings.TrimSpace(params.OwnerPersonID), sid)
		if err != nil {
			return err
		}

		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		var (
			nextLeaseOwner = sess.LeaseOwner
			nextLeaseUntil = sess.LeaseUntil
			nextPreemptAt  = sess.PreemptRequestedAt
			nextPreemptRsn = sess.PreemptReason
			nextPausedAt   = sess.PausedAt
			nextCompleted  = sess.CompletedAt
		)

		switch sess.Status {
		case SessionStatusLeasedRunning, SessionStatusPreempting:
			if err := checkSessionLeaseGuard(sess, now, params.FencingToken, params.LeaseOwner, true); err != nil {
				return err
			}
			switch target {
			case SessionStatusPausedHandoff:
				nextLeaseOwner = ""
				nextLeaseUntil = nil
				t := now
				nextPausedAt = &t
			case SessionStatusCompleted, SessionStatusBudgetExceeded, SessionStatusKilledSwitch, SessionStatusAbandonedStale, SessionStatusDeadLetter:
				nextLeaseOwner = ""
				nextLeaseUntil = nil
				t := now
				nextCompleted = &t
			default:
				return fmt.Errorf("%w: %s -> %s 不允许", ErrInvalidTransition, sess.Status, target)
			}
		case SessionStatusPausedHandoff:
			if sess.FencingToken != params.FencingToken {
				return fmt.Errorf("%w: 期望 token=%d 实际=%d", ErrStaleFencingToken, sess.FencingToken, params.FencingToken)
			}
			switch target {
			case SessionStatusQueued:
				nextPreemptAt = nil
				nextPreemptRsn = ""
				nextPausedAt = nil
			case SessionStatusAbandonedStale, SessionStatusKilledSwitch:
				t := now
				nextCompleted = &t
			default:
				return fmt.Errorf("%w: %s -> %s 不允许", ErrInvalidTransition, sess.Status, target)
			}
		case SessionStatusQueued:
			if sess.FencingToken != params.FencingToken {
				return ErrStaleFencingToken
			}
			switch target {
			case SessionStatusAbandonedStale, SessionStatusKilledSwitch, SessionStatusBudgetExceeded:
				t := now
				nextCompleted = &t
			default:
				return fmt.Errorf("%w: %s -> %s 不允许", ErrInvalidTransition, sess.Status, target)
			}
		default:
			return fmt.Errorf("%w: 终态 %s 不允许继续迁移", ErrInvalidTransition, sess.Status)
		}

		if err := chargeActiveTime(tx, sess, now, params.ActiveElapsedDeltaMS); err != nil {
			return err
		}
		cpJSON := string(sess.CheckpointJSON)
		if cpOverride != "" {
			cpJSON = cpOverride
		}
		brief := sess.HandoffBrief
		if params.HandoffBrief != nil {
			brief = *params.HandoffBrief
		}
		lastErr := sess.LastError
		if strings.TrimSpace(params.LastError) != "" {
			lastErr = strings.TrimSpace(params.LastError)
		}

		row := tx.Raw(`
			UPDATE autonomous_sessions
			SET status = ?,
 attempt_count = CASE WHEN ?='queued' THEN 0 ELSE attempt_count END,
			    lease_owner = ?,
			    lease_until = ?,
			    preempt_requested_at = ?,
			    preempt_reason = ?,
			    handoff_brief = ?,
			    checkpoint_json = ?::jsonb,
			    active_elapsed_ms = ?,
			    last_error = ?,
			    paused_at = ?,
			    completed_at = ?,
			    updated_at = ?
			WHERE owner_person_id = ? AND id = ?
			RETURNING `+sessionSelectCols,
			target, target, nextLeaseOwner, nextLeaseUntil, nextPreemptAt, nextPreemptRsn,
			brief, cpJSON, sess.ActiveElapsedMS+params.ActiveElapsedDeltaMS,
			lastErr, nextPausedAt, nextCompleted, now,
			sess.OwnerPersonID, sess.ID,
		).Row()
		updated, err := scanSession(row)
		if err != nil {
			return fmt.Errorf("迁移会话状态失败: %w", err)
		}
		out = updated
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	return out, nil
}
