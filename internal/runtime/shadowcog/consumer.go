// Package shadowcog 只消费持久化事实，不参与回复决策。
package shadowcog

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"RaiseMyFish/internal/config"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/jobs"
	"go.uber.org/zap"
)

const Kind = "shadow_cognition_compensate"

type Row struct {
	ID                                  string
	Seq                                 int64
	Projected, Tombstone, Pending, Dead bool
}

type Store interface {
	c.WatermarkStore
	ResolveOrCreate(context.Context, person.Account) (person.ChannelIdentity, error)
	RecordExperience(context.Context, c.ExperienceEvent) error
	Source(context.Context, string) (event.Event, error)
	Verified(context.Context, event.Event, string) (bool, error)
	Covered(context.Context, event.Event) (bool, error)
	SequenceOK(context.Context) (bool, error)
	Fence(context.Context) (uint64, error)
	XMin(context.Context) (uint64, error)
	Page(context.Context, int64, int64, int) ([]Row, error)
	Schedule(context.Context, Row) error
	RetryDead(context.Context, int64, string) error
	Queue() jobs.Store
	Views(context.Context, person.Audience, bool, int) ([]c.Projection, error)
}

type fence struct {
	targetSeq int64
	xFence    uint64
}
type Consumer struct {
	store         Store
	batch, budget int
	query, tx     time.Duration
	gate          chan struct{}
	proof         fence
	mu            sync.RWMutex
	status        Status
	samples       window
	metrics       *obs.Metrics
	log           *zap.Logger
}
type Status struct {
	Enabled    bool  `json:"enabled"`
	Fast       int64 `json:"fast_seq"`
	Safe       int64 `json:"safe_seq"`
	OldestDead int64 `json:"oldest_dead_seq"`
	Blocked    bool  `json:"safe_seq_blocked_by_dead"`
	Unsafe     bool  `json:"sequence_alert"`
	Failed     bool  `json:"failed"`
	Pending    int   `json:"pending_jobs"`
	Dead       int   `json:"dead_jobs"`
	Gaps       int   `json:"pending_gaps"`
}

func New(s Store, v config.ShadowMemory, m *obs.Metrics, l *zap.Logger) *Consumer {
	if l == nil {
		l = zap.NewNop()
	}
	return &Consumer{store: s, batch: max(1, v.BatchSize), budget: config.Default().Context.MaxPromptTokens, query: time.Duration(v.QueryTimeoutMS) * time.Millisecond, tx: time.Duration(v.TxTimeoutMS) * time.Millisecond, gate: make(chan struct{}, 1), metrics: m, log: l, status: Status{Enabled: true}}
}

// WithBudget 在启动前与现役编译器对齐总预算。
func (w *Consumer) WithBudget(n int) *Consumer {
	if n > 0 {
		w.budget = n
	}
	return w
}

func (w *Consumer) Status() Status {
	if w == nil {
		return Status{}
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.status
}

func bounded[T any](ctx context.Context, d time.Duration, f func(context.Context) (T, error)) (T, error) {
	child, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return f(child)
}
func write(ctx context.Context, d time.Duration, f func(context.Context) error) error {
	child, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return f(child)
}

func (w *Consumer) Run(ctx context.Context) {
	delay := 200 * time.Millisecond
	for ctx.Err() == nil {
		err := w.Step(ctx)
		if err != nil && ctx.Err() == nil {
			w.log.Warn("影子消费失败，等待重试")
			delay = min(5*time.Second, delay*2)
		} else {
			delay = 200 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (w *Consumer) page(ctx context.Context, after, through int64) ([]Row, error) {
	return bounded(ctx, w.query, func(q context.Context) ([]Row, error) { return w.store.Page(q, after, through, w.batch) })
}

// Step 为单写轮次。每次调用只用一次冻结的区间上界。
func (w *Consumer) Step(ctx context.Context) (err error) {
	select {
	case w.gate <- struct{}{}:
		defer func() { <-w.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	st := w.Status()
	defer func() {
		st.Failed = err != nil
		w.mu.Lock()
		w.status = st
		w.mu.Unlock()
	}()
	mark, err := bounded(ctx, w.query, w.store.Watermark)
	if err != nil {
		return err
	}
	st.Safe, st.Fast = mark.SafeSeq, mark.FastSeq
	ok, err := bounded(ctx, w.query, w.store.SequenceOK)
	st.Unsafe = !ok || err != nil
	if st.Unsafe {
		w.proof = fence{}
		if err != nil {
			return err
		}
		return errors.New("序列配置异常")
	}
	if err = w.compensate(ctx); err != nil {
		return err
	}
	rows, err := w.page(ctx, st.Fast, math.MaxInt64)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err = w.consume(ctx, r); err != nil {
			return err
		}
	}
	if len(rows) > 0 {
		top := rows[len(rows)-1].Seq
		if err = write(ctx, w.tx, func(q context.Context) error { return w.store.AdvanceFastSeq(q, top) }); err != nil {
			return err
		}
		st.Fast = top
	}
	if st.Fast <= st.Safe {
		w.proof = fence{}
		return nil
	}
	if w.proof.targetSeq <= st.Safe {
		target := st.Fast
		xid, e := bounded(ctx, w.tx, w.store.Fence)
		if e != nil {
			return e
		}
		w.proof = fence{target, xid}
	}
	xmin, err := bounded(ctx, w.query, w.store.XMin)
	if err != nil {
		return err
	}
	if xmin < w.proof.xFence {
		return nil
	}
	return w.scan(ctx, &st, w.proof.targetSeq)
}

func (w *Consumer) scan(ctx context.Context, st *Status, target int64) error {
	next := target
	st.Gaps, st.Pending, st.Dead, st.OldestDead, st.Blocked = 0, 0, 0, 0, false
	for after := st.Safe; after < target; {
		rows, err := w.page(ctx, after, target)
		if err != nil {
			return err
		}
		for _, r := range rows {
			after = r.Seq
			switch {
			case r.Dead:
				st.Dead++
				if st.OldestDead == 0 {
					st.OldestDead = r.Seq
				}
			case r.Pending:
				st.Pending++
			case r.Projected || r.Tombstone:
				continue
			default:
				if err = w.consume(ctx, r); err != nil {
					return err
				}
				// 补扫可能刚入队，按持久化结果二次确认。
				fresh, e := w.page(ctx, r.Seq-1, r.Seq)
				if e != nil {
					return e
				}
				if len(fresh) == 1 && (fresh[0].Projected || fresh[0].Tombstone) && !fresh[0].Pending && !fresh[0].Dead {
					continue
				}
				st.Gaps++
			}
			next = min(next, r.Seq-1)
		}
		if len(rows) < w.batch {
			break
		}
	}
	st.Blocked = st.OldestDead != 0 && st.OldestDead-1 == next
	if next > st.Safe {
		if err := write(ctx, w.tx, func(q context.Context) error { return w.store.AdvanceSafeSeq(q, next) }); err != nil {
			return err
		}
		st.Safe = next
	}
	// 阻断期间可复用原目标的证明，目标增长必须重新取栅栏。
	if next == target || target < st.Fast {
		w.proof = fence{}
	}
	return nil
}
