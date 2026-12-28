package pg

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// ExpireBudgetReservations 回收指定角色下全部已超时（expires_at <= rmf_now()）的僵尸 pending 预留，
// 严格遵循 buckets -> sessions -> reservations 锁序，原子返还日度桶与会话预留额度。
func (s *Store) ExpireBudgetReservations(ctx context.Context, ownerPersonID string) (ExpireBudgetResult, error) {
	owner, err := validateOwnerPersonID(ownerPersonID)
	if err != nil {
		return ExpireBudgetResult{}, err
	}

	var result ExpireBudgetResult
	err = s.withTenantWriteTx(ctx, owner, func(tx *gorm.DB) error {
		now, err := dbNow(tx)
		if err != nil {
			return err
		}

		if err := lockBudgetOwner(tx, owner); err != nil {
			return err
		}
		var dates []time.Time
		if err := func() error {
			dateRows, err := tx.Raw(`
			SELECT DISTINCT bucket_date
			FROM autonomous_budget_reservations
			WHERE owner_person_id = ? AND status = 'pending' AND expires_at <= ?
			ORDER BY bucket_date ASC`,
				owner, now,
			).Rows()
			if err != nil {
				return fmt.Errorf("扫描过期预算预留日期失败: %w", err)
			}
			defer func() { _ = dateRows.Close() }()
			for dateRows.Next() {
				var d time.Time
				if err := dateRows.Scan(&d); err != nil {

					return fmt.Errorf("扫描过期预算日期失败: %w", err)
				}
				dates = append(dates, d)
			}
			return dateRows.Err()
		}(); err != nil {
			return err
		}

		for _, bDate := range dates {
			bDateLit := bucketDateLiteral(bDate)

			// 锁序 1：锁定该日预算桶。
			if err := tx.Exec(`
				SELECT 1 FROM autonomous_budget_buckets
				WHERE owner_person_id = ? AND bucket_date = ?::date
				FOR UPDATE`,
				owner, bDateLit,
			).Error; err != nil {
				return fmt.Errorf("锁定回收预算桶失败: %w", err)
			}

			// 锁序 2：按 id 升序锁定涉及的会话。
			if err := tx.Exec(`
				SELECT id FROM autonomous_sessions
				WHERE owner_person_id = ?
				  AND id IN (
				      SELECT DISTINCT session_id
				      FROM autonomous_budget_reservations
				      WHERE owner_person_id = ? AND bucket_date = ?::date AND status = 'pending' AND expires_at <= ?
				  )
				ORDER BY id ASC
				FOR UPDATE`,
				owner, owner, bDateLit, now,
			).Error; err != nil {
				return fmt.Errorf("锁定回收关联会话失败: %w", err)
			}

			// 锁序 3：原子将 pending 且已过期的预留置为 expired 并汇总返还量。
			type delta struct {
				tokens int
				calls  int
			}
			perSession := make(map[string]delta)
			var (
				bucketTokens int
				bucketCalls  int
			)
			if err := func() error {
				expRows, err := tx.Raw(`
				UPDATE autonomous_budget_reservations
				SET status = 'expired',
				    updated_at = ?
				WHERE owner_person_id = ?
				  AND bucket_date = ?::date
				  AND status = 'pending'
				  AND expires_at <= ?
				RETURNING session_id, tokens_reserved, calls_reserved`,
					now, owner, bDateLit, now,
				).Rows()
				if err != nil {
					return fmt.Errorf("更新僵尸预留单状态失败: %w", err)
				}

				defer func() { _ = expRows.Close() }()
				for expRows.Next() {
					var (
						sid string
						tk  int
						cl  int
					)
					if err := expRows.Scan(&sid, &tk, &cl); err != nil {

						return fmt.Errorf("扫描僵尸预留返还明细失败: %w", err)
					}
					result.ExpiredCount++
					result.ReclaimedTokens += tk
					result.ReclaimedCalls += cl
					bucketTokens += tk
					bucketCalls += cl
					d := perSession[sid]
					d.tokens += tk
					d.calls += cl
					perSession[sid] = d
				}
				return expRows.Err()
			}(); err != nil {
				return err
			}

			if bucketTokens > 0 || bucketCalls > 0 {
				if err := tx.Exec(`
					UPDATE autonomous_budget_buckets
					SET tokens_reserved = GREATEST(0, tokens_reserved - ?),
					    calls_reserved = GREATEST(0, calls_reserved - ?),
					    updated_at = ?
					WHERE owner_person_id = ? AND bucket_date = ?::date`,
					bucketTokens, bucketCalls, now, owner, bDateLit,
				).Error; err != nil {
					return fmt.Errorf("返还日度预算桶预留额度失败: %w", err)
				}
			}

			for sid, d := range perSession {
				if err := tx.Exec(`
					UPDATE autonomous_sessions
					SET tokens_reserved = GREATEST(0, tokens_reserved - ?),
					    calls_reserved = GREATEST(0, calls_reserved - ?),
					    updated_at = ?
					WHERE owner_person_id = ? AND id = ?`,
					d.tokens, d.calls, now, owner, sid,
				).Error; err != nil {
					return fmt.Errorf("返还会话预留额度失败: %w", err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return ExpireBudgetResult{}, err
	}
	return result, nil
}

// GetBudgetBucket 查询指定角色在给定日期的日度预算聚合状态。
func (s *Store) GetBudgetBucket(ctx context.Context, ownerPersonID string, bucketDate time.Time) (BudgetBucket, error) {
	owner, err := validateOwnerPersonID(ownerPersonID)
	if err != nil {
		return BudgetBucket{}, err
	}
	var out BudgetBucket
	err = s.withTenantReadTx(ctx, owner, func(tx *gorm.DB) error {
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		bDateLit := bucketDateLiteral(resolveBucketDate(bucketDate, now))
		bucket, err := scanBudgetBucket(tx.Raw(
			"SELECT "+budgetBucketSelectCols+" FROM autonomous_budget_buckets WHERE owner_person_id = ? AND bucket_date = ?::date",
			owner, bDateLit,
		).Row())
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("查询日度预算桶失败: %w", err)
		}
		out = bucket
		return nil
	})
	if err != nil {
		return BudgetBucket{}, err
	}
	return out, nil
}
