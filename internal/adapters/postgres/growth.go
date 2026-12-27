package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
)

// GrowthStore 实现 V4-M4 GrowthService 的 PostgreSQL 17 持久化仓储。
// 所有内部写事务均经 WithGrowthTx 强制注入 app.system_context='shadow_write' 与 app.actor='growth_service'。
type GrowthStore struct {
	db *gorm.DB
}

// NewGrowthStore 构造 GrowthStore。
func NewGrowthStore(db *gorm.DB) *GrowthStore {
	return &GrowthStore{db: db}
}

// Now 返回数据库虚拟时钟 rmf_now()（遵循上下文中可选 app.sim_now）。
func (g *GrowthStore) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		return tx.Raw("SELECT rmf_now()").Row().Scan(&now)
	})
	return now.UTC(), err
}

// EnqueueExtractionJob 写入一条 Phase 1 待提取窗口任务（严格排除 system 并校验巩固作用域一致性）。
func (g *GrowthStore) EnqueueExtractionJob(ctx context.Context, job c.GrowthExtractionJob) error {
	if strings.TrimSpace(job.ID) == "" {
		job.ID = id.New("gjob")
	}
	expectedCS, err := c.DeriveConsolidationScope(job.Scope, job.OwnerPersonID)
	if err != nil {
		return err
	}
	if cs := strings.TrimSpace(job.ConsolidationScope); cs != "" && cs != expectedCS {
		return c.ErrGrowthScopeViolation
	}
	job.ConsolidationScope = expectedCS
	if job.Status == "" {
		job.Status = c.GrowthJobPending
	}
	err = WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		exec := tx.Exec(`
			WITH candidate AS (
				SELECT ?::text AS owner_person_id, ?::text AS channel, ?::text AS thread_id,
				       ?::text AS scope, ?::text[] AS source_experience_ids
			)
			INSERT INTO growth_extraction_jobs (
				id, owner_person_id, channel, thread_id, scope, consolidation_scope,
				window_start, window_end, source_experience_ids, trigger_signal_keys, raw_payload, status,
				created_at, updated_at
			) SELECT ?, j.owner_person_id,j.channel,j.thread_id,j.scope,?, ?, ?, j.source_experience_ids,
			         ?::text[], `+growthJobPayloadSQL+`, ?, rmf_now(), rmf_now()
			  FROM candidate j WHERE `+growthJobAuthorizedSQL,
			job.OwnerPersonID, job.Channel, job.ThreadID, string(job.Scope), pgTextArray(job.SourceExperienceIDs),
			job.ID, job.ConsolidationScope, job.WindowStart.UTC(), job.WindowEnd.UTC(), pgTextArray(job.TriggerSignalKeys), string(job.Status),
		)
		if exec.Error != nil {
			return exec.Error
		}
		if exec.RowsAffected != 1 {
			return c.ErrGrowthScopeViolation
		}
		return nil
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return c.ErrGrowthDuplicateJob
	}
	return err
}

// ClaimPhase1Job 使用 FOR UPDATE SKIP LOCKED 毫秒级认领待提取任务并立刻提交释放 DB 锁；
// 全部来源通过分区及授权复核后，按当前经历重建正文，兼容历史作业。
func (g *GrowthStore) ClaimPhase1Job(ctx context.Context, ownerToken string, leaseTTL time.Duration) (*c.GrowthJobClaim, error) {
	if strings.TrimSpace(ownerToken) == "" {
		return nil, errors.New("ownership_token 不能为空")
	}
	if leaseTTL <= 0 {
		leaseTTL = c.DefaultPhase1LeaseTTL
	}
	var claim *c.GrowthJobClaim
	err := WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		row := tx.Raw(`
			WITH next_job AS (
				SELECT j.id
				FROM growth_extraction_jobs j
				WHERE j.scope IN ('public', 'room', 'self', 'user_private')
				  AND `+growthJobAuthorizedSQL+`
				  AND (
				      (j.status = 'pending' AND (j.next_retry_at IS NULL OR j.next_retry_at <= rmf_now()))
				      OR (j.status = 'failed' AND (j.next_retry_at IS NULL OR j.next_retry_at <= rmf_now()))
				      OR (j.status = 'running' AND j.lease_until IS NOT NULL AND j.lease_until <= rmf_now())
				  )
				ORDER BY j.created_at ASC, j.id ASC
				FOR UPDATE OF j SKIP LOCKED
				LIMIT 1
			)
			UPDATE growth_extraction_jobs j
			SET status = 'running',
			    fencing_token = j.fencing_token + 1,
			    ownership_token = ?,
			    lease_until = rmf_now() + (?::bigint * interval '1 millisecond'),
			    attempts = j.attempts + 1,
			    updated_at = rmf_now()
			FROM next_job
			WHERE j.id = next_job.id
			RETURNING j.id, j.owner_person_id, j.channel, j.thread_id, j.scope, j.consolidation_scope,
			          j.window_start, j.window_end, `+growthJobPayloadSQL+`,
			          COALESCE((SELECT jsonb_agg(e.id ORDER BY e.occurred_at, e.source_seq) FROM cog_experience e WHERE e.id=ANY(j.source_experience_ids)), to_jsonb(j.source_experience_ids)),
			          j.status, j.fencing_token, j.ownership_token, j.lease_until, j.attempts, j.created_at`,
			ownerToken, leaseTTL.Milliseconds(),
		).Row()

		var job c.GrowthExtractionJob
		var scopeStr, statusStr string
		var sourceIDs []byte
		var leaseUntil time.Time
		if err := row.Scan(
			&job.ID, &job.OwnerPersonID, &job.Channel, &job.ThreadID, &scopeStr, &job.ConsolidationScope,
			&job.WindowStart, &job.WindowEnd, &job.RawPayload, &sourceIDs, &statusStr,
			&job.FencingToken, &job.OwnershipToken, &leaseUntil, &job.Attempts, &job.CreatedAt,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if len(sourceIDs) > 0 {
			if err := json.Unmarshal(sourceIDs, &job.SourceExperienceIDs); err != nil {
				return err
			}
		}
		job.Scope = event.Scope(scopeStr)
		job.Status = c.GrowthJobStatus(statusStr)
		job.WindowStart = job.WindowStart.UTC()
		job.WindowEnd = job.WindowEnd.UTC()
		job.CreatedAt = job.CreatedAt.UTC()
		lu := leaseUntil.UTC()
		job.LeaseUntil = &lu
		claim = &c.GrowthJobClaim{
			Job:            job,
			FencingToken:   job.FencingToken,
			OwnershipToken: job.OwnershipToken,
			LeaseUntil:     lu,
		}
		return nil
	})
	return claim, err
}

// CompletePhase1Job 以 (id, fencing_token, ownership_token) CAS 且租约未过期校验写回 Phase 1 提取结果。
func (g *GrowthStore) CompletePhase1Job(ctx context.Context, jobID string, fencingToken int64, ownerToken string, res c.GrowthExtractionResult) error {
	status := c.GrowthJobExtracted
	if res.Status == "noop" {
		status = c.GrowthJobNoop
	}
	payload, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		exec := tx.Exec(`
			UPDATE growth_extraction_jobs j
			SET status = ?,
			    extracted_json = ?::jsonb,
			    noop_reason = ?,
			    input_tokens = ?,
			    output_tokens = ?,
			    extracted_at = rmf_now(),
			    lease_until = NULL,
			    last_error = '',
			    updated_at = rmf_now()
			WHERE j.id = ?
			  AND j.fencing_token = ?
			  AND j.ownership_token = ?
			  AND j.status = 'running'
			  AND j.lease_until IS NOT NULL
			  AND j.lease_until > rmf_now()
			  AND `+growthJobAuthorizedSQL,
			string(status), string(payload), res.Reason, res.InputTokens, res.OutputTokens,
			jobID, fencingToken, ownerToken,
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

// FailPhase1Job 记录 Phase 1 提取失败、指数退避或转入 dead_letter，强制校验 fencing_token CAS 且租约未过期。
func (g *GrowthStore) FailPhase1Job(ctx context.Context, jobID string, fencingToken int64, ownerToken, errMsg string, nextRetryAt *time.Time, deadLetter bool) error {
	status := c.GrowthJobFailed
	if deadLetter {
		status = c.GrowthJobDeadLetter
	}
	var retryVal any
	if nextRetryAt != nil && !nextRetryAt.IsZero() {
		retryVal = nextRetryAt.UTC()
	}
	return WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		exec := tx.Exec(`
			UPDATE growth_extraction_jobs j
			SET status = ?,
			    lease_until = NULL,
			    next_retry_at = ?,
			    last_error = ?,
			    updated_at = rmf_now()
			WHERE id = ?
			  AND fencing_token = ?
			  AND ownership_token = ?
			  AND status = 'running'
			  AND lease_until IS NOT NULL
			  AND lease_until > rmf_now()
			  AND `+growthJobAuthorizedSQL,
			string(status), retryVal, errMsg, jobID, fencingToken, ownerToken,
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

// 公域只接受同分区的活跃原件。自主经历与私聊还必须核对当前来源账号的主体、权限和版本。
const growthSourceAuthorizedSQL = `(e.scope IN ('public','room') OR
	(((e.scope='self' AND e.owner_person_id='') OR (e.scope='user_private' AND e.owner_person_id<>''))
	 AND ` + growthBound + `))`

const growthJobAuthorizedSQL = `(
	cardinality(j.source_experience_ids)>0 AND NOT EXISTS (
		SELECT 1 FROM unnest(j.source_experience_ids) AS src(exp_id)
		WHERE NOT EXISTS (
			SELECT 1 FROM cog_experience e
			WHERE e.id=src.exp_id AND e.status='active'
			  AND (e.scope,e.owner_person_id,e.channel,e.thread_id) =
			      (j.scope,j.owner_person_id,j.channel,j.thread_id)
			  AND ` + growthSourceAuthorizedSQL + `
		)
	)
)`

const growthJobPayloadSQL = `(SELECT string_agg(e.body,E'\n' ORDER BY e.occurred_at,e.source_seq)
	FROM cog_experience e WHERE e.id=ANY(j.source_experience_ids))`

func pgTextArray(items []string) string {
	if len(items) == 0 {
		return "{}"
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, s := range items {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `"`, `\"`)
		b.WriteString(s)
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}
