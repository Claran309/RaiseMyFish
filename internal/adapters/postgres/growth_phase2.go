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

// AcquirePhase2Lease 按 (owner_person_id, consolidation_scope) 原子获取单行租约。
func (g *GrowthStore) AcquirePhase2Lease(ctx context.Context, ownerPersonID, consolidationScope, ownerToken string, leaseTTL time.Duration) (*c.GrowthLeaseClaim, error) {
	if strings.TrimSpace(ownerToken) == "" {
		return nil, errors.New("ownership_token 不能为空")
	}
	if leaseTTL <= 0 {
		leaseTTL = c.DefaultPhase2LeaseTTL
	}
	leaseScope := event.ScopeSystem
	if c.IsPrivateDMScope(consolidationScope) {
		leaseScope = event.ScopeUserPrivate
	}

	var claim *c.GrowthLeaseClaim
	err := WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		if err := tx.Exec(`
			INSERT INTO growth_consolidation_leases (
				owner_person_id, consolidation_scope, scope, status, created_at, updated_at
			) VALUES (?, ?, ?, 'idle', rmf_now(), rmf_now())
			ON CONFLICT (owner_person_id, consolidation_scope) DO NOTHING`,
			ownerPersonID, consolidationScope, string(leaseScope),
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
			          ownership_token, lease_until, last_consolidated_at, consecutive_failures`,
			ownerToken, leaseTTL.Milliseconds(), ownerPersonID, consolidationScope,
		).Row()

		var lease c.GrowthConsolidationLease
		var scopeStr, statusStr string
		var leaseUntil time.Time
		var lastCons sql.NullTime
		if err := row.Scan(
			&lease.OwnerPersonID, &lease.ConsolidationScope, &scopeStr, &statusStr,
			&lease.FencingToken, &lease.OwnershipToken, &leaseUntil, &lastCons, &lease.ConsecutiveFailures,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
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

// RenewPhase2Lease 续期 Phase 2 单行租约（30s 心跳调用），校验 (fencing_token, ownership_token)。
func (g *GrowthStore) RenewPhase2Lease(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, leaseTTL time.Duration) (time.Time, error) {
	if leaseTTL <= 0 {
		leaseTTL = c.DefaultPhase2LeaseTTL
	}
	var renewed time.Time
	err := WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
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
			RETURNING lease_until`,
			leaseTTL.Milliseconds(), ownerPersonID, consolidationScope, fencingToken, ownerToken,
		).Row().Scan(&renewed)
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrFencingTokenMismatch
		}
		return err
	})
	return renewed.UTC(), err
}

// ListPendingExtractions 按作用域隔离查询未巩固的非 No-Op 提取产物。
func (g *GrowthStore) ListPendingExtractions(ctx context.Context, ownerPersonID, consolidationScope string, limit int) ([]c.GrowthExtractionJob, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []c.GrowthExtractionJob
	err := WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		var rows *sql.Rows
		var qErr error
		if c.IsPrivateDMScope(consolidationScope) {
			rows, qErr = tx.Raw(`
				SELECT id, owner_person_id, channel, thread_id, scope, consolidation_scope,
				       window_start, window_end, status, extracted_json, extracted_at, created_at
				FROM growth_extraction_jobs
				WHERE consolidation_scope = ?
				  AND owner_person_id = ?
				  AND scope = 'user_private'
				  AND status = 'extracted'
				  AND consolidated_at IS NULL
				ORDER BY extracted_at ASC NULLS LAST, created_at ASC, id ASC
				LIMIT ?`,
				consolidationScope, ownerPersonID, limit,
			).Rows()
		} else {
			rows, qErr = tx.Raw(`
				SELECT id, owner_person_id, channel, thread_id, scope, consolidation_scope,
				       window_start, window_end, status, extracted_json, extracted_at, created_at
				FROM growth_extraction_jobs
				WHERE consolidation_scope = 'global_self'
				  AND scope IN ('public', 'room', 'self', 'system')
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

		for rows.Next() {
			var job c.GrowthExtractionJob
			var scopeStr, statusStr string
			var extractedBytes []byte
			var extractedAt sql.NullTime
			if err := rows.Scan(
				&job.ID, &job.OwnerPersonID, &job.Channel, &job.ThreadID, &scopeStr, &job.ConsolidationScope,
				&job.WindowStart, &job.WindowEnd, &statusStr, &extractedBytes, &extractedAt, &job.CreatedAt,
			); err != nil {
				return err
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
		return rows.Err()
	})
	return out, err
}

// CommitPhase2Consolidation 在单一成长事务内校验租约 fencing_token CAS、写入 persona_ledger 并结清提取物与租约。
func (g *GrowthStore) CommitPhase2Consolidation(
	ctx context.Context,
	ownerPersonID, consolidationScope string,
	fencingToken int64,
	ownerToken string,
	consumedJobIDs []string,
	entries []c.PersonaLedgerEntry,
) error {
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
			FOR UPDATE`,
			ownerPersonID, consolidationScope, fencingToken, ownerToken,
		).Row().Scan(&ok)
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrFencingTokenMismatch
		}
		if err != nil {
			return err
		}

		for _, entry := range entries {
			if err := insertPersonaLedgerRow(tx, entry); err != nil {
				return err
			}
		}

		if len(consumedJobIDs) > 0 {
			if err := tx.Exec(`
				UPDATE growth_extraction_jobs
				SET status = 'consolidated',
				    consolidated_at = rmf_now(),
				    updated_at = rmf_now()
				WHERE id = ANY(?::text[])
				  AND consolidation_scope = ?
				  AND status = 'extracted'`,
				pgTextArray(consumedJobIDs), consolidationScope,
			).Error; err != nil {
				return err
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
			    updated_at = rmf_now()
			WHERE owner_person_id = ?
			  AND consolidation_scope = ?
			  AND fencing_token = ?
			  AND ownership_token = ?`,
			ownerPersonID, consolidationScope, fencingToken, ownerToken,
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

// FailPhase2Lease 记录 Phase 2 失败退避或 dead_letter，并做 fencing_token CAS 校验。
func (g *GrowthStore) FailPhase2Lease(
	ctx context.Context,
	ownerPersonID, consolidationScope string,
	fencingToken int64,
	ownerToken, errMsg string,
	nextRetryAt *time.Time,
	deadLetter bool,
	deadPayload json.RawMessage,
) error {
	status := c.GrowthLeaseBackoff
	if deadLetter {
		status = c.GrowthLeaseDeadLetter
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
		exec := tx.Exec(`
			UPDATE growth_consolidation_leases
			SET status = ?,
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
			  AND status = 'running'`,
			string(status), retryVal, errMsg, payloadStr,
			ownerPersonID, consolidationScope, fencingToken, ownerToken,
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

// ReleasePhase2Lease 在未达触发阈值或预算降级时无故障归还单行租约。
func (g *GrowthStore) ReleasePhase2Lease(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string) error {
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
			  AND status = 'running'`,
			ownerPersonID, consolidationScope, fencingToken, ownerToken,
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

// InsertPersonaLedgerAsGrowth 以 app.actor='growth_service' 写入 persona_ledger（受 trg_guard_l0_persona 物理保护）。
func (g *GrowthStore) InsertPersonaLedgerAsGrowth(ctx context.Context, entry c.PersonaLedgerEntry) error {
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
