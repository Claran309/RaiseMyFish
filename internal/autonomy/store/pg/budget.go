package pg

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

const budgetBucketSelectCols = `
	owner_person_id, bucket_date, scope, tokens_committed, tokens_reserved,
	calls_committed, calls_reserved, active_ms_committed, sessions_started,
	last_session_at, created_at, updated_at`

const budgetReservationSelectCols = `
	id, owner_person_id, scope, session_id, bucket_date, fencing_token,
	idempotency_key, tokens_reserved, tokens_actual, calls_reserved, calls_actual,
	status, expires_at, settled_at, created_at, updated_at`

func scanBudgetBucket(row interface{ Scan(...any) error }) (BudgetBucket, error) {
	var (
		b      BudgetBucket
		lastAt sql.NullTime
	)
	err := row.Scan(
		&b.OwnerPersonID, &b.BucketDate, &b.Scope, &b.TokensCommitted, &b.TokensReserved,
		&b.CallsCommitted, &b.CallsReserved, &b.ActiveMSCommitted, &b.SessionsStarted,
		&lastAt, &b.CreatedAt, &b.UpdatedAt,
	)
	if err != nil {
		return BudgetBucket{}, err
	}
	b.BucketDate = time.Date(b.BucketDate.Year(), b.BucketDate.Month(), b.BucketDate.Day(), 0, 0, 0, 0, time.UTC)
	b.LastSessionAt = scanNullableTime(lastAt)
	b.CreatedAt = b.CreatedAt.UTC()
	b.UpdatedAt = b.UpdatedAt.UTC()
	return b, nil
}

func scanBudgetReservation(row interface{ Scan(...any) error }) (BudgetReservation, error) {
	var (
		r         BudgetReservation
		settledAt sql.NullTime
	)
	err := row.Scan(
		&r.ID, &r.OwnerPersonID, &r.Scope, &r.SessionID, &r.BucketDate, &r.FencingToken,
		&r.IdempotencyKey, &r.TokensReserved, &r.TokensActual, &r.CallsReserved, &r.CallsActual,
		&r.Status, &r.ExpiresAt, &settledAt, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return BudgetReservation{}, err
	}
	r.BucketDate = time.Date(r.BucketDate.Year(), r.BucketDate.Month(), r.BucketDate.Day(), 0, 0, 0, 0, time.UTC)
	r.ExpiresAt = r.ExpiresAt.UTC()
	r.SettledAt = scanNullableTime(settledAt)
	r.CreatedAt = r.CreatedAt.UTC()
	r.UpdatedAt = r.UpdatedAt.UTC()
	return r, nil
}

// lockBudgetOwner 保证跨日预留、结算与多桶回收遵循同一锁序，锁随事务释放。
func lockBudgetOwner(tx *gorm.DB, owner string) error {
	if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('autonomy:budget:' || ?,0))`, owner).Error; err != nil {
		return fmt.Errorf("锁定角色预算: %w", err)
	}
	return nil
}

// ReserveBudget 在 companion_app + FORCE RLS 事务内按固定锁序（buckets -> sessions -> reservations）
// 原子预留多维预算（单会话 + 单角色日度双粒度），防止并发穿仓并拒绝过期租约与旧围栏。
func (s *Store) ReserveBudget(ctx context.Context, params ReserveBudgetParams) (BudgetReservation, error) {
	owner, err := validateOwnerPersonID(params.OwnerPersonID)
	if err != nil {
		return BudgetReservation{}, err
	}
	sid := strings.TrimSpace(params.SessionID)
	idemKey := strings.TrimSpace(params.IdempotencyKey)
	if sid == "" || idemKey == "" || params.FencingToken <= 0 {
		return BudgetReservation{}, fmt.Errorf("%w: session_id、idempotency_key 与 fencing_token 必填", ErrInvalidArgument)
	}
	if params.Tokens < 0 || params.Calls < 0 || (params.Tokens == 0 && params.Calls == 0) {
		return BudgetReservation{}, fmt.Errorf("%w: tokens 与 calls 必须非负且至少一项大于 0", ErrInvalidArgument)
	}
	if params.Tokens > DefaultSessionTokenLimit || params.Calls > DefaultSessionCallLimit {
		return BudgetReservation{}, ErrBudgetExceeded
	}
	ttl := min(params.TTL, DefaultReservationTTL)
	if ttl <= 0 {
		ttl = DefaultReservationTTL
	}
	dailyTokenLimit := min(params.DailyTokenLimit, DefaultDailyTokenLimit)
	if dailyTokenLimit <= 0 {
		dailyTokenLimit = DefaultDailyTokenLimit
	}
	dailyCallLimit := min(params.DailyCallLimit, DefaultDailyCallLimit)
	if dailyCallLimit <= 0 {
		dailyCallLimit = DefaultDailyCallLimit
	}
	resID := strings.TrimSpace(params.ID)
	if resID == "" {
		resID, err = generateID("abres")
		if err != nil {
			return BudgetReservation{}, err
		}
	}

	var out BudgetReservation
	err = s.withTenantWriteTx(ctx, owner, func(tx *gorm.DB) error {
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		// 不接受通过任意日期移出当前预算桶。跨午夜按角色串行检查滚动窗口。
		bDate := resolveBucketDate(time.Time{}, now)
		if !params.BucketDate.IsZero() && !resolveBucketDate(params.BucketDate, now).Equal(bDate) {
			return ErrInvalidArgument
		}
		if err := lockBudgetOwner(tx, owner); err != nil {
			return err
		}
		bDateLit := bucketDateLiteral(bDate)

		// 锁序 1：确保并锁定 autonomous_budget_buckets。
		if err := tx.Exec(`
			INSERT INTO autonomous_budget_buckets (owner_person_id, bucket_date, scope)
			VALUES (?, ?::date, 'self')
			ON CONFLICT (owner_person_id, bucket_date) DO NOTHING`,
			owner, bDateLit,
		).Error; err != nil {
			return fmt.Errorf("初始化预算桶失败: %w", err)
		}
		bucket, err := scanBudgetBucket(tx.Raw(
			"SELECT "+budgetBucketSelectCols+" FROM autonomous_budget_buckets WHERE owner_person_id = ? AND bucket_date = ?::date FOR UPDATE",
			owner, bDateLit,
		).Row())
		if err != nil {
			return fmt.Errorf("锁定预算桶失败: %w", err)
		}

		// 锁序 2：锁定 autonomous_sessions。
		sess, err := lockSessionForUpdate(tx, owner, sid)
		if err != nil {
			return err
		}

		now, err = dbNow(tx)
		if err != nil {
			return err
		}
		if !resolveBucketDate(time.Time{}, now).Equal(bDate) {
			return ErrBudgetExceeded
		}
		if err := checkSessionLeaseGuard(sess, now, params.FencingToken, params.LeaseOwner, false); err != nil {
			return err
		}
		// 幂等键查重（在持有桶锁与会话锁下保证并发同键不重复扣减）。
		existing, existErr := scanBudgetReservation(tx.Raw(
			"SELECT "+budgetReservationSelectCols+" FROM autonomous_budget_reservations WHERE owner_person_id = ? AND idempotency_key = ?",
			owner, idemKey,
		).Row())
		if existErr == nil {
			if existing.SessionID != sid || existing.FencingToken != params.FencingToken || existing.TokensReserved != params.Tokens || existing.CallsReserved != params.Calls {
				return ErrInvalidArgument
			}
			if existing.Status == ReservationStatusExpired || (existing.Status == ReservationStatusPending && !existing.ExpiresAt.After(now)) {
				return ErrReservationExpired
			}
			out = existing
			return nil
		}
		if !errors.Is(existErr, sql.ErrNoRows) {
			return fmt.Errorf("查重预算预留单失败: %w", existErr)
		}

		if sess.HardDeadlineAt != nil && !sess.HardDeadlineAt.After(now) {
			return fmt.Errorf("%w: 会话已超过 hard_deadline_at", ErrBudgetExceeded)
		}
		ks, err := checkActiveKillSwitchTx(tx, owner, sess.WorldID)
		if err != nil {
			return err
		}
		if ks.Active {
			return fmt.Errorf("%w: scope=%s reason=%s", ErrKillSwitchActive, ks.EffectiveScope, ks.Reason)
		}

		// 双粒度硬预算上限检查：单会话 + 单角色日度。
		if sess.TokensUsed+sess.TokensReserved+params.Tokens > sess.TokenBudgetLimit {
			return fmt.Errorf("%w: 会话 token 预算超限 (%d+%d+%d > %d)",
				ErrBudgetExceeded, sess.TokensUsed, sess.TokensReserved, params.Tokens, sess.TokenBudgetLimit)
		}
		if sess.CallsUsed+sess.CallsReserved+params.Calls > sess.CallBudgetLimit {
			return fmt.Errorf("%w: 会话调用预算超限 (%d+%d+%d > %d)",
				ErrBudgetExceeded, sess.CallsUsed, sess.CallsReserved, params.Calls, sess.CallBudgetLimit)
		}
		var tokens, calls int64
		if err := tx.Raw(`SELECT
 coalesce(sum(CASE WHEN status='settled' THEN tokens_actual ELSE tokens_reserved END),0),
 coalesce(sum(CASE WHEN status='settled' THEN calls_actual ELSE calls_reserved END),0)
 FROM autonomous_budget_reservations WHERE owner_person_id=? AND
 (status='pending' OR (status='settled' AND settled_at > rmf_now() - interval '24 hours'))`, owner).Row().Scan(&tokens, &calls); err != nil {
			return fmt.Errorf("查询滚动预算: %w", err)
		}
		if tokens+int64(params.Tokens) > int64(dailyTokenLimit) || calls+int64(params.Calls) > int64(dailyCallLimit) {
			return ErrBudgetExceeded
		}
		if bucket.TokensCommitted+bucket.TokensReserved+params.Tokens > dailyTokenLimit {
			return fmt.Errorf("%w: 日度 token 预算超限 (%d+%d+%d > %d)",
				ErrBudgetExceeded, bucket.TokensCommitted, bucket.TokensReserved, params.Tokens, dailyTokenLimit)
		}
		if bucket.CallsCommitted+bucket.CallsReserved+params.Calls > dailyCallLimit {
			return fmt.Errorf("%w: 日度调用预算超限 (%d+%d+%d > %d)",
				ErrBudgetExceeded, bucket.CallsCommitted, bucket.CallsReserved, params.Calls, dailyCallLimit)
		}

		if err := tx.Exec(`
			UPDATE autonomous_budget_buckets
			SET tokens_reserved = tokens_reserved + ?,
			    calls_reserved = calls_reserved + ?,
			    updated_at = ?
			WHERE owner_person_id = ? AND bucket_date = ?::date`,
			params.Tokens, params.Calls, now, owner, bDateLit,
		).Error; err != nil {
			return fmt.Errorf("累加日度预算预留失败: %w", err)
		}

		if err := tx.Exec(`
			UPDATE autonomous_sessions
			SET tokens_reserved = tokens_reserved + ?,
			    calls_reserved = calls_reserved + ?,
			    updated_at = ?
			WHERE owner_person_id = ? AND id = ? AND fencing_token = ?`,
			params.Tokens, params.Calls, now, owner, sid, params.FencingToken,
		).Error; err != nil {
			return fmt.Errorf("累加会话预算预留失败: %w", err)
		}

		expiresAt := now.Add(ttl)
		inserted, err := scanBudgetReservation(tx.Raw(`
			INSERT INTO autonomous_budget_reservations (
				id, owner_person_id, scope, session_id, bucket_date, fencing_token,
				idempotency_key, tokens_reserved, calls_reserved, status,
				expires_at, created_at, updated_at
			) VALUES (
				?, ?, 'self', ?, ?::date, ?,
				?, ?, ?, 'pending',
				?, ?, ?
			)
			RETURNING `+budgetReservationSelectCols,
			resID, owner, sid, bDateLit, params.FencingToken,
			idemKey, params.Tokens, params.Calls,
			expiresAt, now, now,
		).Row())
		if err != nil {
			return fmt.Errorf("写入预算预留单失败: %w", err)
		}
		out = inserted
		return nil
	})
	if err != nil {
		return BudgetReservation{}, err
	}
	return out, nil
}

// SettleBudget 按实耗结算预留单并返还差额，强制校验固定锁序、围栏令牌与租约有效性。
func (s *Store) SettleBudget(ctx context.Context, params SettleBudgetParams) (BudgetReservation, error) {
	owner, err := validateOwnerPersonID(params.OwnerPersonID)
	if err != nil {
		return BudgetReservation{}, err
	}
	resID := strings.TrimSpace(params.ReservationID)
	if resID == "" || params.FencingToken <= 0 {
		return BudgetReservation{}, fmt.Errorf("%w: reservation_id 与 fencing_token 必填", ErrInvalidArgument)
	}
	if params.ActualTokens < 0 || params.ActualCalls < 0 || params.ActiveElapsedDeltaMS < 0 {
		return BudgetReservation{}, fmt.Errorf("%w: 结算实耗与时长增量不能为负", ErrInvalidArgument)
	}

	var out BudgetReservation
	err = s.withTenantWriteTx(ctx, owner, func(tx *gorm.DB) error {
		if err := lockBudgetOwner(tx, owner); err != nil {
			return err
		}
		// 先无锁定位 (bucket_date, session_id)，随后严格按 buckets -> sessions -> reservations 顺序加锁。
		var (
			bDate     time.Time
			sessionID string
		)
		if err := tx.Raw(
			"SELECT bucket_date, session_id FROM autonomous_budget_reservations WHERE owner_person_id = ? AND id = ?",
			owner, resID,
		).Row().Scan(&bDate, &sessionID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("定位预算预留单失败: %w", err)
		}
		bDateLit := bucketDateLiteral(bDate)

		_, err = scanBudgetBucket(tx.Raw(
			"SELECT "+budgetBucketSelectCols+" FROM autonomous_budget_buckets WHERE owner_person_id = ? AND bucket_date = ?::date FOR UPDATE",
			owner, bDateLit,
		).Row())
		if err != nil {
			return fmt.Errorf("锁定结算预算桶失败: %w", err)
		}
		sess, err := lockSessionForUpdate(tx, owner, sessionID)
		if err != nil {
			return err
		}
		res, err := scanBudgetReservation(tx.Raw(
			"SELECT "+budgetReservationSelectCols+" FROM autonomous_budget_reservations WHERE owner_person_id = ? AND id = ? FOR UPDATE",
			owner, resID,
		).Row())
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("锁定预算预留单失败: %w", err)
		}

		switch res.Status {
		case ReservationStatusExpired:
			return ErrReservationExpired
		case ReservationStatusSettled:
			if res.FencingToken == params.FencingToken &&
				res.TokensActual == params.ActualTokens &&
				res.CallsActual == params.ActualCalls {
				out = res
				return nil
			}
			return ErrReservationNotPending
		case ReservationStatusPending:
		default:
			return ErrReservationNotPending
		}

		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		if !res.ExpiresAt.After(now) {
			return ErrReservationExpired
		}
		if params.ActualTokens > res.TokensReserved || params.ActualCalls > res.CallsReserved {
			return ErrBudgetExceeded
		}
		if res.FencingToken != params.FencingToken {
			return fmt.Errorf("%w: 预留单围栏令牌不匹配", ErrStaleFencingToken)
		}
		if err := checkSessionLeaseGuard(sess, now, params.FencingToken, params.LeaseOwner, true); err != nil {
			return err
		}

		if err := chargeActiveTime(tx, sess, now, params.ActiveElapsedDeltaMS); err != nil {
			return err
		}
		if err := tx.Exec(`
			UPDATE autonomous_budget_buckets
			SET tokens_reserved = GREATEST(0, tokens_reserved - ?),
			    tokens_committed = tokens_committed + ?,
			    calls_reserved = GREATEST(0, calls_reserved - ?),
			    calls_committed = calls_committed + ?,

			    updated_at = ?
			WHERE owner_person_id = ? AND bucket_date = ?::date`,
			res.TokensReserved, params.ActualTokens,
			res.CallsReserved, params.ActualCalls,
			now,
			owner, bDateLit,
		).Error; err != nil {
			return fmt.Errorf("结算日度预算桶失败: %w", err)
		}

		if err := tx.Exec(`
			UPDATE autonomous_sessions
			SET tokens_reserved = GREATEST(0, tokens_reserved - ?),
			    tokens_used = tokens_used + ?,
			    calls_reserved = GREATEST(0, calls_reserved - ?),
			    calls_used = calls_used + ?,
			    active_elapsed_ms = active_elapsed_ms + ?,
			    updated_at = ?
			WHERE owner_person_id = ? AND id = ? AND fencing_token = ?`,
			res.TokensReserved, params.ActualTokens,
			res.CallsReserved, params.ActualCalls,
			params.ActiveElapsedDeltaMS, now,
			owner, sessionID, params.FencingToken,
		).Error; err != nil {
			return fmt.Errorf("结算会话预算失败: %w", err)
		}

		settled, err := scanBudgetReservation(tx.Raw(`
			UPDATE autonomous_budget_reservations
			SET status = 'settled',
			    tokens_actual = ?,
			    calls_actual = ?,
			    settled_at = ?,
			    updated_at = ?
			WHERE owner_person_id = ? AND id = ? AND status = 'pending'
			RETURNING `+budgetReservationSelectCols,
			params.ActualTokens, params.ActualCalls, now, now, owner, resID,
		).Row())
		if err != nil {
			return fmt.Errorf("标记预算预留单已结算失败: %w", err)
		}
		out = settled
		return nil
	})
	if err != nil {
		return BudgetReservation{}, err
	}
	return out, nil
}
