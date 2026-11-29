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
	raw := "{}"
	if len(payload) > 0 && json.Valid(payload) {
		raw = string(payload)
	}
	id := newJobID()
	now := time.Now().UTC()
	if err := s.db.WithContext(ctx).Exec(`INSERT INTO job(
		id,kind,payload,status,attempts,run_at,created_at,updated_at
	) VALUES (?,?,?::jsonb,'ready',0,?,?,?)`, id, kind, raw, runAt, now, now).Error; err != nil {
		return jobs.Job{}, err
	}
	return jobs.Job{ID: id, Kind: kind, Payload: json.RawMessage(raw), Status: jobs.StatusReady, RunAt: runAt, CreatedAt: now, UpdatedAt: now}, nil
}

func newJobID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("job-%d-%s", time.Now().UTC().UnixNano(), hex.EncodeToString(buf[:]))
}

// Claim 使用 FOR UPDATE SKIP LOCKED 领取任务。
func (s *JobStore) Claim(ctx context.Context, owner string, limit int, now time.Time) ([]jobs.Job, error) {
	if limit <= 0 {
		limit = 10
	}
	var rows []jobRow
	err := s.db.WithContext(ctx).Raw(`WITH picked AS (
		SELECT id FROM job WHERE status='ready' AND run_at <= ?
		ORDER BY run_at ASC LIMIT ? FOR UPDATE SKIP LOCKED
	)
	UPDATE job SET status='running',attempts=job.attempts+1,lease_owner=?,lease_until=?,updated_at=?
	FROM picked WHERE job.id=picked.id
	RETURNING job.id,job.kind,job.payload,job.status,job.attempts,job.run_at,job.lease_owner,
		job.lease_until,job.last_error,job.created_at,job.updated_at`,
		now, limit, owner, now.Add(time.Minute), now).Scan(&rows).Error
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
		Status: jobs.Status(r.Status), Attempts: r.Attempts, RunAt: r.RunAt,
		LeaseOwner: r.LeaseOwner, LeaseUntil: r.LeaseUntil, LastError: r.LastError,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// Complete 完成任务。
func (s *JobStore) Complete(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Exec(`UPDATE job SET status='done',lease_owner='',lease_until=NULL,updated_at=?
		WHERE id=?`, time.Now().UTC(), id).Error
}

// Retry 退回 ready。
func (s *JobStore) Retry(ctx context.Context, id, code string, runAt time.Time) error {
	return s.db.WithContext(ctx).Exec(`UPDATE job SET status='ready',run_at=?,last_error=?,
		lease_owner='',lease_until=NULL,updated_at=? WHERE id=?`,
		runAt, code, time.Now().UTC(), id).Error
}

// Dead 写死信并标记任务。
func (s *JobStore) Dead(ctx context.Context, job jobs.Job, code string) error {
	now := time.Now().UTC()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO dead_letter(id,source,subject_id,stage,error_code,payload,created_at)
			VALUES (?,?,?,?,?,?::jsonb,?)`, "dlq-"+job.ID, "job", job.ID, job.Kind, code,
			string(job.Payload), now).Error; err != nil {
			return err
		}
		return tx.Exec(`UPDATE job SET status='dead',last_error=?,lease_owner='',lease_until=NULL,updated_at=?
			WHERE id=?`, code, now, job.ID).Error
	})
}

// ListDead 返回死信。
func (s *JobStore) ListDead(ctx context.Context, limit int) ([]jobs.Job, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []jobRow
	if err := s.db.WithContext(ctx).Raw(`SELECT id,kind,payload,status,attempts,run_at,lease_owner,
		lease_until,last_error,created_at,updated_at FROM job WHERE status='dead'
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
