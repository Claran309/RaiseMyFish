// Package room 提供每线程单写者的场景 actor 与注意力 tick。
package room

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/obs"
	"go.uber.org/zap"
)

// Sink 接收注意力机会；实现不得在场景 actor 内阻塞长时间。
type Sink interface {
	Submit(context.Context, attention.Opportunity, scene.Scene) error
}

// Options 是房间管理器配置。
type Options struct {
	ChannelSelfIDs    map[event.Channel]string
	SelfID            string
	SelfName          string
	OwnerIDs          []string
	OwnerIDsFor       func(event.Channel) []string
	ActorQueue        int
	ActorIdleTTL      time.Duration
	ActorLimit        int
	AttentionMax      int
	LiveDirectOnly    bool
	LiveRoomProactive bool
	OverloadQueue     int
}

// WarmOptions 限制优先预热的线程扫描范围和每页事件数。
type WarmOptions struct {
	AutoReplySince   time.Time
	Window           time.Duration
	MaxThreads       int
	ScanThreads      int
	MaxCatchupEvents int
	// ThroughSeq 固定启动回放的上界；空值时由预热读取当前日志水位。
	ThroughSeq *int64
}

// WarmResult 是一次有界启动恢复的摘要。
type WarmResult struct {
	Scanned       int
	Recovered     int
	CatchupEvents int
	Skipped       []string
}

// Deps 是房间管理器依赖。
type Deps struct {
	Events      event.Log
	Scenes      scene.Store
	Projections scene.ProjectionStore
	// PrepareProjection 检查回放前置条件并确定场景采用的回复资格。
	PrepareProjection func(context.Context, event.Event) (event.Event, bool, error)
	Self              self.Repository
	Memory            memory.Repository
	Perception        perception.Store
	State             *self.StateService
	Attention         attention.Store
	Sink              Sink
	Metrics           *obs.Metrics
	Logger            *zap.Logger
	Clock             func() time.Time
	Options           Options
	ChannelGate       func(event.Channel) (allowReply bool, autoReplySince time.Time, blockReason string)
	SilenceGateOwns   func(scene.Scene) bool
}

// Manager 管理线程 actor 与注意力评估。
type Manager struct {
	autoReplySince         time.Time
	deps                   Deps
	projections            scene.ProjectionStore
	ctx                    context.Context
	cancel                 context.CancelFunc
	mu                     sync.RWMutex
	actors                 map[string]*actor
	warmReplies            map[replyKey]time.Time
	errCh                  chan error
	closed                 chan struct{}
	closeOnce              sync.Once
	actorWG                sync.WaitGroup
	proactiveMu            sync.RWMutex
	liveRoomProactive      bool
	liveRoomProactiveSince time.Time
	nonDeliveryDedup       *nonDeliveryDedup
}

func (o Options) selfID(ch event.Channel) string {
	if v := strings.TrimSpace(o.ChannelSelfIDs[ch]); v != "" {
		return v
	}
	return o.SelfID
}

// NewManager 构造管理器。
func NewManager(deps Deps) (*Manager, error) {
	if deps.Events == nil || deps.Scenes == nil || deps.Attention == nil || deps.Sink == nil {
		return nil, errors.New("房间管理器缺少事件/场景/注意力/下游依赖")
	}
	projections := deps.Projections
	if projections == nil {
		var ok bool
		projections, ok = deps.Scenes.(scene.ProjectionStore)
		if !ok {
			return nil, errors.New("房间管理器缺少原子投影依赖")
		}
	}
	if deps.Clock == nil {
		deps.Clock = time.Now
	}
	if deps.Metrics == nil {
		deps.Metrics = obs.NewMetrics(0)
	}
	if deps.Logger == nil {
		deps.Logger = zap.NewNop()
	}
	if deps.Options.ActorQueue <= 0 {
		deps.Options.ActorQueue = 4096
	}
	if deps.Options.ActorLimit <= 0 {
		deps.Options.ActorLimit = 512
	}
	if deps.Options.ActorIdleTTL <= 0 {
		deps.Options.ActorIdleTTL = 30 * time.Minute
	}
	if deps.Options.AttentionMax <= 0 {
		deps.Options.AttentionMax = 8
	}
	if deps.Options.OverloadQueue <= 0 {
		deps.Options.OverloadQueue = 128
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		deps:              deps,
		projections:       projections,
		ctx:               ctx,
		cancel:            cancel,
		actors:            map[string]*actor{},
		errCh:             make(chan error, 16),
		closed:            make(chan struct{}),
		liveRoomProactive: deps.Options.LiveRoomProactive,
		nonDeliveryDedup:  newNonDeliveryDedup(maxNonDeliveryDedupEntries),
	}
	return m, nil
}

// LiveRoomProactive 返回直播主动接话开关当前状态（默认关闭）。
func (m *Manager) LiveRoomProactive() bool {
	if m == nil {
		return false
	}
	m.proactiveMu.RLock()
	defer m.proactiveMu.RUnlock()
	return m.liveRoomProactive
}

// LiveRoomProactiveState 返回直播主动接话开关状态及最近一次从关闭重新开启的防补发水位。
func (m *Manager) LiveRoomProactiveState() (bool, time.Time) {
	if m == nil {
		return false, time.Time{}
	}
	m.proactiveMu.RLock()
	defer m.proactiveMu.RUnlock()
	return m.liveRoomProactive, m.liveRoomProactiveSince
}

// SetLiveRoomProactive 动态切换直播主动接话开关，不影响点名回复与房间专用私信禁用；
// 从关闭切回开启时记录防补发水位，阻止关闭期间积压或旧排队主动接话被补发。
func (m *Manager) SetLiveRoomProactive(enabled bool) {
	if m == nil {
		return
	}
	m.proactiveMu.Lock()
	defer m.proactiveMu.Unlock()
	if enabled && !m.liveRoomProactive {
		m.liveRoomProactiveSince = m.deps.Clock().UTC()
	}
	m.liveRoomProactive = enabled
}

// Errors 返回 actor 致命错误。
func (m *Manager) Errors() <-chan error { return m.errCh }

// Ingest 幂等写入事件并分发给线程 actor。
func (m *Manager) Ingest(ctx context.Context, e event.Event) (event.AppendResult, error) {
	result, err := m.deps.Events.Append(ctx, e)
	if err != nil {
		return event.AppendResult{}, err
	}
	if !result.Inserted {
		m.deps.Metrics.IncDeduped()
	}
	if err := m.DispatchPersisted(ctx, result.Event); err != nil {
		return result, err
	}
	return result, nil
}

// DispatchPersisted 将已经持久化到事件日志的事件分发给对应线程 actor。
// 供调用方在完成事件落库与回复处理账本登记之后再暴露给场景与注意力评估。
func (m *Manager) DispatchPersisted(ctx context.Context, e event.Event) error {
	if e.Seq <= 0 {
		return errors.New("场景交接需要已持久化的事件序号")
	}
	m.deps.Metrics.IncEventsIn()
	a, err := m.acquireOrCreate(e.ThreadID, true) //nolint:contextcheck // actor 生命周期独立于单次请求 context
	if err != nil {
		return err
	}
	defer m.release(a)
	return m.enqueue(ctx, a, message{through: e.Seq})
}

func (m *Manager) enqueue(ctx context.Context, a *actor, msg message) error {
	a.pending.Add(1)
	select {
	case <-ctx.Done():
		a.pending.Add(-1)
		return ctx.Err()
	case <-m.closed:
		a.pending.Add(-1)
		return errors.New("房间管理器已关闭")
	case a.queue <- msg:
		return nil
	}
}

func (m *Manager) acquireOrCreate(threadID string, retain bool) (*actor, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case <-m.closed:
		return nil, errors.New("房间管理器已关闭")
	default:
	}
	a := m.actors[threadID]
	if a == nil && len(m.actors) >= m.deps.Options.ActorLimit {
		var oldest *actor
		for _, v := range m.actors {
			if v.refs != 0 || v.hasWork.Load() || v.processing.Load() || v.pending.Load() != 0 || len(v.queue) != 0 {
				continue
			}
			if oldest == nil || v.lastUsed.Before(oldest.lastUsed) || v.lastUsed.Equal(oldest.lastUsed) && v.threadID < oldest.threadID {
				oldest = v
			}
		}
		if oldest == nil {
			return nil, errors.New("房间 actor 已满且全部繁忙")
		}
		delete(m.actors, oldest.threadID)
		oldest.stop()
	}
	if a == nil {
		// 事件落库已注册线程，预热也只从仓储读取已注册线程。
		now := m.deps.Clock().UTC()
		a = &actor{
			manager: m, threadID: threadID, queue: make(chan message, m.deps.Options.ActorQueue),
			lastOpportunity: map[string]time.Time{}, lastRoomTopics: map[string]time.Time{},
			lastRoomObs: map[string]time.Time{}, lastUsed: now, stopCh: make(chan struct{}),
		}
		m.actors[threadID] = a
		m.actorWG.Go(a.run)
	}
	a.retainAfterWarm = a.retainAfterWarm || retain
	a.refs++
	a.lastUsed = m.deps.Clock().UTC()
	return a, nil
}

func (m *Manager) acquire(threadID string) *actor {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.actors[threadID]
	if a == nil {
		return nil
	}
	a.refs++
	a.lastUsed = m.deps.Clock().UTC()
	return a
}

func (m *Manager) release(a *actor) {
	if a == nil {
		return
	}
	m.mu.Lock()
	a.refs--
	a.lastUsed = m.deps.Clock().UTC()
	m.mu.Unlock()
}

func initialThread(e event.Event) scene.Thread {
	thread := scene.Thread{
		ID: e.ThreadID, Kind: scene.KindThread, Channel: e.Channel, Private: e.Private(),
		CreatedAt: e.ReceivedAt, UpdatedAt: e.ReceivedAt,
	}
	switch e.Channel {
	case event.ChannelLive:
		thread.Kind, thread.RoomID = scene.KindRoom, e.ThreadID
	case event.ChannelDM:
		thread.Kind, thread.PeerID = scene.KindDM, e.ActorID
	case event.ChannelQQ:
		thread.Kind = scene.KindQQ
		if e.Private() {
			thread.Kind, thread.PeerID = scene.KindDM, e.ActorID
		}
	}
	return thread
}

// Wait 等待某个线程此前入队事件全部应用到场景。
func (m *Manager) Wait(ctx context.Context, threadID string) error {
	a := m.acquire(threadID)
	if a == nil {
		return nil
	}
	defer m.release(a)
	done := make(chan error, 1)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.closed:
		return errors.New("房间管理器已关闭")
	case a.queue <- message{barrier: done}:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.closed:
		return errors.New("房间管理器已关闭")
	case err := <-done:
		return err
	}
}

// Snapshot 返回线程最近场景；未入队事件可能尚未应用。
func (m *Manager) Snapshot(ctx context.Context, threadID string) (scene.Scene, error) {
	a := m.acquire(threadID)
	if a != nil {
		defer m.release(a)
		return a.snapshot(false), nil
	}
	return m.deps.Scenes.Load(ctx, threadID)
}

// ActorCount 返回当前驻留的线程 actor 数量。
func (m *Manager) ActorCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.actors)
}

// TickResult 是一次注意力评估汇总。
type TickResult struct {
	Threads       int
	Opportunities int
	Examined      int
	Merged        int
	Deferred      int
	Dropped       int
	Busy          int
}

// Evaluate 对所有活跃线程做一次注意力评估。
func (m *Manager) Evaluate(ctx context.Context, now time.Time) (TickResult, error) {
	if now.IsZero() {
		now = m.deps.Clock().UTC()
	}
	m.sweepIdle(now)
	m.mu.Lock()
	start := m.autoReplySince
	actors := make([]*actor, 0, len(m.actors))
	for _, a := range m.actors {
		a.refs++
		actors = append(actors, a)
	}
	m.mu.Unlock()
	defer func() {
		// 定时扫描只持有引用，不能为不活跃线程续期。
		m.mu.Lock()
		for _, a := range actors {
			a.refs--
		}
		m.mu.Unlock()
	}()
	var out TickResult
	var stateChecked, liveOptionalPaused bool
	for _, a := range actors {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		default:
		}
		sc := a.snapshot(true)
		if sc.ThreadID == "" {
			continue
		}
		out.Threads++
		if m.deps.SilenceGateOwns != nil && m.deps.SilenceGateOwns(sc) {
			continue
		}
		allowReply := true
		var autoReplySince time.Time
		blockReason := ""
		if m.deps.ChannelGate != nil {
			allowReply, autoReplySince, blockReason = m.deps.ChannelGate(sc.Channel)
		}
		if sc.Channel != event.ChannelDM && start.After(autoReplySince) {
			autoReplySince = start
		}
		existing, err := m.deps.Attention.EventIDs(ctx, sc.ThreadID)
		if err != nil {
			return out, err
		}
		active, err := m.deps.Attention.OpenOpportunities(ctx, sc.ThreadID, 200)
		if err != nil {
			return out, err
		}
		a.hasWork.Store(len(active) > 0)
		if !allowReply {
			reason := blockReason
			if reason == "" {
				reason = "channel_mode_blocked"
			}
			recorded := false
			for _, op := range active {
				if op.Status == attention.StatusOpen || op.Status == attention.StatusRetryWait {
					if _, ok, err := m.deps.Attention.ClaimOpportunity(ctx, op.ID, now); err == nil && ok {
						_ = m.deps.Attention.MarkOpportunity(ctx, op.ID, attention.StatusExpired, reason)
						m.recordNonDelivery("room_gate", reason, sc.Channel, sc.ThreadID, op.ID, now)
						recorded = true
					}
				}
			}
			if !recorded {
				for _, mention := range scene.OpenMentionsFor(sc) {
					if _, handled := existing[mention.EventID]; handled {
						continue
					}
					m.recordNonDeliveryOnce("room_gate", reason, sc.Channel, sc.ThreadID, mention.EventID, now)
				}
			}
			continue
		}
		proactiveOn, proactiveSince := m.LiveRoomProactiveState()
		if sc.Channel == event.ChannelLive && !stateChecked && m.deps.State != nil {
			stateChecked = true
			state, err := m.deps.State.Load(ctx)
			if err != nil {
				m.deps.Logger.Warn("读取直播接话状态失败", zap.Error(err))
			} else {
				liveOptionalPaused = state.ProactiveRestReason() != ""
			}
		}
		for _, op := range active {
			for _, eventID := range op.EventIDs {
				existing[eventID] = struct{}{}
			}
			if op.Kind == attention.KindLiveRoom {
				if !proactiveOn {
					if op.Status == attention.StatusOpen || op.Status == attention.StatusRetryWait {
						if _, ok, err := m.deps.Attention.ClaimOpportunity(ctx, op.ID, now); err == nil && ok {
							_ = m.deps.Attention.MarkOpportunity(ctx, op.ID, attention.StatusExpired, "live_room_proactive_disabled")
							m.recordNonDelivery("room_queue", "live_room_proactive_disabled", sc.Channel, sc.ThreadID, op.ID, now)
						}
					}
					continue
				}
				if !proactiveSince.IsZero() && (op.CreatedAt.IsZero() || op.CreatedAt.Before(proactiveSince)) {
					if op.Status == attention.StatusOpen || op.Status == attention.StatusRetryWait {
						if _, ok, err := m.deps.Attention.ClaimOpportunity(ctx, op.ID, now); err == nil && ok {
							_ = m.deps.Attention.MarkOpportunity(ctx, op.ID, attention.StatusExpired, "live_room_proactive_backlog_before_enable")
							m.recordNonDelivery("room_queue", "live_room_proactive_backlog_before_enable", sc.Channel, sc.ThreadID, op.ID, now)
						}
					}
					continue
				}
			}
			if op.ExpiredAt(now) {
				if op.Status == attention.StatusOpen || op.Status == attention.StatusRetryWait {
					if _, ok, err := m.deps.Attention.ClaimOpportunity(ctx, op.ID, now); err == nil && ok {
						_ = m.deps.Attention.MarkOpportunity(ctx, op.ID, attention.StatusExpired, attention.ExpiredBeforeContext)
						m.recordNonDelivery("room_queue", attention.ExpiredBeforeContext, sc.Channel, sc.ThreadID, op.ID, now)
					}
				}
				continue
			}
			if liveOptionalPaused && op.OptionalLive() {
				if op.Status == attention.StatusOpen || op.Status == attention.StatusRetryWait {
					if _, ok, err := m.deps.Attention.ClaimOpportunity(ctx, op.ID, now); err == nil && ok {
						_ = m.deps.Attention.MarkOpportunity(ctx, op.ID, attention.StatusExpired, attention.LiveStateNeedsRest)
						m.recordNonDelivery("room_queue", attention.LiveStateNeedsRest, sc.Channel, sc.ThreadID, op.ID, now)
					}
				}
				continue
			}
			if !autoReplySince.IsZero() && opportunityPredates(op, autoReplySince) {
				if op.Status == attention.StatusOpen || op.Status == attention.StatusRetryWait {
					if _, ok, err := m.deps.Attention.ClaimOpportunity(ctx, op.ID, now); err == nil && ok {
						_ = m.deps.Attention.MarkOpportunity(ctx, op.ID, attention.StatusExpired, "channel_backlog_before_enable")
						m.recordNonDelivery("room_queue", "channel_backlog_before_enable", sc.Channel, sc.ThreadID, op.ID, now)
					}
				}
				continue
			}
			shouldSubmit := op.Status == attention.StatusOpen
			if op.Status == attention.StatusRetryWait {
				shouldSubmit = op.NextRetryAt == nil || !op.NextRetryAt.After(now)
			}
			if !shouldSubmit {
				continue
			}
			submitted, err := m.submitClaimed(ctx, op, sc, now)
			if err != nil {
				out.Busy++
				m.deps.Metrics.IncRetry()
				continue
			}
			if submitted {
				out.Opportunities++
			}
		}
		overloaded := len(a.queue) >= m.deps.Options.OverloadQueue
		proactiveRoom := sc.Channel == event.ChannelLive && proactiveOn && !liveOptionalPaused
		var visuals []perception.Observation
		var recentRoomTopics map[string]struct{}
		var recentRoomObs map[string]struct{}
		if proactiveRoom && !overloaded {
			if m.deps.Perception != nil {
				visuals, err = m.deps.Perception.PublicVisualObservations(ctx, perception.VisualQuery{
					ThreadID: sc.ThreadID, Since: now.Add(-attention.LiveEvidenceWindow), Until: now, Limit: 16,
				})
				if err != nil {
					m.deps.Logger.Warn("读取房间视觉证据失败", zap.String("thread_id", sc.ThreadID), zap.Error(err))
				}
			}
			recentRoomTopics, recentRoomObs = a.recentRoomEvidence(now, attention.LiveRoomTopicCooldown)
			recentRoomTopics, recentRoomObs = m.mergePersistedRoomEvidence(ctx, sc.ThreadID, active, now, attention.LiveRoomTopicCooldown, recentRoomTopics, recentRoomObs)
		}
		owners := m.deps.Options.OwnerIDs
		if lookup := m.deps.Options.OwnerIDsFor; lookup != nil {
			owners = lookup(sc.Channel)
		}
		result := attention.Evaluate(attention.Request{
			Scene: sc, Visuals: visuals, SelfID: m.deps.Options.selfID(sc.Channel), SelfNames: names(m.deps.Options.SelfName),
			LiveDirectOnly:         m.deps.Options.LiveDirectOnly,
			LiveRoomProactive:      proactiveRoom,
			LiveOptionalPaused:     liveOptionalPaused,
			AutoReplySince:         autoReplySince,
			ProactiveSince:         proactiveSince,
			RecentRoomTopics:       recentRoomTopics,
			RecentRoomObservations: recentRoomObs,
			OwnerIDs:               owners, Now: now, Max: m.deps.Options.AttentionMax,
			Overloaded: overloaded, ExistingEventIDs: existing,
			LastOpportunityAt: m.cooldowns(a, sc.Channel, now),
		})
		out.Examined += result.Examined
		out.Merged += result.Merged
		out.Deferred += result.Deferred
		out.Dropped += result.Dropped
		for _, skip := range result.Skips {
			m.recordNonDeliveryOnce("attention", skip.Reason, sc.Channel, sc.ThreadID, skip.EventID, now)
		}
		for _, op := range result.Opportunities {
			if err := m.deps.Attention.SaveOpportunity(ctx, op); err != nil {
				return out, err
			}
			a.hasWork.Store(true)
			claimed, ok, err := m.deps.Attention.ClaimOpportunity(ctx, op.ID, now)
			if err != nil {
				return out, err
			}
			if !ok {
				continue
			}
			op = claimed
			if err := m.submitOpportunity(ctx, op, sc, now); err != nil {
				out.Busy++
				m.deps.Metrics.IncRetry()
				continue
			}
			a.markOpportunity(op)
			out.Opportunities++
		}
		m.deps.Metrics.IncOpportunities(len(result.Opportunities))
		if result.Dropped > 0 {
			m.deps.Metrics.IncDropped(result.Dropped)
		}
	}
	return out, nil
}

func (m *Manager) submitClaimed(ctx context.Context, op attention.Opportunity, sc scene.Scene, now time.Time) (bool, error) {
	claimed, ok, err := m.deps.Attention.ClaimOpportunity(ctx, op.ID, now)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	if err := m.submitOpportunity(ctx, claimed, sc, now); err != nil {
		return false, err
	}
	return true, nil
}

func (m *Manager) submitOpportunity(ctx context.Context, op attention.Opportunity, sc scene.Scene, now time.Time) error {
	if err := m.deps.Sink.Submit(ctx, op, sc); err != nil {
		next := now.Add(retryBackoff(op.Attempts + 1))
		_, _ = m.deps.Attention.RetryOpportunity(context.WithoutCancel(ctx), op.ID, "worker_unavailable", next)
		m.recordNonDelivery("room_submit", "worker_unavailable", sc.Channel, sc.ThreadID, op.ID, now)
		return err
	}
	return nil
}

func (m *Manager) recordNonDelivery(stage, reason string, ch event.Channel, threadID, opportunityID string, at time.Time) {
	if m.deps.Metrics != nil {
		m.deps.Metrics.RecordNonDelivery(obs.NonDeliveryEvent{
			Stage:         stage,
			Reason:        reason,
			Channel:       string(ch),
			ThreadID:      threadID,
			OpportunityID: opportunityID,
			At:            at,
		})
	}
}

func (m *Manager) recordNonDeliveryOnce(stage, reason string, ch event.Channel, threadID, eventID string, at time.Time) {
	if m.nonDeliveryDedup != nil && !m.nonDeliveryDedup.markOnce(stage, reason, eventID) {
		return
	}
	m.recordNonDelivery(stage, reason, ch, threadID, "", at)
}

const maxNonDeliveryDedupEntries = 512

type nonDeliveryDedupKey struct {
	stage   string
	reason  string
	eventID string
}

type nonDeliveryDedup struct {
	mu    sync.Mutex
	seen  map[nonDeliveryDedupKey]struct{}
	order []nonDeliveryDedupKey
	head  int
	limit int
}

func newNonDeliveryDedup(limit int) *nonDeliveryDedup {
	if limit <= 0 {
		limit = maxNonDeliveryDedupEntries
	}
	return &nonDeliveryDedup{
		seen:  make(map[nonDeliveryDedupKey]struct{}, min(limit, 64)),
		order: make([]nonDeliveryDedupKey, 0, min(limit, 64)),
		limit: limit,
	}
}

func (d *nonDeliveryDedup) markOnce(stage, reason, eventID string) bool {
	if d == nil || eventID == "" {
		return true
	}
	key := nonDeliveryDedupKey{stage: stage, reason: reason, eventID: eventID}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, exists := d.seen[key]; exists {
		return false
	}
	if len(d.order) < d.limit {
		d.order = append(d.order, key)
	} else {
		evicted := d.order[d.head]
		delete(d.seen, evicted)
		d.order[d.head] = key
		d.head = (d.head + 1) % d.limit
	}
	d.seen[key] = struct{}{}
	return true
}

func retryBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := time.Second * time.Duration(1<<min(attempt-1, 6))
	if delay > 2*time.Minute {
		delay = 2 * time.Minute
	}
	return delay
}

func opportunityPredates(op attention.Opportunity, since time.Time) bool {
	if since.IsZero() {
		return false
	}
	if len(op.Triggers) == 0 {
		return op.CreatedAt.IsZero() || op.CreatedAt.Before(since)
	}
	for _, trigger := range op.Triggers {
		if !trigger.OccurredAt.IsZero() && !trigger.OccurredAt.Before(since) {
			return false
		}
	}
	return true
}

func (m *Manager) mergePersistedRoomEvidence(
	ctx context.Context,
	threadID string,
	active []attention.Opportunity,
	now time.Time,
	cooldown time.Duration,
	topics map[string]struct{},
	obs map[string]struct{},
) (map[string]struct{}, map[string]struct{}) {
	cutoff := now.Add(-cooldown)
	record := func(list []attention.Opportunity) {
		for _, op := range list {
			if op.ThreadID != threadID || op.Kind != attention.KindLiveRoom {
				continue
			}
			at := op.CreatedAt
			if at.IsZero() {
				at = op.UpdatedAt
			}
			if !at.IsZero() && at.Before(cutoff) {
				continue
			}
			if op.Topic != "" {
				if topics == nil {
					topics = map[string]struct{}{}
				}
				topics[op.Topic] = struct{}{}
			}
			if op.ObservationID != "" {
				if obs == nil {
					obs = map[string]struct{}{}
				}
				obs[op.ObservationID] = struct{}{}
			}
		}
	}
	record(active)
	for _, status := range []attention.Status{attention.StatusClaimed, attention.StatusCompleted, attention.StatusExpired} {
		if rows, err := m.deps.Attention.ListOpportunities(ctx, status, 50); err == nil {
			record(rows)
		}
	}
	return topics, obs
}

func names(value string) []string {
	if value == "" {
		return nil
	}
	return []string{value}
}

// Close 停止所有 actor。
func (m *Manager) Close() {
	m.closeOnce.Do(func() {
		m.cancel()
		close(m.closed)
		m.mu.RLock()
		actors := make([]*actor, 0, len(m.actors))
		for _, a := range m.actors {
			actors = append(actors, a)
		}
		m.mu.RUnlock()
		for _, a := range actors {
			a.stop()
		}
		m.actorWG.Wait()
	})
}

var _ event.Ingestor = (*Manager)(nil)
