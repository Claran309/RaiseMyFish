package inmem

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
)

var (
	_ event.Queue       = (*ShadowStore)(nil)
	_ event.DomainQueue = (*ShadowStore)(nil)
	_ event.SelfQueue   = (*ShadowStore)(nil)
	_ event.QueuedLog   = (*EventStore)(nil)
)

type outboxItem struct {
	id             string
	owner          string
	batch          event.Batch
	rawPayload     []byte
	status         string
	attempts       int
	leaseToken     string
	leaseUntil     time.Time
	reconsider     bool
	selfStatus     string
	selfLeaseToken string
	selfLeaseUntil time.Time
}

type outboxState struct {
	items  []*outboxItem
	seen   map[string]struct{}
	notify chan struct{}
}

func newOutboxState() *outboxState {
	return &outboxState{
		seen:   make(map[string]struct{}),
		notify: make(chan struct{}, 1),
	}
}

func (o *outboxState) signal() {
	select {
	case o.notify <- struct{}{}:
	default:
	}
}

// AppendQueued 为内存后端提供与 PG17 对称的原子事件追加与 outbox 入队入口。
func (s *EventStore) AppendQueued(ctx context.Context, owner string, input event.Event) (event.AppendResult, error) {
	res, err := s.Append(ctx, input)
	if err != nil || !res.Inserted {
		return res, err
	}
	e := res.Event
	e.RawPayload = input.RawPayload
	shadow := s.shadowStore()
	if err := shadow.Enqueue(ctx, owner, e); err != nil {
		return event.AppendResult{}, err
	}
	return res, nil
}

func (s *EventStore) shadowStore() *ShadowStore {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if s.db.shadow != nil {
		return s.db.shadow
	}
	s.db.shadow = newShadowStoreWithDB(s.db)
	return s.db.shadow
}

func (s *ShadowStore) outboxNow() time.Time {
	if s.db != nil && s.db.now != nil {
		return s.db.currentTime()
	}
	return s.cognitionNow().UTC()
}

// Enqueue 提供与 PG17 ShadowStore.Enqueue 语义等价的去重、窗口折叠与双游标隔离。
func (s *ShadowStore) Enqueue(ctx context.Context, owner string, input event.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := s.outboxNow()
	e, err := input.Normalize(now)
	if err != nil {
		return err
	}
	if strings.TrimSpace(owner) == "" || len(e.ID) > 128 || e.OccurredAt.IsZero() {
		return errors.New("缺少事件归属、时间或事件标识过长")
	}
	var raw []byte
	if e.Scope == event.ScopeSystem && len(input.RawPayload) > 0 {
		raw = append([]byte(nil), input.RawPayload...)
	}
	batch := event.NewBatch(e, now)
	initStatus := "pending"
	initSelfStatus := "pending"
	if e.Domain == event.Conversation {
		initSelfStatus = "skipped"
	} else if event.IsContextOnlySelfKind(e.Kind) {
		initStatus = "done"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.outbox.seen[e.DedupeKey]; dup {
		return nil
	}
	s.outbox.seen[e.DedupeKey] = struct{}{}

	if batch.Event.CoalesceKey != "" {
		for i := len(s.outbox.items) - 1; i >= 0; i-- {
			item := s.outbox.items[i]
			if item.owner != owner || item.reconsider {
				continue
			}
			canFold := item.status == "pending"
			if e.Domain != event.Conversation {
				if event.IsContextOnlySelfKind(e.Kind) {
					canFold = item.selfStatus == "pending"
				} else {
					canFold = item.status == "pending" && item.selfStatus == "pending"
				}
			}
			if !canFold {
				continue
			}
			if merged, ok := item.batch.Merge(batch); ok {
				item.batch = merged
				s.outbox.items = append(s.outbox.items, &outboxItem{
					id:         e.ID,
					owner:      owner,
					batch:      batch,
					rawPayload: raw,
					status:     "done",
					selfStatus: "skipped",
				})
				s.outbox.signal()
				return nil
			}
		}
	}

	s.outbox.items = append(s.outbox.items, &outboxItem{
		id:         e.ID,
		owner:      owner,
		batch:      batch,
		rawPayload: raw,
		status:     initStatus,
		selfStatus: initSelfStatus,
	})
	s.outbox.signal()
	return nil
}

func (s *ShadowStore) Claim(ctx context.Context) (event.Delivery, error) {
	return s.ClaimDomains(ctx)
}

func (s *ShadowStore) ClaimDomains(ctx context.Context, domains ...event.Domain) (event.Delivery, error) {
	if err := ctx.Err(); err != nil {
		return event.Delivery{}, err
	}
	now := s.outboxNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	var chosen *outboxItem
	for _, item := range s.outbox.items {
		if len(domains) > 0 && !slices.Contains(domains, item.batch.Event.Domain) {
			continue
		}
		due := (item.status == "pending" && !item.batch.Due.After(now)) ||
			(item.status == "processing" && !item.leaseUntil.After(now))
		if !due {
			continue
		}
		if item.attempts >= event.MaxDeliveryAttempts {
			item.status = "dead"
			item.leaseToken = ""
			item.leaseUntil = time.Time{}
			continue
		}
		if chosen == nil || item.batch.Due.Before(chosen.batch.Due) ||
			(item.batch.Due.Equal(chosen.batch.Due) && item.id < chosen.id) {
			chosen = item
		}
	}
	if chosen == nil {
		return event.Delivery{}, event.ErrNotFound
	}
	token := id.New("lease")
	chosen.attempts++
	chosen.status = "processing"
	chosen.leaseToken = token
	chosen.leaseUntil = now.Add(2 * time.Minute)
	e, err := chosen.batch.Event.Normalize(now)
	if err != nil {
		return event.Delivery{}, err
	}
	return event.Delivery{
		Event:      e,
		Owner:      chosen.owner,
		Token:      token,
		Reconsider: chosen.reconsider,
		Attempts:   chosen.attempts,
	}, nil
}

func (s *ShadowStore) Finish(ctx context.Context, d event.Delivery, again time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := s.outboxNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.outbox.items {
		if item.id != d.Event.ID {
			continue
		}
		if item.status != "processing" || item.leaseToken != d.Token || !item.leaseUntil.After(now) {
			return errors.New("租约失效或已复评")
		}
		if !again.IsZero() {
			if item.reconsider {
				return errors.New("租约失效或已复评")
			}
			item.status = "pending"
			item.reconsider = true
			item.batch.Due = again.UTC()
			item.leaseToken = ""
			item.leaseUntil = time.Time{}
			s.outbox.signal()
			return nil
		}
		item.status = "done"
		if d.Dead {
			item.status = "dead"
		}
		item.leaseToken = ""
		item.leaseUntil = time.Time{}
		return nil
	}
	return errors.New("租约失效或已复评")
}

// ClaimSelf 专供 SelfExperienceIngestor 认领非对话域（system/account/environment）到期记录。
func (s *ShadowStore) ClaimSelf(ctx context.Context) (event.Delivery, error) {
	if err := ctx.Err(); err != nil {
		return event.Delivery{}, err
	}
	now := s.outboxNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	var chosen *outboxItem
	for _, item := range s.outbox.items {
		dom := item.batch.Event.Domain
		if dom != event.System && dom != event.Account && dom != event.Environment {
			continue
		}
		due := (item.selfStatus == "pending" && !item.batch.Due.After(now)) ||
			(item.selfStatus == "processing" && !item.selfLeaseUntil.After(now))
		if !due {
			continue
		}
		if chosen == nil || item.batch.Due.Before(chosen.batch.Due) ||
			(item.batch.Due.Equal(chosen.batch.Due) && item.id < chosen.id) {
			chosen = item
		}
	}
	if chosen == nil {
		return event.Delivery{}, event.ErrNotFound
	}
	token := id.New("selflease")
	chosen.selfStatus = "processing"
	chosen.selfLeaseToken = token
	chosen.selfLeaseUntil = now.Add(2 * time.Minute)
	e, err := chosen.batch.Event.Normalize(now)
	if err != nil {
		return event.Delivery{}, err
	}
	return event.Delivery{
		Event: e,
		Owner: chosen.owner,
		Token: token,
	}, nil
}

// FinishSelf 确认 SelfExperienceIngestor 处理完成并校验独立租约令牌。
func (s *ShadowStore) FinishSelf(ctx context.Context, d event.Delivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := s.outboxNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.outbox.items {
		if item.id != d.Event.ID {
			continue
		}
		if item.selfStatus != "processing" || item.selfLeaseToken != d.Token || !item.selfLeaseUntil.After(now) {
			return errors.New("自身感知消费租约失效")
		}
		item.selfStatus = "done"
		item.selfLeaseToken = ""
		item.selfLeaseUntil = time.Time{}
		return nil
	}
	return errors.New("自身感知消费租约失效")
}

func (s *ShadowStore) Listen(ctx context.Context, wake chan<- struct{}) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.outbox.notify:
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}
}

func (s *ShadowStore) NextDue(ctx context.Context) (time.Time, error) {
	return s.NextDueDomains(ctx)
}

func (s *ShadowStore) NextDueDomains(ctx context.Context, domains ...event.Domain) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	now := s.outboxNow()
	s.mu.RLock()
	defer s.mu.RUnlock()
	next := now.Add(5 * time.Second)
	for _, item := range s.outbox.items {
		if item.status != "pending" {
			continue
		}
		if len(domains) > 0 && !slices.Contains(domains, item.batch.Event.Domain) {
			continue
		}
		if item.batch.Due.Before(next) {
			next = item.batch.Due
		}
	}
	return next, nil
}

func (s *ShadowStore) NextDueSelf(ctx context.Context) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	now := s.outboxNow()
	s.mu.RLock()
	defer s.mu.RUnlock()
	next := now.Add(5 * time.Second)
	for _, item := range s.outbox.items {
		dom := item.batch.Event.Domain
		if item.selfStatus != "pending" || (dom != event.System && dom != event.Account && dom != event.Environment) {
			continue
		}
		if item.batch.Due.Before(next) {
			next = item.batch.Due
		}
	}
	return next, nil
}
