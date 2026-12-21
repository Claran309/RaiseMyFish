package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	coresilence "RaiseMyFish/internal/core/silence"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

type silenceAuditReader interface {
	Records() []coresilence.Decision
}

type silenceGateDeps struct {
	source  gatesilence.Source
	store   coresilence.Store
	audit   coresilence.Audit
	closeFn func() error
	enqueue func(context.Context, string, event.Event) error
	reader  silenceAuditReader
}

func (a *App) buildSilenceGateDeps(ctx context.Context) silenceGateDeps {
	if events, ok := a.Stores.Events.(*postgres.EventStore); ok {
		shadow := events.Shadow()
		pgAudit := shadow.NewGateAuditWithContext(ctx)
		return silenceGateDeps{
			source:  shadow,
			store:   shadow,
			audit:   pgAudit,
			closeFn: pgAudit.Close,
			enqueue: shadow.Enqueue,
		}
	}
	q := newInmemSilenceQueue(a.Now)
	memAudit := newInmemSilenceAudit()
	return silenceGateDeps{
		source:  q,
		store:   inmem.NewCooldowns(),
		audit:   memAudit,
		closeFn: memAudit.Close,
		enqueue: q.Enqueue,
		reader:  memAudit,
	}
}

// startSilenceGate 按配置启动 V4 主动沉默门控后台循环。
// 当 Config.SilenceGate.ShadowMode=true 时，仅在旁路执行折叠、三级门控与 gate_decision_log(shadow_mode=true) 落库，
// 绝不拦截或改变既有 V2 发送链路。
func (a *App) startSilenceGate(ctx context.Context) error {
	if !a.Config.SilenceGate.Enabled {
		return nil
	}
	strong := a.StrongReasoner
	if strong == nil {
		strong = a.Reasoner
	}
	if a.Reasoner == nil || strong == nil {
		return errors.New("沉默门控缺少推理模型")
	}

	active := !a.Config.SilenceGate.ShadowMode
	var submit func(context.Context, event.Delivery, gatesilence.Result) error
	if active {
		submit = a.SilenceSubmit
		if submit == nil {
			return errors.New("主动沉默门控缺少提案入口")
		}
	}

	deps := a.buildSilenceGateDeps(ctx)
	gate, err := gatesilence.New(gatesilence.Options{
		Fast:   a.Reasoner,
		Strong: strong,
		Store:  deps.store,
		Audit:  deps.audit,
		Read:   a.readSilenceSnapshot,
		Active: active,
	})
	if err != nil {
		_ = deps.closeFn()
		return err
	}

	a.silenceMu.Lock()
	a.silenceEnqueue = deps.enqueue
	a.silenceAudit = deps.reader
	a.silenceMu.Unlock()

	a.background.Add(1)
	go func() {
		defer a.background.Done()
		defer func() {
			a.silenceMu.Lock()
			a.silenceEnqueue = nil
			a.silenceMu.Unlock()
			_ = deps.closeFn()
		}()
		err := gate.Run(ctx, deps.source, submit)
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && a.Metrics != nil {
			a.Metrics.IncFailed()
		}
	}()
	return nil
}

// SilenceAuditRecords 返回内存模式下已记录的门控审计副本（用于离线测试与诊断）。
func (a *App) SilenceAuditRecords() []coresilence.Decision {
	a.silenceMu.RLock()
	r := a.silenceAudit
	a.silenceMu.RUnlock()
	if r == nil {
		return nil
	}
	return r.Records()
}

// enqueueSilenceShadow 在 V2 主链路落库后以非侵入旁路投递沉默门控队列。
// 任何旁路异常只记指标，绝不改变 V2 Ingest 返回值或既有发送行为。
func (a *App) enqueueSilenceShadow(ctx context.Context, res event.AppendResult) {
	if !res.Inserted {
		return
	}
	a.silenceMu.RLock()
	enqueue := a.silenceEnqueue
	a.silenceMu.RUnlock()
	if enqueue == nil {
		return
	}
	owner := strings.TrimSpace(res.Event.ActorID)
	if owner == "" {
		owner = strings.TrimSpace(a.Config.Identity.SelfID)
	}
	if owner == "" {
		owner = "system"
	}
	if err := enqueue(ctx, owner, res.Event); err != nil && a.Metrics != nil {
		a.Metrics.IncFailed()
	}
}

func (a *App) readSilenceSnapshot(ctx context.Context, d event.Delivery) (gatesilence.Snapshot, error) {
	e := d.Event
	snap := gatesilence.Snapshot{
		System: strings.TrimSpace(strings.Join([]string{
			strings.TrimSpace(a.Persona.Constitution),
			strings.TrimSpace(a.Persona.Soul),
			strings.TrimSpace(a.Persona.Rules),
		}, "\n")),
		Seq:     max(int64(1), e.Seq),
		PeerSeq: max(int64(1), e.Seq),
		Direct:  isDirectSilenceEvent(e, a.Config.Identity.SelfID, a.Config.Identity.SelfName),
	}
	if a.Stores.Scenes == nil || strings.TrimSpace(e.ThreadID) == "" {
		return snap, nil
	}
	sc, err := a.Stores.Scenes.Load(ctx, e.ThreadID)
	if err != nil {
		if errors.Is(err, scene.ErrNotFound) {
			return snap, nil
		}
		return gatesilence.Snapshot{}, err
	}
	if sc.LastSeq > 0 {
		snap.Seq = sc.LastSeq
	}
	var lines []string
	for _, rec := range sc.Recent {
		if rec.ActorID != a.Config.Identity.SelfID && rec.Seq > snap.PeerSeq {
			snap.PeerSeq = rec.Seq
		}
		if text := strings.TrimSpace(rec.Text); text != "" {
			lines = append(lines, text)
		}
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	snap.Context = strings.Join(lines, "\n")
	for i := len(sc.RecentActions) - 1; i >= 0 && len(snap.RecentSelf) < 5; i-- {
		act := sc.RecentActions[i]
		if act.Verified && strings.TrimSpace(act.Text) != "" {
			snap.RecentSelf = append(snap.RecentSelf, act.Text)
		}
	}
	return snap, nil
}

func isDirectSilenceEvent(e event.Event, selfID, selfName string) bool {
	if selfID != "" && e.AddresseeID == selfID {
		return true
	}
	if selfName != "" && strings.Contains(e.Text, selfName) {
		return true
	}
	return false
}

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
