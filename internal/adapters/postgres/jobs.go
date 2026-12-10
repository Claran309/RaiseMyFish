package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"RaiseMyFish/internal/runtime/jobs"
	"gorm.io/gorm"
)

// JobStore 实现 jobs.Store。
type JobStore struct{ db *gorm.DB }

// Enqueue 写入任务。
func (s *JobStore) Enqueue(ctx context.Context, kind string, payload json.RawMessage, runAt time.Time) (jobs.Job, error) {
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	raw := normalizeJobPayload(payload)
	id := newJobID()
	now := time.Now().UTC()
	if err := s.db.WithContext(ctx).Exec(`INSERT INTO job(
		id,kind,payload,status,attempts,generation,run_at,created_at,updated_at
	) VALUES (?,?,?::jsonb,'ready',0,0,?,?,?)`, id, kind, raw, runAt, now, now).Error; err != nil {
		return jobs.Job{}, err
	}
	return jobs.Job{
		ID: id, Kind: kind, Payload: json.RawMessage(raw), Status: jobs.StatusReady,
		Generation: 0, RunAt: runAt, CreatedAt: now, UpdatedAt: now,
	}, nil
}

func normalizeJobPayload(payload json.RawMessage) string {
	if len(payload) > 0 && json.Valid(payload) {
		return string(payload)
	}
	return "{}"
}

func newJobID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("job-%d-%s", time.Now().UTC().UnixNano(), hex.EncodeToString(buf[:]))
}

// Claim 使用 FOR UPDATE SKIP LOCKED 领取就绪任务或已过期租约任务，并单调递增代次。
func (s *JobStore) Claim(ctx context.Context, owner string, limit int, now time.Time) ([]jobs.Job, error) {
	if limit <= 0 {
		limit = 10
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var rows []jobRow
	err := s.db.WithContext(ctx).Raw(`WITH picked AS (
		SELECT id FROM job
		WHERE (status = 'ready' AND run_at <= ?)
		   OR (status = 'running' AND (lease_until IS NULL OR lease_until <= ?))
		ORDER BY
			CASE WHEN status = 'running' THEN COALESCE(lease_until, run_at) ELSE run_at END ASC,
			created_at ASC,
			id ASC
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	)
	UPDATE job
	SET status = 'running',
		attempts = job.attempts + 1,
		generation = job.generation + 1,
		lease_owner = ?,
		lease_until = ?,
		updated_at = ?
	FROM picked
	WHERE job.id = picked.id
	RETURNING job.id,job.kind,job.payload,job.status,job.attempts,job.generation,job.run_at,
		job.lease_owner,job.lease_until,job.last_error,job.created_at,job.updated_at`,
		now, now, limit, owner, now.Add(jobs.DefaultLeaseDuration), now).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]jobs.Job, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

type jobRow struct {
	ID         string
	Kind       string
	Payload    []byte
	Status     string
	Attempts   int
	Generation int64
	RunAt      time.Time
	LeaseOwner string
	LeaseUntil *time.Time
	LastError  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (r jobRow) toDomain() jobs.Job {
	return jobs.Job{
		ID: r.ID, Kind: r.Kind, Payload: append(json.RawMessage(nil), r.Payload...),
		Status: jobs.Status(r.Status), Attempts: r.Attempts, Generation: r.Generation,
		RunAt: r.RunAt, LeaseOwner: r.LeaseOwner, LeaseUntil: r.LeaseUntil,
		LastError: r.LastError, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// Renew 校验当前运行态与代次并延长租约。
func (s *JobStore) Renew(ctx context.Context, id string, generation int64, leaseUntil time.Time) error {
	res := s.db.WithContext(ctx).Exec(`UPDATE job
		SET lease_until = ?, updated_at = ?
		WHERE id = ? AND status = 'running' AND generation = ?`,
		leaseUntil.UTC(), time.Now().UTC(), id, generation)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return jobs.ErrLeaseLost
	}
	return nil
}

// Complete 校验运行态与代次后标记任务完成。
func (s *JobStore) Complete(ctx context.Context, id string, generation int64) error {
	res := s.db.WithContext(ctx).Exec(`UPDATE job
		SET status = 'done', lease_owner = '', lease_until = NULL, updated_at = ?
		WHERE id = ? AND status = 'running' AND generation = ?`,
		time.Now().UTC(), id, generation)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return jobs.ErrLeaseLost
	}
	return nil
}

// Retry 校验运行态与代次后将任务退回 ready。
func (s *JobStore) Retry(ctx context.Context, id string, generation int64, code string, runAt time.Time) error {
	res := s.db.WithContext(ctx).Exec(`UPDATE job
		SET status = 'ready', run_at = ?, last_error = ?, lease_owner = '', lease_until = NULL, updated_at = ?
		WHERE id = ? AND status = 'running' AND generation = ?`,
		runAt.UTC(), code, time.Now().UTC(), id, generation)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return jobs.ErrLeaseLost
	}
	return nil
}

// Dead 在同一事务内校验运行态与代次、标记任务死信并写入 dead_letter。
func (s *JobStore) Dead(ctx context.Context, job jobs.Job, code string) error {
	now := time.Now().UTC()
	raw := normalizeJobPayload(job.Payload)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(`UPDATE job
			SET status = 'dead', last_error = ?, lease_owner = '', lease_until = NULL, updated_at = ?
			WHERE id = ? AND status = 'running' AND generation = ?`,
			code, now, job.ID, job.Generation)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return jobs.ErrLeaseLost
		}
		return tx.Exec(`INSERT INTO dead_letter(id,source,subject_id,stage,error_code,payload,created_at)
			VALUES (?,?,?,?,?,?::jsonb,?)`, "dlq-"+job.ID, "job", job.ID, job.Kind, code,
			raw, now).Error
	})
}

// ListDead 返回死信任务。
func (s *JobStore) ListDead(ctx context.Context, limit int) ([]jobs.Job, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []jobRow
	if err := s.db.WithContext(ctx).Raw(`SELECT id,kind,payload,status,attempts,generation,run_at,
		lease_owner,lease_until,last_error,created_at,updated_at FROM job WHERE status='dead'
		ORDER BY updated_at DESC LIMIT ?`, limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]jobs.Job, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

var _ jobs.Store = (*JobStore)(nil)
