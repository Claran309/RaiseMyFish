// Package jobs 提供分片任务领取、重试与死信语义，供摘要/embedding/清理使用。
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"RaiseMyFish/internal/obs"
)

// Status 是任务生命周期。
type Status string

const (
	StatusReady   Status = "ready"
	StatusRunning Status = "running"
	StatusDone    Status = "done"
	StatusDead    Status = "dead"
)

// Job 是一条持久任务。
type Job struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Payload    json.RawMessage `json:"payload"`
	Status     Status          `json:"status"`
	Attempts   int             `json:"attempts"`
	RunAt      time.Time       `json:"run_at"`
	LeaseOwner string          `json:"lease_owner"`
	LeaseUntil *time.Time      `json:"lease_until,omitempty"`
	LastError  string          `json:"last_error"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// Store 是任务队列端口。
type Store interface {
	Enqueue(context.Context, string, json.RawMessage, time.Time) (Job, error)
	Claim(context.Context, string, int, time.Time) ([]Job, error)
	Complete(context.Context, string) error
	Retry(context.Context, string, string, time.Time) error
	Dead(context.Context, Job, string) error
	ListDead(context.Context, int) ([]Job, error)
}

// Handler 处理一个任务。
type Handler func(context.Context, Job) error

// Runner 按 tick 领取并执行任务。
type Runner struct {
	store    Store
	handlers map[string]Handler
	owner    string
	max      int
	metrics  *obs.Metrics
	now      func() time.Time
}

// NewRunner 构造任务执行器。
func NewRunner(store Store, handlers map[string]Handler, owner string, maxAttempts int, metrics *obs.Metrics, now func() time.Time) (*Runner, error) {
	if store == nil {
		return nil, errors.New("任务存储不能为 nil")
	}
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	if now == nil {
		now = time.Now
	}
	copyHandlers := make(map[string]Handler, len(handlers))
	for kind, handler := range handlers {
		if handler != nil {
			copyHandlers[kind] = handler
		}
	}
	return &Runner{store: store, handlers: copyHandlers, owner: owner, max: maxAttempts, metrics: metrics, now: now}, nil
}

// Step 领取并处理一批任务，返回处理数量。
func (r *Runner) Step(ctx context.Context, limit int) (int, error) {
	now := r.now().UTC()
	jobs, err := r.store.Claim(ctx, r.owner, limit, now)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, job := range jobs {
		handler := r.handlers[job.Kind]
		if handler == nil {
			r.dead(ctx, job, "unknown_job_kind")
			n++
			continue
		}
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := handler(runCtx, job)
		cancel()
		if err == nil {
			if completeErr := r.store.Complete(ctx, job.ID); completeErr != nil {
				return n, completeErr
			}
			n++
			continue
		}
		if job.Attempts >= r.max {
			r.dead(ctx, job, "max_attempts")
		} else {
			retryAt := now.Add(backoff(job.Attempts))
			if retryErr := r.store.Retry(ctx, job.ID, safeCode(err), retryAt); retryErr != nil {
				return n, retryErr
			}
		}
		n++
	}
	return n, nil
}

func (r *Runner) dead(ctx context.Context, job Job, code string) {
	_ = r.store.Dead(ctx, job, code)
	if r.metrics != nil {
		r.metrics.IncFailed()
	}
}

func backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := time.Duration(1<<min(attempt, 8)) * time.Second
	if d > 5*time.Minute {
		return 5 * time.Minute
	}
	return d
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func safeCode(err error) string {
	if err == nil {
		return ""
	}
	type coded interface{ ErrorCode() string }
	var c coded
	if errors.As(err, &c) && c.ErrorCode() != "" {
		return c.ErrorCode()
	}
	return "job_failed"
}

// ErrNotFound 表示任务不存在。
var ErrNotFound = errors.New("任务不存在")

// ValidatePayload 确保 payload 是合法 JSON。
func ValidatePayload(payload json.RawMessage) error {
	if len(payload) == 0 {
		return nil
	}
	if !json.Valid(payload) {
		return fmt.Errorf("任务 payload 不是合法 JSON")
	}
	return nil
}
