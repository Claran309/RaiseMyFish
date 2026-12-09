// Package jobs 提供分片任务领取、租约续租、代次校验、重试与死信语义，供摘要/embedding/清理使用。
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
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

// DefaultLeaseDuration 是任务领取后的默认租约时长。
const (
	DefaultLeaseDuration  = time.Minute
	defaultHandlerTimeout = 2 * time.Minute
	defaultRenewTimeout   = 5 * time.Second
)

// Job 是一条持久任务。
type Job struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Payload    json.RawMessage `json:"payload"`
	Status     Status          `json:"status"`
	Attempts   int             `json:"attempts"`
	Generation int64           `json:"generation"`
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
	Renew(context.Context, string, int64, time.Time) error
	Complete(context.Context, string, int64) error
	Retry(context.Context, string, int64, string, time.Time) error
	Dead(context.Context, Job, string) error
	ListDead(context.Context, int) ([]Job, error)
}

// Handler 处理一个任务。
type Handler func(context.Context, Job) error

// Runner 按空闲槽位领取并执行任务。
type Runner struct {
	store          Store
	handlers       map[string]Handler
	owner          string
	max            int
	metrics        *obs.Metrics
	now            func() time.Time
	leaseTTL       time.Duration
	renewInterval  time.Duration
	handlerTimeout time.Duration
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
	return &Runner{
		store:          store,
		handlers:       copyHandlers,
		owner:          owner,
		max:            maxAttempts,
		metrics:        metrics,
		now:            now,
		leaseTTL:       DefaultLeaseDuration,
		renewInterval:  DefaultLeaseDuration / 3,
		handlerTimeout: defaultHandlerTimeout,
	}, nil
}

// SetLease 配置租约时长与续租间隔（供慢任务或测试按需调整）。
func (r *Runner) SetLease(ttl, renewInterval time.Duration) {
	if ttl > 0 {
		r.leaseTTL = ttl
	}
	if renewInterval > 0 {
		r.renewInterval = renewInterval
	}
}

// SetHandlerTimeout 配置单个任务处理器超时时间。
func (r *Runner) SetHandlerTimeout(timeout time.Duration) {
	if timeout > 0 {
		r.handlerTimeout = timeout
	}
}

func (r *Runner) leaseDuration() time.Duration {
	if r.leaseTTL > 0 {
		return r.leaseTTL
	}
	return DefaultLeaseDuration
}

func (r *Runner) effectiveRenewInterval() time.Duration {
	if r.renewInterval > 0 {
		return r.renewInterval
	}
	d := r.leaseDuration() / 3
	if d <= 0 {
		return 20 * time.Second
	}
	return d
}

// Step 按单槽位逐条领取并处理最多 limit 个任务，返回实际处理数量。
func (r *Runner) Step(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 10
	}
	n := 0
	for n < limit {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		claimNow := r.now().UTC()
		claimed, err := r.store.Claim(ctx, r.owner, 1, claimNow)
		if err != nil {
			return n, err
		}
		if len(claimed) == 0 {
			break
		}
		job := claimed[0]
		handler := r.handlers[job.Kind]
		if handler == nil {
			if deadErr := r.dead(ctx, job, "unknown_job_kind"); deadErr != nil {
				return n, deadErr
			}
			n++
			continue
		}
		err, leaseErr := r.runWithLease(ctx, job, handler)
		if leaseErr != nil {
			return n, fmt.Errorf("任务执行期间租约失效(id=%s, generation=%d): %w", job.ID, job.Generation, leaseErr)
		}
		if err == nil {
			if completeErr := r.store.Complete(ctx, job.ID, job.Generation); completeErr != nil {
				return n, fmt.Errorf("完成任务失败(id=%s, generation=%d): %w", job.ID, job.Generation, completeErr)
			}
			n++
			continue
		}
		if job.Attempts >= r.max {
			if deadErr := r.dead(ctx, job, "max_attempts"); deadErr != nil {
				return n, deadErr
			}
		} else {
			retryAt := r.now().UTC().Add(backoff(job.Attempts))
			if retryErr := r.store.Retry(ctx, job.ID, job.Generation, safeCode(err), retryAt); retryErr != nil {
				return n, fmt.Errorf("安排任务重试失败(id=%s, generation=%d): %w", job.ID, job.Generation, retryErr)
			}
		}
		n++
	}
	return n, nil
}

func (r *Runner) runWithLease(ctx context.Context, job Job, handler Handler) (error, error) {
	timeout := r.handlerTimeout
	if timeout <= 0 {
		timeout = defaultHandlerTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		leaseMu  sync.Mutex
		leaseErr error
	)
	stopRenew := make(chan struct{})
	renewDone := make(chan struct{})
	interval := r.effectiveRenewInterval()

	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopRenew:
				return
			case <-runCtx.Done():
				return
			case <-ticker.C:
				renewCtx, renewCancel := context.WithTimeout(ctx, defaultRenewTimeout)
				nextLease := r.now().UTC().Add(r.leaseDuration())
				err := r.store.Renew(renewCtx, job.ID, job.Generation, nextLease)
				renewCancel()
				if errors.Is(err, ErrLeaseLost) {
					leaseMu.Lock()
					leaseErr = err
					leaseMu.Unlock()
					cancel()
					return
				}
			}
		}
	}()

	err := handler(runCtx, job)
	close(stopRenew)
	<-renewDone

	leaseMu.Lock()
	lostErr := leaseErr
	leaseMu.Unlock()
	return err, lostErr
}

func (r *Runner) dead(ctx context.Context, job Job, code string) error {
	if err := r.store.Dead(ctx, job, code); err != nil {
		return fmt.Errorf("写入任务死信失败(id=%s, generation=%d): %w", job.ID, job.Generation, err)
	}
	if r.metrics != nil {
		r.metrics.IncFailed()
	}
	return nil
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

// ErrLeaseLost 表示任务租约已失效、代次不匹配或已被其他执行者接管。
var ErrLeaseLost = errors.New("任务租约已失效")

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
