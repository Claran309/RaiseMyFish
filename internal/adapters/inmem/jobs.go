package inmem

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/runtime/jobs"
	"RaiseMyFish/internal/runtime/shadowcog"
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
	if runAt.IsZero() {
		runAt = now
	}
	job := jobs.Job{
		ID: fmt.Sprintf("job-%d", s.db.jobSeq), Kind: kind,
		Payload: append(json.RawMessage(nil), payload...), Status: jobs.StatusReady,
		Generation: 0, RunAt: runAt, CreatedAt: now, UpdatedAt: now,
	}
	s.db.jobs[job.ID] = cloneJob(job)
	return cloneJob(job), nil
}

// Claim 领取 ready 任务或已过期租约的 running 任务，并单调递增代次。
func (s *JobStore) Claim(ctx context.Context, owner string, limit int, now time.Time) ([]jobs.Job, error) {
	return s.Regular().Claim(ctx, owner, limit, now)
}
func (s scopedQueue) Claim(ctx context.Context, owner string, limit int, now time.Time) ([]jobs.Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	if now.IsZero() {
		now = s.db.currentTime()
	} else {
		now = now.UTC()
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()

	candidates := make([]jobs.Job, 0, len(s.db.jobs))
	for _, job := range s.db.jobs {
		if s.kind != "" && job.Kind != s.kind || s.kind == "" && (job.Kind == shadowcog.Kind || job.Kind == c.ConsolidationKind) {
			continue
		}
		if job.Status == jobs.StatusReady && !job.RunAt.After(now) {
			candidates = append(candidates, job)
			continue
		}
		if job.Status == jobs.StatusRunning && (job.LeaseUntil == nil || !job.LeaseUntil.After(now)) {
			candidates = append(candidates, job)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		ti := jobDueTime(candidates[i])
		tj := jobDueTime(candidates[j])
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if !candidates[i].CreatedAt.Equal(candidates[j].CreatedAt) {
			return candidates[i].CreatedAt.Before(candidates[j].CreatedAt)
		}
		return candidates[i].ID < candidates[j].ID
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	out := make([]jobs.Job, 0, len(candidates))
	for _, job := range candidates {
		job.Status = jobs.StatusRunning
		job.Attempts++
		job.Generation++
		job.LeaseOwner = owner
		lease := now.Add(jobs.DefaultLeaseDuration)
		job.LeaseUntil = &lease
		job.UpdatedAt = now
		s.db.jobs[job.ID] = cloneJob(job)
		out = append(out, cloneJob(job))
	}
	return out, nil
}

// Renew 校验运行态与代次并延长租约。
func (s *JobStore) Renew(ctx context.Context, id string, generation int64, leaseUntil time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	job, ok := s.db.jobs[id]
	if !ok || job.Status != jobs.StatusRunning || job.Generation != generation {
		return jobs.ErrLeaseLost
	}
	lease := leaseUntil.UTC()
	job.LeaseUntil = &lease
	job.UpdatedAt = s.db.currentTime()
	s.db.jobs[id] = cloneJob(job)
	return nil
}

// Complete 校验运行态与代次后标记任务完成。
func (s *JobStore) Complete(ctx context.Context, id string, generation int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	job, ok := s.db.jobs[id]
	if !ok || job.Status != jobs.StatusRunning || job.Generation != generation {
		return jobs.ErrLeaseLost
	}
	job.Status = jobs.StatusDone
	job.LeaseOwner = ""
	job.LeaseUntil = nil
	job.UpdatedAt = s.db.currentTime()
	s.db.jobs[id] = cloneJob(job)
	return nil
}

// Retry 校验运行态与代次后把任务退回 ready。
func (s *JobStore) Retry(ctx context.Context, id string, generation int64, code string, runAt time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	job, ok := s.db.jobs[id]
	if !ok || job.Status != jobs.StatusRunning || job.Generation != generation {
		return jobs.ErrLeaseLost
	}
	job.Status = jobs.StatusReady
	job.RunAt = runAt.UTC()
	job.LastError = code
	job.LeaseOwner = ""
	job.LeaseUntil = nil
	job.UpdatedAt = s.db.currentTime()
	s.db.jobs[id] = cloneJob(job)
	return nil
}

// Dead 校验运行态与代次后把任务写入死信。
func (s *JobStore) Dead(ctx context.Context, job jobs.Job, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	current, ok := s.db.jobs[job.ID]
	if !ok || current.Status != jobs.StatusRunning || current.Generation != job.Generation {
		return jobs.ErrLeaseLost
	}
	current.Status = jobs.StatusDead
	current.LastError = code
	current.LeaseOwner = ""
	current.LeaseUntil = nil
	current.UpdatedAt = s.db.currentTime()
	s.db.jobs[job.ID] = cloneJob(current)
	s.db.deadJobs = append(s.db.deadJobs, cloneJob(current))
	return nil
}

// ListDead 返回死信。
func (s *JobStore) ListDead(ctx context.Context, limit int) ([]jobs.Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]jobs.Job, 0, len(s.db.deadJobs))
	for _, j := range s.db.deadJobs {
		out = append(out, cloneJob(j))
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func jobDueTime(job jobs.Job) time.Time {
	if job.Status == jobs.StatusRunning && job.LeaseUntil != nil {
		return *job.LeaseUntil
	}
	return job.RunAt
}

func cloneJob(job jobs.Job) jobs.Job {
	cp := job
	if job.Payload != nil {
		cp.Payload = append(json.RawMessage(nil), job.Payload...)
	}
	if job.LeaseUntil != nil {
		t := *job.LeaseUntil
		cp.LeaseUntil = &t
	}
	return cp
}

var _ jobs.Store = (*JobStore)(nil)

type scopedQueue struct {
	*JobStore
	kind string
}

func (s *JobStore) Regular() jobs.Store  { return scopedQueue{s, ""} }
func (s *ShadowStore) Queue() jobs.Store { return scopedQueue{&JobStore{s.db}, shadowcog.Kind} }
func (s *ShadowStore) ConsolidationQueue() jobs.Store {
	return scopedQueue{&JobStore{s.db}, c.ConsolidationKind}
}
