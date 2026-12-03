package room

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	event   *event.Event
	barrier chan error
}

type actor struct {
	manager *Manager
	thread  scene.Thread
	queue   chan message

	mu              sync.RWMutex
	scene           scene.Scene
	lastSeq         int64
	lastOpportunity map[string]time.Time
	lastRoomTopics  map[string]time.Time
	lastRoomObs     map[string]time.Time
	fatal           error
	refs            int
	lastUsed        time.Time
	processing      atomic.Bool
	pending         atomic.Int64
	stopCh          chan struct{}
	stopOnce        sync.Once
}

func (a *actor) run() {
	for {
		select {
		case <-a.manager.closed:
			return
		case <-a.stopCh:
			return
		case msg := <-a.queue:
			if msg.barrier != nil {
				msg.barrier <- a.fatal
				continue
			}
			if msg.event == nil {
				continue
			}
			a.processing.Store(true)
			if err := a.apply(*msg.event); err != nil {
				a.mu.Lock()
				a.fatal = err
				a.mu.Unlock()
				select {
				case a.manager.errCh <- err:
				default:
				}
			}
			a.pending.Add(-1)
			a.processing.Store(false)
		}
	}
}

func (a *actor) stop() {
	a.stopOnce.Do(func() { close(a.stopCh) })
}

func (a *actor) restore(snapshot scene.Scene) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.scene.ThreadID == "" {
		a.scene = scene.Clone(snapshot)
		a.lastSeq = snapshot.LastSeq
	}
	return a.lastSeq
}

func (a *actor) apply(e event.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e.Seq > 0 && e.Seq <= a.lastSeq {
		return nil
	}
	current := a.scene
	expected := current.Version
	if current.ThreadID == "" {
		loaded, err := a.manager.deps.Scenes.Load(context.Background(), a.thread.ID)
		switch {
		case err == nil:
			current = loaded
			expected = loaded.Version
			if loaded.LastSeq > a.lastSeq {
				a.lastSeq = loaded.LastSeq
			}
		case errors.Is(err, scene.ErrNotFound):
			current = scene.New(a.thread)
			expected = 0
		default:
			return err
		}
	}
	next := scene.Apply(current, e, a.manager.deps.Options.SelfID)
	if err := a.manager.deps.Scenes.Save(context.Background(), next, expected); err != nil {
		if errors.Is(err, scene.ErrVersionConflict) {
			loaded, loadErr := a.manager.deps.Scenes.Load(context.Background(), a.thread.ID)
			if loadErr != nil {
				return loadErr
			}
			if e.Seq > 0 && e.Seq <= loaded.LastSeq {
				a.scene = loaded
				a.lastSeq = loaded.LastSeq
				return nil
			}
			next = scene.Apply(loaded, e, a.manager.deps.Options.SelfID)
			if err := a.manager.deps.Scenes.Save(context.Background(), next, loaded.Version); err != nil {
				return err
			}
		} else {
			return err
		}
	}
	a.scene = next
	a.lastSeq = e.Seq
	if a.manager.deps.State != nil {
		if _, err := a.manager.deps.State.Apply(context.Background(), e, a.manager.deps.Options.SelfID); err != nil {
			return err
		}
	}
	if a.manager.deps.Memory != nil {
		if err := syncFactMemory(context.Background(), a.manager.deps.Memory, next, e); err != nil {
			return err
		}
	}
	if a.manager.deps.Self != nil {
		if err := syncRelationship(context.Background(), a.manager.deps.Self, e, a.manager.deps.Options.SelfID); err != nil {
			return err
		}
	}
	return nil
}

func syncRelationship(ctx context.Context, repo self.Repository, e event.Event, selfID string) error {
	if e.Kind != event.KindMessage || e.ActorID == "" || e.ActorID == selfID {
		return nil
	}
	rel, err := repo.GetRelationship(ctx, e.ThreadID, e.ActorID)
	if err != nil && !errors.Is(err, self.ErrNotFound) {
		return err
	}
	if errors.Is(err, self.ErrNotFound) {
		rel = self.Relationship{ThreadID: e.ThreadID, ActorID: e.ActorID}
	}
	rel.DisplayName = e.ActorName
	rel.InteractionCount++
	rel.Familiarity = clamp01(rel.Familiarity + 0.01)
	rel.LastInteraction = e.OccurredAt
	rel.UpdatedAt = e.OccurredAt
	return repo.SaveRelationship(ctx, self.NormalizeRelationship(rel))
}

func clamp01(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func syncFactMemory(ctx context.Context, repo memory.Repository, sceneState scene.Scene, e event.Event) error {
	for _, alias := range sceneState.Aliases {
		if alias.SourceEventID == e.ID && alias.Status == self.AliasActive {
			if err := upsertFact(ctx, repo, e, "alias-"+alias.SourceEventID, memory.KindAlias,
				alias.ThreadID, alias.OwnerID, "称呼授权："+alias.Alias, memory.StatusActive); err != nil {
				return err
			}
		}
		if alias.SupersededBy == e.ID && alias.Status == self.AliasRevoked {
			if err := upsertFact(ctx, repo, e, "alias-"+alias.SourceEventID, memory.KindAlias,
				alias.ThreadID, alias.OwnerID, "称呼授权："+alias.Alias, memory.StatusRevoked); err != nil {
				return err
			}
		}
	}
	for _, boundary := range sceneState.Boundaries {
		if boundary.SourceEventID != e.ID || boundary.Status != self.BoundaryActive {
			continue
		}
		if err := upsertFact(ctx, repo, e, "boundary-"+boundary.SourceEventID, memory.KindBoundary,
			boundary.ThreadID, boundary.OwnerID, "边界："+boundary.Text, memory.StatusActive); err != nil {
			return err
		}
	}
	for _, commitment := range sceneState.Commitments {
		if commitment.SourceEventID != e.ID {
			continue
		}
		if err := upsertFact(ctx, repo, e, "commitment-"+commitment.SourceEventID, memory.KindCommitment,
			commitment.ThreadID, commitment.RecipientID, "承诺："+commitment.Text, memory.StatusActive); err != nil {
			return err
		}
	}
	return nil
}

func upsertFact(ctx context.Context, repo memory.Repository, e event.Event, suffix string,
	kind memory.Kind, threadID, ownerID, content string, status memory.Status) error {
	scope := event.ScopeRoom
	if e.Private() {
		scope = event.ScopeUserPrivate
	}
	sum := sha256.Sum256([]byte(content))
	_, err := repo.Upsert(ctx, memory.Item{
		ID: "fact-" + suffix, Kind: kind, Scope: scope, OwnerID: ownerID, ThreadID: threadID,
		Content: content, ContentHash: hex.EncodeToString(sum[:]), Authority: memory.AuthoritySelfLedger,
		Importance: 0.95, Confidence: 1, Strength: 1, ValidFrom: e.OccurredAt,
		Status: status, SourceEventIDs: []string{e.ID}, CreatedAt: e.OccurredAt,
	})
	return err
}

func (a *actor) snapshot() scene.Scene {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.scene.ThreadID == "" {
		return scene.Scene{}
	}
	return scene.Clone(a.scene)
}

func (a *actor) lastOpportunitySnapshot() map[string]time.Time {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make(map[string]time.Time, len(a.lastOpportunity))
	for k, v := range a.lastOpportunity {
		out[k] = v
	}
	return out
}

func (a *actor) markOpportunity(op attention.Opportunity) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastOpportunity[op.AddresseeID] = op.CreatedAt
	if op.Kind == attention.KindLiveRoom {
		if a.lastRoomTopics == nil {
			a.lastRoomTopics = map[string]time.Time{}
		}
		if op.Topic != "" {
			a.lastRoomTopics[op.Topic] = op.CreatedAt
		}
		if a.lastRoomObs == nil {
			a.lastRoomObs = map[string]time.Time{}
		}
		if op.ObservationID != "" {
			a.lastRoomObs[op.ObservationID] = op.CreatedAt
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
			if !at.Before(cutoff) {
				topics[k] = struct{}{}
			}
		}
	}
	if len(a.lastRoomObs) > 0 {
		obs = make(map[string]struct{}, len(a.lastRoomObs))
		for k, at := range a.lastRoomObs {
			if !at.Before(cutoff) {
				obs[k] = struct{}{}
			}
		}
	}
	return topics, obs
}
