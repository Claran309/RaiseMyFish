package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/event"
	coresilence "RaiseMyFish/internal/core/silence"
)

// inmemSilenceAudit 为内存后端提供并发安全的门控审计收集器。
type inmemSilenceAudit struct {
	mu      sync.Mutex
	records []coresilence.Decision
}

func newInmemSilenceAudit() *inmemSilenceAudit { return &inmemSilenceAudit{} }

func (a *inmemSilenceAudit) Record(d coresilence.Decision) bool {
	a.mu.Lock()
	a.records = append(a.records, d)
	a.mu.Unlock()
	return true
}

func (a *inmemSilenceAudit) Records() []coresilence.Decision {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]coresilence.Decision(nil), a.records...)
}

func (a *inmemSilenceAudit) Close() error { return nil }

type inmemOutboxItem struct {
	id         string
	owner      string
	batch      event.Batch
	status     string
	reconsider bool
	leaseUntil time.Time
}

// inmemSilenceQueue 为内存/Demo 模式提供支持窗口折叠（event.NewBatch/Merge）的门控队列。
type inmemSilenceQueue struct {
	mu     sync.Mutex
	now    func() time.Time
	items  []*inmemOutboxItem
	seen   map[string]struct{}
	notify chan struct{}
}

func newInmemSilenceQueue(now func() time.Time) *inmemSilenceQueue {
	if now == nil {
		now = time.Now
	}
	return &inmemSilenceQueue{
		now:    now,
		seen:   make(map[string]struct{}),
		notify: make(chan struct{}, 1),
	}
}

func (q *inmemSilenceQueue) Enqueue(ctx context.Context, owner string, input event.Event) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	now := q.now().UTC()
	e, err := input.Normalize(now)
	if err != nil {
		return err
	}
	if strings.TrimSpace(owner) == "" || len(e.ID) > 128 || e.OccurredAt.IsZero() {
		return errors.New("缺少事件归属、时间或事件标识过长")
	}
	batch := event.NewBatch(e, now)

	q.mu.Lock()
	defer q.mu.Unlock()
	if _, dup := q.seen[e.DedupeKey]; dup {
		return nil
	}
	q.seen[e.DedupeKey] = struct{}{}
	if batch.Event.CoalesceKey != "" {
		for i := len(q.items) - 1; i >= 0; i-- {
			item := q.items[i]
			if item.status != "pending" || item.reconsider || item.owner != owner {
				continue
			}
			if merged, ok := item.batch.Merge(batch); ok {
				item.batch = merged
				q.signalLocked()
				return nil
			}
		}
	}
	q.items = append(q.items, &inmemOutboxItem{
		id:     e.ID,
		owner:  owner,
		batch:  batch,
		status: "pending",
	})
	q.signalLocked()
	return nil
}

func (q *inmemSilenceQueue) Claim(ctx context.Context) (event.Delivery, error) {
	if ctx.Err() != nil {
		return event.Delivery{}, ctx.Err()
	}
	now := q.now().UTC()
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range q.items {
		due := (item.status == "pending" && !item.batch.Due.After(now)) ||
			(item.status == "processing" && !item.leaseUntil.After(now))
		if !due {
			continue
		}
		item.status = "processing"
		item.leaseUntil = now.Add(2 * time.Minute)
		return event.Delivery{
			Event:      item.batch.Event,
			Owner:      item.owner,
			Token:      item.id,
			Reconsider: item.reconsider,
		}, nil
	}
	return event.Delivery{}, event.ErrNotFound
}

func (q *inmemSilenceQueue) Finish(ctx context.Context, d event.Delivery, reconsiderAt time.Time) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range q.items {
		if item.id != d.Event.ID {
			continue
		}
		if !reconsiderAt.IsZero() && !item.reconsider {
			item.status = "pending"
			item.reconsider = true
			item.batch.Due = reconsiderAt
			item.leaseUntil = time.Time{}
			q.signalLocked()
			return nil
		}
		item.status = "done"
		item.leaseUntil = time.Time{}
		return nil
	}
	return nil
}

func (q *inmemSilenceQueue) Listen(ctx context.Context, wake chan<- struct{}) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-q.notify:
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}
}

func (q *inmemSilenceQueue) NextDue(ctx context.Context) (time.Time, error) {
	if ctx.Err() != nil {
		return time.Time{}, ctx.Err()
	}
	now := q.now().UTC()
	q.mu.Lock()
	defer q.mu.Unlock()
	next := now.Add(5 * time.Second)
	for _, item := range q.items {
		if item.status == "pending" && item.batch.Due.Before(next) {
			next = item.batch.Due
		}
	}
	return next, nil
}

func (q *inmemSilenceQueue) signalLocked() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}
