package pg

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

const sessionSelectCols = `
	id, owner_person_id, scope, world_id, status, goal_hint, intention_json::text,
	lease_owner, lease_until, fencing_token, attempt_count, max_attempts,
	preempt_requested_at, preempt_reason, handoff_brief, checkpoint_json::text,
	step_seq, tokens_used, tokens_reserved, calls_used, calls_reserved,
	active_elapsed_ms, token_budget_limit, call_budget_limit, active_ms_budget_limit,
	hard_deadline_at, last_error, paused_at, completed_at, created_at, updated_at`

func scanSession(row interface{ Scan(...any) error }) (Session, error) {
	var (
		s              Session
		intentionText  string
		checkpointText string
		leaseUntil     sql.NullTime
		preemptAt      sql.NullTime
		hardDeadline   sql.NullTime
		pausedAt       sql.NullTime
		completedAt    sql.NullTime
	)
	err := row.Scan(
		&s.ID, &s.OwnerPersonID, &s.Scope, &s.WorldID, &s.Status, &s.GoalHint, &intentionText,
		&s.LeaseOwner, &leaseUntil, &s.FencingToken, &s.AttemptCount, &s.MaxAttempts,
		&preemptAt, &s.PreemptReason, &s.HandoffBrief, &checkpointText,
		&s.StepSeq, &s.TokensUsed, &s.TokensReserved, &s.CallsUsed, &s.CallsReserved,
		&s.ActiveElapsedMS, &s.TokenBudgetLimit, &s.CallBudgetLimit, &s.ActiveMSBudgetLimit,
		&hardDeadline, &s.LastError, &pausedAt, &completedAt, &s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		return Session{}, err
	}
	s.IntentionJSON = json.RawMessage(intentionText)
	s.CheckpointJSON = json.RawMessage(checkpointText)
	s.LeaseUntil = scanNullableTime(leaseUntil)
	s.PreemptRequestedAt = scanNullableTime(preemptAt)
	s.HardDeadlineAt = scanNullableTime(hardDeadline)
	s.PausedAt = scanNullableTime(pausedAt)
	s.CompletedAt = scanNullableTime(completedAt)
	s.CreatedAt = s.CreatedAt.UTC()
	s.UpdatedAt = s.UpdatedAt.UTC()
	return s, nil
}

func lockSessionForUpdate(tx *gorm.DB, ownerPersonID, sessionID string) (Session, error) {
	row := tx.Raw(
		"SELECT "+sessionSelectCols+" FROM autonomous_sessions WHERE owner_person_id = ? AND id = ? FOR UPDATE",
		ownerPersonID, sessionID,
	).Row()
	sess, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("锁定自主会话失败: %w", err)
	}
	return sess, nil
}

// CreateSession 在 companion_app + FORCE RLS 写事务内创建新自主会话，
// 同事务校验三级急停、可选按日频次/冷却上限与单世界单活跃唯一约束。
func (s *Store) CreateSession(ctx context.Context, params CreateSessionParams) (Session, error) {
	owner, err := validateOwnerPersonID(params.OwnerPersonID)
	if err != nil {
		return Session{}, err
	}
	worldID := strings.TrimSpace(params.WorldID)
	if worldID == "" {
		return Session{}, fmt.Errorf("%w: world_id 不能为空", ErrInvalidArgument)
	}
	sessionID := strings.TrimSpace(params.ID)
	if sessionID == "" {
		sessionID, err = generateID("asess")
		if err != nil {
			return Session{}, err
		}
	}
	intentionJSON, err := normalizeJSONObject(params.IntentionJSON)
	if err != nil {
		return Session{}, err
	}
	maxAttempts := params.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	tokenLimit := min(params.TokenBudgetLimit, DefaultSessionTokenLimit)
	if tokenLimit <= 0 {
		tokenLimit = DefaultSessionTokenLimit
	}
	callLimit := min(params.CallBudgetLimit, DefaultSessionCallLimit)
	if callLimit <= 0 {
		callLimit = DefaultSessionCallLimit
	}
	activeMSLimit := min(params.ActiveMSBudgetLimit, DefaultSessionActiveMSLimit)
	if activeMSLimit <= 0 {
		activeMSLimit = DefaultSessionActiveMSLimit
	}

	var out Session
	err = s.withTenantWriteTx(ctx, owner, func(tx *gorm.DB) error {
		now, err := dbNow(tx)
		if err != nil {
			return err
		}

		// 全局锁顺序第 1 级：如启用按日会话频次/冷却校验，先锁 autonomous_budget_buckets。
		if params.MaxDailySessions > 0 || params.MinSessionInterval > 0 {
			bDate := resolveBucketDate(params.BucketDate, now)
			bDateLit := bucketDateLiteral(bDate)
			if err := tx.Exec(`
				INSERT INTO autonomous_budget_buckets (owner_person_id, bucket_date, scope)
				VALUES (?, ?::date, 'self')
				ON CONFLICT (owner_person_id, bucket_date) DO NOTHING`,
				owner, bDateLit,
			).Error; err != nil {
				return fmt.Errorf("初始化日度预算桶失败: %w", err)
			}
			var sessionsStarted int
			var lastSessionAt sql.NullTime
			if err := tx.Raw(`
				SELECT sessions_started, last_session_at
				FROM autonomous_budget_buckets
				WHERE owner_person_id = ? AND bucket_date = ?::date
				FOR UPDATE`,
				owner, bDateLit,
			).Row().Scan(&sessionsStarted, &lastSessionAt); err != nil {
				return fmt.Errorf("锁定日度预算桶失败: %w", err)
			}
			if params.MaxDailySessions > 0 && sessionsStarted >= params.MaxDailySessions {
				return fmt.Errorf("%w: 每日会话数已达上限 %d", ErrBudgetExceeded, params.MaxDailySessions)
			}
			if params.MinSessionInterval > 0 && lastSessionAt.Valid && now.Sub(lastSessionAt.Time.UTC()) < params.MinSessionInterval {
				return fmt.Errorf("%w: 距上次会话不足冷却间隔 %s", ErrBudgetExceeded, params.MinSessionInterval)
			}
			if err := tx.Exec(`
				UPDATE autonomous_budget_buckets
				SET sessions_started = sessions_started + 1,
				    last_session_at = ?,
				    updated_at = ?
				WHERE owner_person_id = ? AND bucket_date = ?::date`,
				now, now, owner, bDateLit,
			).Error; err != nil {
				return fmt.Errorf("更新日度会话计数失败: %w", err)
			}
		}

		ks, err := checkActiveKillSwitchTx(tx, owner, worldID)
		if err != nil {
			return err
		}
		if ks.Active {
			return fmt.Errorf("%w: scope=%s reason=%s", ErrKillSwitchActive, ks.EffectiveScope, ks.Reason)
		}

		var hardDeadline any
		if params.HardDeadlineAt != nil && !params.HardDeadlineAt.IsZero() {
			hardDeadline = params.HardDeadlineAt.UTC()
		}

		row := tx.Raw(`
			INSERT INTO autonomous_sessions (
				id, owner_person_id, scope, world_id, status, goal_hint, intention_json,
				handoff_brief, max_attempts, token_budget_limit, call_budget_limit,
				active_ms_budget_limit, hard_deadline_at, created_at, updated_at
			) VALUES (
				?, ?, 'self', ?, 'queued', ?, ?::jsonb,
				?, ?, ?, ?,
				?, ?, ?, ?
			)
			RETURNING `+sessionSelectCols,
			sessionID, owner, worldID, params.GoalHint, intentionJSON,
			params.HandoffBrief, maxAttempts, tokenLimit, callLimit,
			activeMSLimit, hardDeadline, now, now,
		).Row()
		sess, err := scanSession(row)
		if err != nil {
			if isPGConstraint(err, "23505", "uq_autonomous_sessions_active_owner_world") {
				return ErrActiveSessionExists
			}
			return fmt.Errorf("创建自主会话失败: %w", err)
		}
		out = sess
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	return out, nil
}

// ClaimNextTicket 以非特权 companion_app 调用 SECURITY DEFINER 领票函数，
// 原子 SKIP LOCKED 认领并仅返回 (owner_person_id, session_id) 纯票据，
// 随后立即切回该角色的 FORCE RLS 只读事务读取围栏与租约元数据。
func (s *Store) ClaimNextTicket(ctx context.Context, leaseOwner string, leaseTTL time.Duration) (ClaimTicket, bool, error) {
	worker := strings.TrimSpace(leaseOwner)
	if worker == "" {
		return ClaimTicket{}, false, fmt.Errorf("%w: lease_owner 不能为空", ErrInvalidArgument)
	}
	if leaseTTL <= 0 {
		leaseTTL = DefaultLeaseTTL
	}
	if leaseTTL > DefaultLeaseTTL {
		return ClaimTicket{}, false, fmt.Errorf("%w: lease_ttl 不能超过 %s", ErrInvalidArgument, DefaultLeaseTTL)
	}

	var (
		ticket ClaimTicket
		found  bool
	)
	err := s.withDispatchTx(ctx, func(tx *gorm.DB) error {
		row := tx.Raw(
			`SELECT owner_person_id, session_id
			 FROM autonomous_claim_next_ticket(?, (?::double precision * interval '1 second'))`,
			worker, leaseTTL.Seconds(),
		).Row()
		err := row.Scan(&ticket.OwnerPersonID, &ticket.SessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("领票认领自主会话失败: %w", err)
		}
		// 票据不带围栏。保持同一行锁与非特权角色，仅将事务局部身份绑定到领到的角色。
		if err := tx.Exec("SELECT set_config('app.person_id', ?, true)", ticket.OwnerPersonID).Error; err != nil {
			return fmt.Errorf("绑定领票角色: %w", err)
		}
		if err := tx.Raw(`SELECT fencing_token, lease_until, attempt_count FROM autonomous_sessions
 WHERE owner_person_id=? AND id=? AND lease_owner=? AND status='leased_running'`, ticket.OwnerPersonID, ticket.SessionID, worker).Row().Scan(&ticket.FencingToken, &ticket.LeaseUntil, &ticket.AttemptCount); err != nil {
			return fmt.Errorf("复核当次租约: %w", err)
		}
		if err := tx.Exec(`UPDATE autonomous_step_attempts SET status='interrupted_verify_before_retry', updated_at=rmf_now()
 WHERE owner_person_id=? AND session_id=? AND side_effect='non_idempotent'
 AND status='in_flight' AND fencing_token < ?`, ticket.OwnerPersonID, ticket.SessionID, ticket.FencingToken).Error; err != nil {
			return fmt.Errorf("标记需核验动作: %w", err)
		}
		ticket.LeaseUntil = ticket.LeaseUntil.UTC()
		found = true
		return nil
	})
	if err != nil {
		return ClaimTicket{}, false, err
	}
	return ticket, found, nil
}

// GetSession 在 companion_app + FORCE RLS 只读事务中读取会话详情。
func (s *Store) GetSession(ctx context.Context, ownerPersonID, sessionID string) (Session, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return Session{}, fmt.Errorf("%w: session_id 不能为空", ErrInvalidArgument)
	}
	var out Session
	err := s.withTenantReadTx(ctx, ownerPersonID, func(tx *gorm.DB) error {
		row := tx.Raw(
			"SELECT "+sessionSelectCols+" FROM autonomous_sessions WHERE owner_person_id = ? AND id = ?",
			strings.TrimSpace(ownerPersonID), sid,
		).Row()
		sess, err := scanSession(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("查询自主会话失败: %w", err)
		}
		out = sess
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	return out, nil
}

// RenewLease 在带围栏和租约未过期校验的前提下续租，并回读抢占标志与急停状态。
func (s *Store) RenewLease(ctx context.Context, params RenewLeaseParams) (LeaseRenewal, error) {
	sid := strings.TrimSpace(params.SessionID)
	worker := strings.TrimSpace(params.LeaseOwner)
	if sid == "" || worker == "" || params.FencingToken <= 0 {
		return LeaseRenewal{}, fmt.Errorf("%w: session_id、lease_owner 与 fencing_token 均必填", ErrInvalidArgument)
	}
	if params.ActiveElapsedDeltaMS < 0 {
		return LeaseRenewal{}, fmt.Errorf("%w: active_elapsed_delta_ms 不能为负", ErrInvalidArgument)
	}
	ttl := min(params.LeaseTTL, DefaultLeaseTTL)
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}

	var out LeaseRenewal
	err := s.withTenantWriteTx(ctx, params.OwnerPersonID, func(tx *gorm.DB) error {
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		sess, err := lockSessionForUpdate(tx, strings.TrimSpace(params.OwnerPersonID), sid)
		if err != nil {
			return err
		}
		if err := checkSessionLeaseGuard(sess, now, params.FencingToken, worker, true); err != nil {
			return err
		}
		if sess.HardDeadlineAt != nil && !sess.HardDeadlineAt.After(now) {
			return fmt.Errorf("%w: 已超过会话 hard_deadline_at", ErrBudgetExceeded)
		}
		nextElapsed := sess.ActiveElapsedMS + params.ActiveElapsedDeltaMS
		if nextElapsed > sess.ActiveMSBudgetLimit {
			return fmt.Errorf("%w: 累计活跃时长超限 %d > %d", ErrBudgetExceeded, nextElapsed, sess.ActiveMSBudgetLimit)
		}

		ks, err := checkActiveKillSwitchTx(tx, sess.OwnerPersonID, sess.WorldID)
		if err != nil {
			return err
		}
		if ks.Active {
			return fmt.Errorf("%w: scope=%s reason=%s", ErrKillSwitchActive, ks.EffectiveScope, ks.Reason)
		}

		newLeaseUntil := now.Add(ttl)
		if err := tx.Exec(`
			UPDATE autonomous_sessions
			SET lease_until = ?,
			    active_elapsed_ms = ?,
			    updated_at = ?
			WHERE owner_person_id = ? AND id = ? AND fencing_token = ?`,
			newLeaseUntil, nextElapsed, now, sess.OwnerPersonID, sess.ID, params.FencingToken,
		).Error; err != nil {
			return fmt.Errorf("续租自主会话失败: %w", err)
		}

		out = LeaseRenewal{
			SessionID:        sess.ID,
			Status:           sess.Status,
			FencingToken:     sess.FencingToken,
			LeaseUntil:       newLeaseUntil,
			PreemptRequested: sess.PreemptRequestedAt != nil || sess.Status == SessionStatusPreempting,
			PreemptReason:    sess.PreemptReason,
			ActiveElapsedMS:  nextElapsed,
		}
		return nil
	})
	if err != nil {
		return LeaseRenewal{}, err
	}
	return out, nil
}
