package inmem

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"RaiseMyFish/internal/runtime/jobs"
)

// JobStore 实现 jobs.Store。
type JobStore struct{ db *database }

// Enqueue 写入任务。
func (s *JobStore) Enqueue(ctx context.Context, kind string, payload json.RawMessage, runAt time.Time) (jobs.Job, error) {
	if err := ctx.Err(); err != nil {
		return jobs.Job{}, err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.jobSeq++
	now := s.db.currentTime()
	job := jobs.Job{
		ID:   fmt.Sprintf("job-%d", s.db.jobSeq),
		Kind: kind, Payload: append(json.RawMessage(nil), payload...), Status: jobs.StatusReady,
		RunAt: runAt, CreatedAt: now, UpdatedAt: now,
	}
	s.db.jobs[job.ID] = job
	return job, nil
}

// Claim 领取 ready 任务并置为 running。
func (s *JobStore) Claim(ctx context.Context, owner string, limit int, now time.Time) ([]jobs.Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	out := make([]jobs.Job, 0, limit)
	for id, job := range s.db.jobs {
		if job.Status != jobs.StatusReady || job.RunAt.After(now) {
			continue
		}
		job.Status = jobs.StatusRunning
		job.Attempts++
		job.LeaseOwner = owner
		lease := now.Add(time.Minute)
		job.LeaseUntil = &lease
		job.UpdatedAt = now
		s.db.jobs[id] = job
		out = append(out, job)
		if len(out) >= limit {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RunAt.Before(out[j].RunAt) })
	return out, nil
}

// Complete 完成任务。
func (s *JobStore) Complete(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	job, ok := s.db.jobs[id]
	if !ok {
		return jobs.ErrNotFound
	}
	job.Status = jobs.StatusDone
	job.UpdatedAt = s.db.currentTime()
	s.db.jobs[id] = job
	return nil
}

// Retry 把任务退回 ready。
func (s *JobStore) Retry(ctx context.Context, id, code string, runAt time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	job, ok := s.db.jobs[id]
	if !ok {
		return jobs.ErrNotFound
	}
	job.Status = jobs.StatusReady
	job.RunAt = runAt
	job.LastError = code
	job.LeaseOwner = ""
	job.LeaseUntil = nil
	job.UpdatedAt = s.db.currentTime()
	s.db.jobs[id] = job
	return nil
}

// Dead 把任务写入死信。
func (s *JobStore) Dead(ctx context.Context, job jobs.Job, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	current, ok := s.db.jobs[job.ID]
	if !ok {
		current = job
	}
	current.Status = jobs.StatusDead
	current.LastError = code
	current.UpdatedAt = s.db.currentTime()
	s.db.jobs[job.ID] = current
	s.db.deadJobs = append(s.db.deadJobs, current)
	return nil
}

// ListDead 返回死信。
func (s *JobStore) ListDead(ctx context.Context, limit int) ([]jobs.Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := append([]jobs.Job(nil), s.db.deadJobs...)
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

var _ jobs.Store = (*JobStore)(nil)
