package inmem

import (
	"context"
	"fmt"
	"sort"

	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
)

// PendingProjectionThreads 返回指定上界内仍需回放的线程。
func (s *SceneStore) PendingProjectionThreads(ctx context.Context, afterThreadID string, throughSeq int64, limit int) ([]scene.Thread, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	pending := make(map[string]scene.Thread)
	for _, e := range s.db.events {
		if e.Seq > throughSeq {
			break
		}
		if e.ThreadID > afterThreadID && e.Seq > s.db.scenes[e.ThreadID].LastSeq {
			pending[e.ThreadID] = s.db.threads[e.ThreadID]
		}
	}
	out := make([]scene.Thread, 0, len(pending))
	for _, thread := range pending {
		out = append(out, thread)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out[:min(limit, len(out))], nil
}

// CommitProjection 在同一把锁内校验并发布事件的全部投影。
func (s *SceneStore) CommitProjection(ctx context.Context, p scene.Projection) error {
	e := p.Event
	facts := make([]memory.Item, 0, len(p.Facts))
	for _, fact := range p.Facts {
		item, err := fact.Normalize(e.ReceivedAt)
		if err != nil {
			return fmt.Errorf("校验事实记忆：%w", err)
		}
		facts = append(facts, item)
	}

	db := s.db
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.saveLocked(p.Scene, p.ExpectedVersion); err != nil {
		return err
	}
	if p.ApplyState {
		current := db.state
		if !db.stateSet {
			current = self.DefaultState(e.ReceivedAt)
		}
		if next := current.ApplyEvent(e, e.ReceivedAt, p.SelfID); next.Version != current.Version {
			db.state = self.NormalizeState(next)
			db.stateSet = true
		}
	}
	for _, fact := range facts {
		if current, ok := db.memories[fact.ID]; ok {
			fact.CreatedAt = current.CreatedAt
			fact.AccessCount = current.AccessCount
			fact.LastAccessedAt = current.LastAccessedAt
			if current.ContentHash == fact.ContentHash {
				fact.Embedding = current.Embedding
				fact.EmbeddingModel = current.EmbeddingModel
			}
		}
		db.memories[fact.ID] = fact
	}
	if p.CountInteraction {
		key := relationshipKey(e.ThreadID, e.ActorID)
		rel := db.relationships[key]
		rel.ThreadID, rel.ActorID = e.ThreadID, e.ActorID
		rel.InteractionCount++
		rel.Familiarity = min(1, rel.Familiarity+0.01)
		if !e.OccurredAt.Before(rel.LastInteraction) {
			rel.DisplayName = e.ActorName
			rel.LastInteraction = e.OccurredAt
		}
		if e.OccurredAt.After(rel.UpdatedAt) {
			rel.UpdatedAt = e.OccurredAt
		}
		db.relationships[key] = self.NormalizeRelationship(rel)
	}
	return nil
}

var _ scene.ProjectionStore = (*SceneStore)(nil)
