package room

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
)

type message struct {
	through  int64
	pageSize int
	barrier  chan error
	recovery chan recoveryResult
}

type recoveryResult struct {
	count int
	err   error
}

var errProjectionDeferred = errors.New("事件投影等待前置条件")

type actor struct {
	manager  *Manager
	threadID string
	queue    chan message

	mu              sync.RWMutex
	scene           scene.Scene
	lastOpportunity map[string]time.Time
	lastRoomTopics  map[string]time.Time
	lastRoomObs     map[string]time.Time
	refs            int
	retainAfterWarm bool // 由 Manager.mu 保护，在线或活跃预热获取后保留至常规空闲回收。
	lastUsed        time.Time
	hasWork         atomic.Bool // 含等待重试或正在处理的回复机会。
	processing      atomic.Bool
	replaying       atomic.Int32
	pending         atomic.Int64
	stopCh          chan struct{}
	stopOnce        sync.Once
}

func (a *actor) run() {
	var target int64
	var lastErr error
	for {
		select {
		case <-a.manager.closed:
			return
		case <-a.stopCh:
			return
		case msg := <-a.queue:
			if msg.barrier != nil {
				msg.barrier <- lastErr
				continue
			}
			a.processing.Store(true)
			through := msg.through
			if msg.recovery == nil {
				target = max(target, through)
				through = target
			}
			count, err := a.catchUp(a.manager.ctx, through, msg.pageSize)
			if msg.recovery == nil || a.scene.LastSeq >= target {
				lastErr = err
			}
			a.pending.Add(-1)
			a.processing.Store(false)
			if msg.recovery != nil {
				msg.recovery <- recoveryResult{count: count, err: err}
			} else if err != nil && !errors.Is(err, errProjectionDeferred) {
				select {
				case a.manager.errCh <- err:
				default:
				}
			}
		}
	}
}

func (a *actor) stop() {
	a.stopOnce.Do(func() { close(a.stopCh) })
}

// catchUp 按持久化顺序补齐线程前缀。通知只提供上界，避免倒序交接越过未处理事件。
func (a *actor) catchUp(ctx context.Context, target int64, pageSize int) (int, error) {
	if pageSize <= 0 {
		pageSize = 500
	}
	if a.scene.ThreadID == "" {
		if err := a.reload(ctx); err != nil {
			return 0, err
		}
	}
	count := 0
	for a.scene.LastSeq < target {
		readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		events, err := a.manager.deps.Events.List(readCtx, event.Query{
			ThreadIDs: []string{a.threadID}, AfterSeq: a.scene.LastSeq, ThroughSeq: target, Limit: pageSize,
		})
		cancel()
		if err != nil {
			return count, fmt.Errorf("读取待投影事件：%w", err)
		}
		for _, e := range events {
			if e.Seq <= a.scene.LastSeq {
				continue
			}
			if err := a.apply(ctx, e); err != nil {
				return count, err
			}
			count++
		}
		if len(events) < pageSize {
			break
		}
	}
	return count, nil
}

func (a *actor) reload(ctx context.Context) error {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	current, err := a.manager.deps.Scenes.Load(readCtx, a.threadID)
	if errors.Is(err, scene.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("加载场景：%w", err)
	}
	a.publish(current)
	return nil
}

func (a *actor) publish(s scene.Scene) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.scene = s
}

func (a *actor) apply(parent context.Context, e event.Event) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	deps := a.manager.deps
	sceneEvent := e
	if deps.PrepareProjection != nil {
		prepared, ready, err := deps.PrepareProjection(ctx, e)
		if err != nil {
			return err
		}
		if !ready {
			return errProjectionDeferred
		}
		sceneEvent = prepared
	}
	for {
		if e.Seq <= a.scene.LastSeq {
			return nil
		}
		current := a.scene
		expected := current.Version
		if current.ThreadID == "" {
			current = scene.New(initialThread(e))
		}
		selfID := deps.Options.selfID(e.Channel)
		next := scene.Apply(current, sceneEvent, selfID)
		p := scene.Projection{
			Scene: next, ExpectedVersion: expected, Event: e, SelfID: selfID,
			ApplyState:       deps.State != nil,
			CountInteraction: deps.Self != nil && e.Kind == event.KindMessage && e.ActorID != "" && e.ActorID != selfID,
		}
		if deps.Memory != nil {
			p.Facts = factMemories(next, e)
		}
		err := a.manager.projections.CommitProjection(ctx, p)
		if errors.Is(err, scene.ErrVersionConflict) {
			if err := a.reload(ctx); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("提交事件投影：%w", err)
		}
		a.publish(next)
		return nil
	}
}

func factMemories(sceneState scene.Scene, e event.Event) []memory.Item {
	var facts []memory.Item
	for _, alias := range sceneState.Aliases {
		if alias.SourceEventID == e.ID && alias.Status == self.AliasActive {
			facts = append(facts, factMemory(e, "alias-"+alias.SourceEventID, memory.KindAlias,
				alias.ThreadID, alias.OwnerID, "称呼授权："+alias.Alias, memory.StatusActive))
		}
		if alias.SupersededBy == e.ID && alias.Status == self.AliasRevoked {
			facts = append(facts, factMemory(e, "alias-"+alias.SourceEventID, memory.KindAlias,
				alias.ThreadID, alias.OwnerID, "称呼授权："+alias.Alias, memory.StatusRevoked))
		}
	}
	for _, boundary := range sceneState.Boundaries {
		if boundary.SourceEventID != e.ID || boundary.Status != self.BoundaryActive {
			continue
		}
		facts = append(facts, factMemory(e, "boundary-"+boundary.SourceEventID, memory.KindBoundary,
			boundary.ThreadID, boundary.OwnerID, "边界："+boundary.Text, memory.StatusActive))
	}
	for _, commitment := range sceneState.Commitments {
		if commitment.SourceEventID != e.ID {
			continue
		}
		facts = append(facts, factMemory(e, "commitment-"+commitment.SourceEventID, memory.KindCommitment,
			commitment.ThreadID, commitment.RecipientID, "承诺："+commitment.Text, memory.StatusActive))
	}
	return facts
}

func factMemory(e event.Event, suffix string,
	kind memory.Kind, threadID, ownerID, content string, status memory.Status) memory.Item {
	scope := event.ScopeRoom
	if e.Private() {
		scope = event.ScopeUserPrivate
	}
	sum := sha256.Sum256([]byte(content))
	return memory.Item{
		ID: "fact-" + suffix, Kind: kind, Scope: scope, OwnerID: ownerID, ThreadID: threadID,
		Content: content, ContentHash: hex.EncodeToString(sum[:]), Authority: memory.AuthoritySelfLedger,
		Importance: 0.95, Confidence: 1, Strength: 1, ValidFrom: e.OccurredAt,
		Status: status, SourceEventIDs: []string{e.ID}, CreatedAt: e.OccurredAt,
	}
}

func (a *actor) snapshot(forAttention bool) scene.Scene {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.scene.ThreadID == "" || (forAttention && a.replaying.Load() != 0) {
		return scene.Scene{}
	}
	return scene.Clone(a.scene)
}

func (a *actor) lastOpportunitySnapshot(now time.Time) map[string]time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, entries := range []map[string]time.Time{a.lastRoomTopics, a.lastRoomObs} {
		for key, at := range entries {
			if now.Sub(at) >= attention.LiveRoomTopicCooldown {
				delete(entries, key)
			}
		}
	}
	out := make(map[string]time.Time, len(a.lastOpportunity))
	for k, v := range a.lastOpportunity {
		if now.Sub(v) >= actorCooldown {
			delete(a.lastOpportunity, k)
			continue
		}
		out[k] = v
	}
	return out
}

func (a *actor) markOpportunity(op attention.Opportunity) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rememberAt(a.lastOpportunity, op.AddresseeID, op.CreatedAt, actorCooldown)
	if op.Kind == attention.KindLiveRoom {
		if a.lastRoomTopics == nil {
			a.lastRoomTopics = map[string]time.Time{}
		}
		if op.Topic != "" {
			rememberAt(a.lastRoomTopics, op.Topic, op.CreatedAt, attention.LiveRoomTopicCooldown)
		}
		if a.lastRoomObs == nil {
			a.lastRoomObs = map[string]time.Time{}
		}
		if op.ObservationID != "" {
			rememberAt(a.lastRoomObs, op.ObservationID, op.CreatedAt, attention.LiveRoomTopicCooldown)
		}
	}
}

func (a *actor) recentRoomEvidence(now time.Time, cooldown time.Duration) (topics map[string]struct{}, obs map[string]struct{}) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	cutoff := now.Add(-cooldown)
	if len(a.lastRoomTopics) > 0 {
		topics = make(map[string]struct{}, len(a.lastRoomTopics))
		for k, at := range a.lastRoomTopics {
			if at.After(cutoff) {
				topics[k] = struct{}{}
			}
		}
	}
	if len(a.lastRoomObs) > 0 {
		obs = make(map[string]struct{}, len(a.lastRoomObs))
		for k, at := range a.lastRoomObs {
			if at.After(cutoff) {
				obs[k] = struct{}{}
			}
		}
	}
	return topics, obs
}

// 调用方持有 actor 写锁。同一时刻按键排序，回放旧机会不能覆盖新冷却。
func rememberAt(entries map[string]time.Time, key string, at time.Time, ttl time.Duration) {
	var oldest string
	for k, v := range entries {
		if at.Sub(v) >= ttl {
			delete(entries, k)
			continue
		}
		if oldest == "" || v.Before(entries[oldest]) || v.Equal(entries[oldest]) && k < oldest {
			oldest = k
		}
	}
	if key == "" || !at.After(entries[key]) {
		return
	}
	if _, ok := entries[key]; !ok && len(entries) >= 1024 {
		if at.Before(entries[oldest]) {
			return
		}
		delete(entries, oldest)
	}
	entries[key] = at
}
