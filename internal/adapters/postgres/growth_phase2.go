package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
)

// AcquirePhase2Lease 按规范化后的 (owner_person_id, consolidation_scope) 原子获取单行租约。
// global_self 统一归口至唯一主体 person:owner，杜绝不同 owner 并发获取多条全局租约。
func (g *GrowthStore) AcquirePhase2Lease(ctx context.Context, ownerPersonID, consolidationScope, ownerToken string, leaseTTL time.Duration) (*c.GrowthLeaseClaim, error) {
	if strings.TrimSpace(ownerToken) == "" {
		return nil, errors.New("ownership_token 不能为空")
	}
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	if leaseTTL <= 0 {
		leaseTTL = c.DefaultPhase2LeaseTTL
	}
	leaseScope := event.ScopeSystem
	if c.IsPrivateDMScope(canonScope) {
		leaseScope = event.ScopeUserPrivate
	}

	var claim *c.GrowthLeaseClaim
	err = WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		if err := tx.Exec(`
			INSERT INTO growth_consolidation_leases (
				owner_person_id, consolidation_scope, scope, status, created_at, updated_at
			) VALUES (?, ?, ?, 'idle', rmf_now(), rmf_now())
			ON CONFLICT (owner_person_id, consolidation_scope) DO NOTHING`,
			canonOwner, canonScope, string(leaseScope),
		).Error; err != nil {
			return err
		}

		row := tx.Raw(`
			UPDATE growth_consolidation_leases
			SET status = 'running',
			    fencing_token = fencing_token + 1,
			    ownership_token = ?,
			    lease_until = rmf_now() + (?::bigint * interval '1 millisecond'),
			    heartbeat_at = rmf_now(),
			    updated_at = rmf_now()
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND status <> 'dead_letter'
			  AND (
			      status = 'idle'
			      OR (status = 'backoff' AND (next_retry_at IS NULL OR next_retry_at <= rmf_now()))
			      OR (status = 'running' AND lease_until IS NOT NULL AND lease_until <= rmf_now())
			  )
			RETURNING owner_person_id, consolidation_scope, scope, status, fencing_token,
			          ownership_token, lease_until, last_consolidated_at, consecutive_failures, dead_letter_payload`,
			ownerToken, leaseTTL.Milliseconds(), canonOwner, canonScope,
		).Row()

		var lease c.GrowthConsolidationLease
		var scopeStr, statusStr string
		var leaseUntil time.Time
		var lastCons sql.NullTime
		var deadPayloadBytes []byte
		if err := row.Scan(
			&lease.OwnerPersonID, &lease.ConsolidationScope, &scopeStr, &statusStr,
			&lease.FencingToken, &lease.OwnershipToken, &leaseUntil, &lastCons, &lease.ConsecutiveFailures, &deadPayloadBytes,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if len(deadPayloadBytes) > 0 {
			lease.DeadLetterPayload = append(json.RawMessage(nil), deadPayloadBytes...)
		}
		lease.Scope = event.Scope(scopeStr)
		lease.Status = c.GrowthLeaseStatus(statusStr)
		lu := leaseUntil.UTC()
		lease.LeaseUntil = &lu
		if lastCons.Valid {
			t := lastCons.Time.UTC()
			lease.LastConsolidatedAt = &t
		}
		claim = &c.GrowthLeaseClaim{
			Lease:          lease,
			FencingToken:   lease.FencingToken,
			OwnershipToken: lease.OwnershipToken,
			LeaseUntil:     lu,
		}
		return nil
	})
	return claim, err
}

// RenewPhase2Lease 续期 Phase 2 单行租约（30s 心跳调用），强制校验 fencing_token、ownership_token 且租约未过期。
func (g *GrowthStore) RenewPhase2Lease(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, leaseTTL time.Duration) (time.Time, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return time.Time{}, err
	}
	if leaseTTL <= 0 {
		leaseTTL = c.DefaultPhase2LeaseTTL
	}
	var renewed time.Time
	err = WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		err := tx.Raw(`
			UPDATE growth_consolidation_leases
			SET lease_until = rmf_now() + (?::bigint * interval '1 millisecond'),
			    heartbeat_at = rmf_now(),
			    updated_at = rmf_now()
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND fencing_token = ?
			  AND ownership_token = ?
			  AND status = 'running'
			  AND lease_until IS NOT NULL
			  AND lease_until > rmf_now()
			RETURNING lease_until`,
			leaseTTL.Milliseconds(), canonOwner, canonScope, fencingToken, ownerToken,
		).Row().Scan(&renewed)
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrFencingTokenMismatch
		}
		return err
	})
	return renewed.UTC(), err
}

// ListPendingExtractions 按作用域隔离查询未巩固的非 No-Op 提取产物（严格排除 scope='system'）。
func (g *GrowthStore) ListPendingExtractions(ctx context.Context, ownerPersonID, consolidationScope string, limit int) ([]c.GrowthExtractionJob, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	var out []c.GrowthExtractionJob
	err = WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		var rows *sql.Rows
		var qErr error
		if c.IsPrivateDMScope(canonScope) {
			rows, qErr = tx.Raw(`
				SELECT j.id, j.owner_person_id, j.channel, j.thread_id, j.scope, j.consolidation_scope,
				       j.window_start, j.window_end, j.status, j.extracted_json, j.extracted_at, j.created_at, to_json(j.source_experience_ids)
				FROM growth_extraction_jobs j
				WHERE j.consolidation_scope = ?
				  AND j.owner_person_id = ?
				  AND j.scope = 'user_private'
				  AND j.status = 'extracted'
				  AND j.consolidated_at IS NULL
				  AND `+growthJobAuthorizedSQL+`
				ORDER BY j.extracted_at ASC NULLS LAST, j.created_at ASC, j.id ASC
				LIMIT ?`,
				canonScope, canonOwner, limit,
			).Rows()
		} else {
			rows, qErr = tx.Raw(`
				SELECT id, owner_person_id, channel, thread_id, scope, consolidation_scope,
				       window_start, window_end, status, extracted_json, extracted_at, created_at, to_json(source_experience_ids)
				FROM growth_extraction_jobs j
				WHERE consolidation_scope = 'global_self'
				  AND `+growthJobAuthorizedSQL+`
				  AND scope IN ('public', 'room', 'self')
				  AND status = 'extracted'
				  AND consolidated_at IS NULL
				ORDER BY extracted_at ASC NULLS LAST, created_at ASC, id ASC
				LIMIT ?`,
				limit,
			).Rows()
		}
		if qErr != nil {
			return qErr
		}
		defer func() { _ = rows.Close() }()
		out, err = scanPendingExtractionRows(rows)
		return err
	})
	return out, err
}

// ListPendingExtractionsByIDs 按明确 jobIDs 精确查询仍合法有效的未巩固提取产物（不受分页 LIMIT 截断），
// 用于精确判定原失败重试批次是否真正全部失效，避免分页漏选误判。
func (g *GrowthStore) ListPendingExtractionsByIDs(ctx context.Context, ownerPersonID, consolidationScope string, jobIDs []string) ([]c.GrowthExtractionJob, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	if len(jobIDs) == 0 {
		return nil, nil
	}
	var out []c.GrowthExtractionJob
	err = WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		var rows *sql.Rows
		var qErr error
		if c.IsPrivateDMScope(canonScope) {
			rows, qErr = tx.Raw(`
				SELECT j.id, j.owner_person_id, j.channel, j.thread_id, j.scope, j.consolidation_scope,
				       j.window_start, j.window_end, j.status, j.extracted_json, j.extracted_at, j.created_at, to_json(j.source_experience_ids)
				FROM growth_extraction_jobs j
				WHERE j.id = ANY(?::text[])
				  AND j.consolidation_scope = ?
				  AND j.owner_person_id = ?
				  AND j.scope = 'user_private'
				  AND j.status = 'extracted'
				  AND j.consolidated_at IS NULL
				  AND `+growthJobAuthorizedSQL+`
				ORDER BY j.extracted_at ASC NULLS LAST, j.created_at ASC, j.id ASC`,
				pgTextArray(jobIDs), canonScope, canonOwner,
			).Rows()
		} else {
			rows, qErr = tx.Raw(`
				SELECT id, owner_person_id, channel, thread_id, scope, consolidation_scope,
				       window_start, window_end, status, extracted_json, extracted_at, created_at, to_json(source_experience_ids)
				FROM growth_extraction_jobs j
				WHERE id = ANY(?::text[])
				  AND consolidation_scope = 'global_self'
				  AND `+growthJobAuthorizedSQL+`
				  AND scope IN ('public', 'room', 'self')
				  AND status = 'extracted'
				  AND consolidated_at IS NULL
				ORDER BY extracted_at ASC NULLS LAST, created_at ASC, id ASC`,
				pgTextArray(jobIDs),
			).Rows()
		}
		if qErr != nil {
			return qErr
		}
		defer func() { _ = rows.Close() }()
		out, err = scanPendingExtractionRows(rows)
		return err
	})
	return out, err
}

func scanPendingExtractionRows(rows *sql.Rows) ([]c.GrowthExtractionJob, error) {
	var out []c.GrowthExtractionJob
	for rows.Next() {
		var job c.GrowthExtractionJob
		var scopeStr, statusStr string
		var extractedBytes, sourceIDs []byte
		var extractedAt sql.NullTime
		if err := rows.Scan(
			&job.ID, &job.OwnerPersonID, &job.Channel, &job.ThreadID, &scopeStr, &job.ConsolidationScope,
			&job.WindowStart, &job.WindowEnd, &statusStr, &extractedBytes, &extractedAt, &job.CreatedAt, &sourceIDs,
		); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(sourceIDs, &job.SourceExperienceIDs); err != nil {
			return nil, err
		}
		job.Scope = event.Scope(scopeStr)
		job.Status = c.GrowthJobStatus(statusStr)
		job.WindowStart = job.WindowStart.UTC()
		job.WindowEnd = job.WindowEnd.UTC()
		job.CreatedAt = job.CreatedAt.UTC()
		if len(extractedBytes) > 0 {
			job.ExtractedJSON = append(json.RawMessage(nil), extractedBytes...)
		}
		if extractedAt.Valid {
			t := extractedAt.Time.UTC()
			job.ExtractedAt = &t
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

// ListReadyPhase2Scopes 返回满足租约可用、冷却结束、双阈值（对齐 ShouldRunPhase2）及私聊授权复核的
// 规范化 Phase 2 就绪作用域列表，在 LIMIT 前过滤未就绪作用域以防止前序未就绪项饿死后续就绪项。
func (g *GrowthStore) ListReadyPhase2Scopes(ctx context.Context, limit int) ([]c.GrowthScopeTarget, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []c.GrowthScopeTarget
	err := WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		rows, err := tx.Raw(`
			WITH scope_stats AS (
				SELECT
				    CASE WHEN j.consolidation_scope = 'global_self' THEN ? ELSE j.owner_person_id END AS owner_person_id,
				    j.consolidation_scope,
				    count(*) AS pending_count,
				    min(COALESCE(j.extracted_at, j.created_at)) AS earliest_at
				FROM growth_extraction_jobs j
				WHERE j.status = 'extracted'
				  AND j.consolidated_at IS NULL
				  AND `+growthJobAuthorizedSQL+`
				  AND (
				      (j.consolidation_scope = 'global_self' AND j.scope IN ('public', 'room', 'self'))
				      OR (j.consolidation_scope LIKE 'private_dm:%' AND j.scope = 'user_private' AND j.owner_person_id <> '')
				  )
				GROUP BY 1, 2
			)
			SELECT s.owner_person_id, s.consolidation_scope
			FROM scope_stats s
			LEFT JOIN growth_consolidation_leases l
			  ON l.owner_person_id = s.owner_person_id
			 AND l.consolidation_scope = s.consolidation_scope
			WHERE (
			        l.owner_person_id IS NULL
			        OR (
			            l.status <> 'dead_letter'
			            AND (
			                l.status = 'idle'
			                OR (l.status = 'backoff' AND (l.next_retry_at IS NULL OR l.next_retry_at <= rmf_now()))
			                OR (l.status = 'running' AND l.lease_until IS NOT NULL AND l.lease_until <= rmf_now())
			            )
			        )
			    )
			  AND (
			        l.last_consolidated_at IS NULL
			        OR l.last_consolidated_at <= rmf_now() - (?::bigint * interval '1 millisecond')
			    )
			  AND (
			        (s.pending_count >= ? AND s.earliest_at <= rmf_now() - (?::bigint * interval '1 millisecond'))
			        OR (l.last_consolidated_at IS NOT NULL AND l.last_consolidated_at <= rmf_now() - (?::bigint * interval '1 millisecond'))
			        OR (l.last_consolidated_at IS NULL AND s.earliest_at <= rmf_now() - (?::bigint * interval '1 millisecond'))
			    )
			ORDER BY s.earliest_at ASC, s.consolidation_scope ASC, s.owner_person_id ASC
			LIMIT ?`,
			c.ConsolidationGlobalOwner,
			c.DefaultPhase2Cooldown.Milliseconds(),
			c.DefaultPhase2BatchMinCount,
			c.DefaultPhase2BatchMinAge.Milliseconds(),
			c.DefaultPhase2MaxWaitAge.Milliseconds(),
			c.DefaultPhase2MaxWaitAge.Milliseconds(),
			limit,
		).Rows()
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var t c.GrowthScopeTarget
			if err := rows.Scan(&t.OwnerPersonID, &t.ConsolidationScope); err != nil {
				return err
			}
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

// CommitPhase2Consolidation 在单一成长事务内校验未过期租约 CAS、强校验所有写入条目的主体/作用域/层级、
// 核对消费作业精确行数（不符整笔回滚）并结清租约。
func (g *GrowthStore) CommitPhase2Consolidation(
	ctx context.Context,
	ownerPersonID, consolidationScope string,
	fencingToken int64,
	ownerToken string,
	consumedJobIDs []string,
	entries []c.PersonaLedgerEntry,
) error {
	_, err := g.CommitPhase2Count(ctx, ownerPersonID, consolidationScope, fencingToken, ownerToken, consumedJobIDs, entries)
	return err
}

// ListActiveRelationsForConsolidation 读取严格同作用域的活跃 L3_RELATION 脱敏摘要供 Phase 2 复用与去重。
// global_self 仅读取 scope='self' AND owner_person_id=”；private_dm:<person_id> 仅读取该主体的 user_private 行并复核授权与墓碑。
func (g *GrowthStore) ListActiveRelationsForConsolidation(ctx context.Context, ownerPersonID, consolidationScope string, limit int) ([]c.ActiveRelationSummary, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = c.DefaultPhase2ActiveRelationsLimit
	}
	if limit > 64 {
		limit = 64
	}
	targetScope := string(c.GrowthScopeSelf)
	targetOwner := ""
	if c.IsPrivateDMScope(canonScope) {
		targetScope = string(event.ScopeUserPrivate)
		targetOwner = canonOwner
	}
	var out []c.ActiveRelationSummary
	err = WithSystemTxOptions(ctx, g.db, ScopedTxOptions{
		SimNow: SimNowFromContext(ctx),
		Actor:  c.GrowthActor,
		TxOpts: &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true},
	}, func(tx *gorm.DB) error {
		rows, qErr := tx.Raw(`
			SELECT pl.id, pl.canonical_key, pl.target_person_id, pl.statement
			FROM persona_ledger pl
			WHERE pl.scope = ?
			  AND pl.owner_person_id = ?
			  AND pl.channel = ''
			  AND pl.thread_id = ''
			  AND pl.layer = 'L3_RELATION'
			  AND pl.status = 'active'
			  AND (? <> 'user_private' OR pl.target_person_id = '' OR pl.target_person_id = ?)
			  AND NOT EXISTS (
			      SELECT 1 FROM persona_tombstones pt
			      WHERE pt.scope = pl.scope
			        AND pt.owner_person_id = pl.owner_person_id
			        AND pt.channel = pl.channel
			        AND pt.thread_id = pl.thread_id
			        AND pt.layer = 'L3_RELATION'
			        AND pt.canonical_key = pl.canonical_key
			        AND pt.target_person_id = pl.target_person_id
			  )
			  AND (
			      pl.scope <> 'user_private'
			      OR cardinality(pl.evidence_episode_ids) = 0
			      OR NOT EXISTS (
			          SELECT 1 FROM unnest(pl.evidence_episode_ids) AS src(eid)
			          WHERE NOT EXISTS (
			              SELECT 1 FROM cog_experience e
			              JOIN person_channel_identity i
			                ON i.channel = e.original_channel
			               AND i.external_user_id = e.external_user_id
			              WHERE e.id = src.eid
			                AND e.status = 'active'
			                AND e.scope = 'user_private'
			                AND e.owner_person_id = pl.owner_person_id
			                AND i.person_id = e.person_id
			                AND i.version = e.binding_version
			                AND i.allow_private_channel
			          )
			      )
			  )
			ORDER BY pl.updated_at DESC, pl.canonical_key ASC, pl.id ASC
			LIMIT ?`,
			targetScope, targetOwner, targetScope, targetOwner, limit,
		).Rows()
		if qErr != nil {
			return qErr
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var item c.ActiveRelationSummary
			var stmt string
			if err := rows.Scan(&item.ID, &item.CanonicalKey, &item.TargetPersonID, &stmt); err != nil {
				return err
			}
			summary := strings.TrimSpace(c.RedactGrowthSecrets(stmt))
			if runes := []rune(summary); len(runes) > 120 {
				summary = string(runes[:119]) + "…"
			}
			item.Summary = summary
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

// CommitPhase2Count 与原提交共用事务，返回真正通过门控的变更条数。
func (g *GrowthStore) CommitPhase2Count(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []c.PersonaLedgerEntry) (int, error) {
	res, err := g.CommitPhase2Detailed(ctx, ownerPersonID, consolidationScope, fencingToken, ownerToken, consumedJobIDs, entries)
	if err != nil {
		return 0, err
	}
	return res.Written, nil
}

// CommitPhase2Detailed 与原提交共用事务，返回实际写入数及提案级确定性门控跳过原因（脱敏）。
func (g *GrowthStore) CommitPhase2Detailed(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []c.PersonaLedgerEntry) (c.Phase2CommitResult, error) {
	var res c.Phase2CommitResult
	err := g.commitPhase2(ctx, ownerPersonID, consolidationScope, fencingToken, ownerToken, consumedJobIDs, entries, &res.Written, &res.Skips)
	if err != nil {
		return c.Phase2CommitResult{}, err
	}
	return res, nil
}

func (g *GrowthStore) commitPhase2(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []c.PersonaLedgerEntry, written *int, skips *[]c.PersonaGateSkip) error {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return err
	}
	if err := validateUniqueJobIDs(consumedJobIDs); err != nil {
		return err
	}
	return WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		var ok int
		err := tx.Raw(`
			SELECT 1
			FROM growth_consolidation_leases
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND fencing_token = ?
			  AND ownership_token = ?
			  AND status = 'running'
			  AND lease_until IS NOT NULL
			  AND lease_until > rmf_now()
			FOR UPDATE`,
			canonOwner, canonScope, fencingToken, ownerToken,
		).Row().Scan(&ok)
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrFencingTokenMismatch
		}
		if err != nil {
			return err
		}

		// 事务内强校验每一条写入条目的主体、作用域与层级绑定（防仓储越权）。
		for _, entry := range entries {
			if err := c.ValidateLedgerEntryForConsolidation(canonOwner, canonScope, entry); err != nil {
				return err
			}
		}

		if len(consumedJobIDs) > 0 {
			var exec *gorm.DB
			if c.IsPrivateDMScope(canonScope) {
				exec = tx.Exec(`
					UPDATE growth_extraction_jobs j
					SET status = 'consolidated',
					    consolidated_at = rmf_now(),
					    updated_at = rmf_now()
					WHERE j.id = ANY(?::text[])
					  AND j.consolidation_scope = ?
					  AND j.owner_person_id = ?
					  AND j.scope = 'user_private'
					  AND j.status = 'extracted'
					  AND j.consolidated_at IS NULL
					  AND `+growthJobAuthorizedSQL,
					pgTextArray(consumedJobIDs), canonScope, canonOwner,
				)
			} else {
				exec = tx.Exec(`
					UPDATE growth_extraction_jobs j
					SET status = 'consolidated',
					    consolidated_at = rmf_now(),
					    updated_at = rmf_now()
					WHERE id = ANY(?::text[])
					  AND consolidation_scope = 'global_self'
					  AND scope IN ('public', 'room', 'self')
					  AND status = 'extracted'
					  AND consolidated_at IS NULL
					  AND `+growthJobAuthorizedSQL,
					pgTextArray(consumedJobIDs),
				)
			}
			if exec.Error != nil {
				return exec.Error
			}
			if exec.RowsAffected != int64(len(consumedJobIDs)) {
				return fmt.Errorf("%w: 预期消费 %d 条，实际更新 %d 条", c.ErrGrowthConsumeMismatch, len(consumedJobIDs), exec.RowsAffected)
			}
		}

		if len(entries) > 0 {
			if err := applyPersonaGrowth(tx, canonOwner, canonScope, consumedJobIDs, entries, written, skips); err != nil {
				return fmt.Errorf("人格巩固失败: %w", err)
			}
		}

		exec := tx.Exec(`
			UPDATE growth_consolidation_leases
			SET status = 'idle',
			    lease_until = NULL,
			    last_consolidated_at = rmf_now(),
			    consecutive_failures = 0,
			    next_retry_at = NULL,
			    last_error = '',
			    dead_letter_payload = '{}'::jsonb,
			    updated_at = rmf_now()
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND fencing_token = ?
			  AND ownership_token = ?
			  AND status = 'running'
			  AND lease_until IS NOT NULL
			  AND lease_until > rmf_now()`,
			canonOwner, canonScope, fencingToken, ownerToken,
		)
		if exec.Error != nil {
			return exec.Error
		}
		if exec.RowsAffected == 0 {
			return c.ErrFencingTokenMismatch
		}
		return nil
	})
}

// FailPhase2Lease 记录 Phase 2 失败退避，或在达到死信阈值时仅将原失败批次作业置为 dead_letter 并释放作用域租约回 idle。
// 强制校验 fencing_token、ownership_token 且租约未过期。
func (g *GrowthStore) FailPhase2Lease(
	ctx context.Context,
	ownerPersonID, consolidationScope string,
	fencingToken int64,
	ownerToken, errMsg string,
	nextRetryAt *time.Time,
	deadLetter bool,
	failedJobIDs []string,
	deadPayload json.RawMessage,
) error {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return err
	}
	if deadLetter {
		if err := validateUniqueJobIDs(failedJobIDs); err != nil {
			return err
		}
	}
	var retryVal any
	if nextRetryAt != nil && !nextRetryAt.IsZero() {
		retryVal = nextRetryAt.UTC()
	}
	payloadStr := "{}"
	if len(deadPayload) > 0 {
		payloadStr = string(deadPayload)
	}
	return WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		var ok int
		err := tx.Raw(`
			SELECT 1
			FROM growth_consolidation_leases
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND fencing_token = ?
			  AND ownership_token = ?
			  AND status = 'running'
			  AND lease_until IS NOT NULL
			  AND lease_until > rmf_now()
			FOR UPDATE`,
			canonOwner, canonScope, fencingToken, ownerToken,
		).Row().Scan(&ok)
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrFencingTokenMismatch
		}
		if err != nil {
			return err
		}

		if deadLetter {
			if len(failedJobIDs) > 0 {
				var exec *gorm.DB
				if c.IsPrivateDMScope(canonScope) {
					exec = tx.Exec(`
						UPDATE growth_extraction_jobs j
						SET status = 'dead_letter',
						    last_error = ?,
						    updated_at = rmf_now()
						WHERE id = ANY(?::text[])
						  AND consolidation_scope = ?
						  AND owner_person_id = ?
						  AND scope = 'user_private'
						  AND status = 'extracted'
						  AND consolidated_at IS NULL
						  AND `+growthJobAuthorizedSQL,
						errMsg, pgTextArray(failedJobIDs), canonScope, canonOwner,
					)
				} else {
					exec = tx.Exec(`
						UPDATE growth_extraction_jobs j
						SET status = 'dead_letter',
						    last_error = ?,
						    updated_at = rmf_now()
						WHERE id = ANY(?::text[])
						  AND consolidation_scope = 'global_self'
						  AND scope IN ('public', 'room', 'self')
						  AND status = 'extracted'
						  AND consolidated_at IS NULL
						  AND `+growthJobAuthorizedSQL,
						errMsg, pgTextArray(failedJobIDs),
					)
				}
				if exec.Error != nil {
					return exec.Error
				}
				if exec.RowsAffected != int64(len(failedJobIDs)) {
					return fmt.Errorf("%w: 预期死信隔离 %d 条，实际更新 %d 条", c.ErrGrowthConsumeMismatch, len(failedJobIDs), exec.RowsAffected)
				}
			}

			// 仅隔离原毒丸批次，立即释放作用域租约回 idle 并重置连续失败计数，确保后续健康窗口可继续巩固。
			exec := tx.Exec(`
				UPDATE growth_consolidation_leases
				SET status = 'idle',
				    lease_until = NULL,
				    consecutive_failures = 0,
				    next_retry_at = NULL,
				    last_error = ?,
				    dead_letter_payload = ?::jsonb,
				    updated_at = rmf_now()
				WHERE owner_person_id = ?
				  AND consolidation_scope = ?
				  AND fencing_token = ?
				  AND ownership_token = ?
				  AND status = 'running'
				  AND lease_until IS NOT NULL
				  AND lease_until > rmf_now()`,
				errMsg, payloadStr, canonOwner, canonScope, fencingToken, ownerToken,
			)
			if exec.Error != nil {
				return exec.Error
			}
			if exec.RowsAffected == 0 {
				return c.ErrFencingTokenMismatch
			}
			return nil
		}

		exec := tx.Exec(`
			UPDATE growth_consolidation_leases
			SET status = 'backoff',
			    lease_until = NULL,
			    consecutive_failures = consecutive_failures + 1,
			    next_retry_at = ?,
			    last_error = ?,
			    dead_letter_payload = ?::jsonb,
			    updated_at = rmf_now()
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND fencing_token = ?
			  AND ownership_token = ?
			  AND status = 'running'
			  AND lease_until IS NOT NULL
			  AND lease_until > rmf_now()`,
			retryVal, errMsg, payloadStr, canonOwner, canonScope, fencingToken, ownerToken,
		)
		if exec.Error != nil {
			return exec.Error
		}
		if exec.RowsAffected == 0 {
			return c.ErrFencingTokenMismatch
		}
		return nil
	})
}

// ResetPhase2LeaseFailures 当原失败批次经精确校验确认全部真正失效时，
// 按租约 CAS（且校验租约未过期）清零连续失败计数与退避载荷并释放回 idle，以便新健康批次干净重调度。
func (g *GrowthStore) ResetPhase2LeaseFailures(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string) error {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return err
	}
	return WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		exec := tx.Exec(`
			UPDATE growth_consolidation_leases
			SET status = 'idle',
			    lease_until = NULL,
			    consecutive_failures = 0,
			    next_retry_at = NULL,
			    last_error = '',
			    dead_letter_payload = '{}'::jsonb,
			    updated_at = rmf_now()
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND fencing_token = ?
			  AND ownership_token = ?
			  AND status = 'running'
			  AND lease_until IS NOT NULL
			  AND lease_until > rmf_now()`,
			canonOwner, canonScope, fencingToken, ownerToken,
		)
		if exec.Error != nil {
			return exec.Error
		}
		if exec.RowsAffected == 0 {
			return c.ErrFencingTokenMismatch
		}
		return nil
	})
}

// ReleasePhase2Lease 在未达触发阈值或预算降级时无故障归还单行租约（强制拒绝已过期租约）。
func (g *GrowthStore) ReleasePhase2Lease(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string) error {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return err
	}
	return WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		exec := tx.Exec(`
			UPDATE growth_consolidation_leases
			SET status = 'idle',
			    lease_until = NULL,
			    updated_at = rmf_now()
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND fencing_token = ?
			  AND ownership_token = ?
			  AND status = 'running'
			  AND lease_until IS NOT NULL
			  AND lease_until > rmf_now()`,
			canonOwner, canonScope, fencingToken, ownerToken,
		)
		if exec.Error != nil {
			return exec.Error
		}
		if exec.RowsAffected == 0 {
			return c.ErrFencingTokenMismatch
		}
		return nil
	})
}

// InsertPersonaLedgerAsGrowth 仅保留 L0 物理防线探针，普通条目必须走带租约的巩固事务。
func (g *GrowthStore) InsertPersonaLedgerAsGrowth(ctx context.Context, entry c.PersonaLedgerEntry) error {
	if entry.Layer != c.LayerL0Core {
		return c.ErrGrowthInvalidPayload
	}
	return WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		return insertPersonaLedgerRow(tx, entry)
	})
}

// InsertPersonaLedgerAsOperator 以受控运维主体（actor='operator'）写入 persona_ledger（允许初始化 L0_CORE）。
func (g *GrowthStore) InsertPersonaLedgerAsOperator(ctx context.Context, entry c.PersonaLedgerEntry) error {
	return WithSystemTxOptions(ctx, g.db, ScopedTxOptions{
		SimNow: SimNowFromContext(ctx),
		Actor:  "operator",
	}, func(tx *gorm.DB) error {
		return insertPersonaLedgerRow(tx, entry)
	})
}

func validateUniqueJobIDs(ids []string) error {
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			return fmt.Errorf("%w: 消费作业 ID 不能为空", c.ErrGrowthConsumeMismatch)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("%w: 消费作业 ID 重复 %q", c.ErrGrowthConsumeMismatch, id)
		}
		seen[id] = struct{}{}
	}
	return nil
}

func insertPersonaLedgerRow(tx *gorm.DB, entry c.PersonaLedgerEntry) error {
	if strings.TrimSpace(entry.ID) == "" {
		entry.ID = id.New("pl")
	}
	if entry.Version <= 0 {
		entry.Version = 1
	}
	if entry.Status == "" {
		entry.Status = "active"
	}
	if err := tx.Exec(`
		INSERT INTO persona_ledger (
			id, owner_person_id, channel, thread_id, scope, layer, canonical_key,
			target_person_id, statement, stance, confidence, curiosity_valence,
			status, evidence_episode_ids, conflict_evidence_ids, supersedes_id,
			version, last_acted_at, created_at, updated_at
		) VALUES (
			?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?::text[], ?::text[], NULLIF(?, ''),
			?, ?, rmf_now(), rmf_now()
		)`,
		entry.ID, entry.OwnerPersonID, entry.Channel, entry.ThreadID, string(entry.Scope),
		string(entry.Layer), entry.CanonicalKey, entry.TargetPersonID, entry.Statement,
		entry.Stance, entry.Confidence, entry.CuriosityValence, entry.Status,
		pgTextArray(entry.EvidenceEpisodeIDs), pgTextArray(entry.ConflictEvidenceIDs),
		entry.SupersedesID, entry.Version, entry.LastActedAt,
	).Error; err != nil {
		return fmt.Errorf("写入 persona_ledger 失败: %w", err)
	}
	return nil
}

// ListGlobalGrowthHistory 仅读最近全局窗口的提取物。整窗复核当前绑定及来源，避免混入已撤权内容。
func (g *GrowthStore) ListGlobalGrowthHistory(ctx context.Context) ([]c.GrowthCandidate, error) {
	const limit = 32
	var out []c.GrowthCandidate
	err := WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		rows, err := tx.Raw(`SELECT j.extracted_json,to_json(j.source_experience_ids)
 FROM (SELECT id,scope,channel,thread_id,owner_person_id,window_start,window_end,consolidated_at,extracted_json,source_experience_ids
       FROM growth_extraction_jobs WHERE consolidation_scope='global_self' AND status='consolidated'
       AND scope IN ('public','room','self') AND owner_person_id='' AND window_end<=rmf_now() AND consolidated_at<=rmf_now()
       ORDER BY consolidated_at DESC,id DESC LIMIT ?) j
 WHERE cardinality(j.source_experience_ids)>0 AND NOT EXISTS (
   SELECT 1 FROM unnest(j.source_experience_ids) src(eid) WHERE NOT EXISTS (
     SELECT 1 `+personaBindingSQL+`
     AND x.id=src.eid AND (x.scope,x.channel,x.thread_id,x.owner_person_id)=(j.scope,j.channel,j.thread_id,j.owner_person_id)
     AND x.occurred_at BETWEEN j.window_start AND j.window_end))
 ORDER BY j.consolidated_at DESC,j.id DESC`, limit).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw, src []byte
			if err := rows.Scan(&raw, &src); err != nil {
				return err
			}
			var ext c.GrowthExtractionResult
			var ids []string
			if err := json.Unmarshal(src, &ids); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &ext); err != nil {
				return err
			}
			if err := c.ValidatePhase1EvidenceIDs(ext, ids); err != nil {
				return err
			}
			for _, h := range ext.Candidates {
				if (h.Layer == c.LayerL1Trait || h.Layer == c.LayerL2Pref) && len(h.EvidenceEpisodeIDs) > 0 {
					out = append(out, h)
					if len(out) == limit {
						return nil
					}
				}
			}
		}
		return rows.Err()
	})
	return out, err
}
