package postgres

import (
	"context"
	"fmt"

	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"gorm.io/gorm"
)

// PendingProjectionThreads 使用已有的线程事件索引查找尚未提交的事件前缀。
func (s *SceneStore) PendingProjectionThreads(ctx context.Context, afterThreadID string, throughSeq int64, limit int) ([]scene.Thread, error) {
	return s.listThreads(ctx, `SELECT t.id,t.kind,t.channel,t.room_id,t.peer_id,t.title,t.private,t.created_at,t.updated_at
		FROM thread t LEFT JOIN room_scene s ON s.thread_id=t.id
		WHERE t.id > ? AND EXISTS (
			SELECT 1 FROM event_log e WHERE e.thread_id=t.id AND e.seq > COALESCE(s.last_seq,0) AND e.seq <= ?
		) ORDER BY t.id LIMIT ?`, afterThreadID, throughSeq, limit)
}

// CommitProjection 在场景版本校验通过后提交其全部投影，失败时整笔回滚。
func (s *SceneStore) CommitProjection(ctx context.Context, p scene.Projection) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scenes := &SceneStore{db: tx}
		if err := scenes.Save(ctx, p.Scene, p.ExpectedVersion); err != nil {
			return fmt.Errorf("提交场景：%w", err)
		}
		if p.ApplyState {
			if err := projectState(ctx, tx, p); err != nil {
				return fmt.Errorf("投影自我状态：%w", err)
			}
		}
		memories := &MemoryStore{db: tx}
		for _, fact := range p.Facts {
			if _, err := memories.upsertAt(ctx, fact, p.Event.ReceivedAt); err != nil {
				return fmt.Errorf("投影事实记忆：%w", err)
			}
		}
		if p.CountInteraction {
			if err := projectInteraction(tx, p); err != nil {
				return fmt.Errorf("投影关系互动：%w", err)
			}
		}
		return nil
	})
}

func projectState(ctx context.Context, tx *gorm.DB, p scene.Projection) error {
	// 跨线程共用一行状态，读取时加锁，保证每次转移从最新已提交状态开始。
	var current self.State
	if err := tx.Raw(`SELECT id,energy,mood,arousal,social_battery,engagement,stress,boredom,version,updated_at
		FROM self_state WHERE id='self' FOR UPDATE`).Scan(&current).Error; err != nil {
		return err
	}
	if current.ID == "" {
		return self.ErrNotFound
	}
	next := current.ApplyEvent(p.Event, p.Event.ReceivedAt, p.SelfID)
	if next.Version == current.Version {
		return nil
	}
	return (&SelfStore{db: tx}).SaveState(ctx, next, current.Version)
}

func projectInteraction(tx *gorm.DB, p scene.Projection) error {
	e := p.Event
	r := self.NormalizeRelationship(self.Relationship{ActorID: e.ActorID, DisplayName: e.ActorName})
	return tx.Exec(`INSERT INTO relationship(thread_id,actor_id,display_name,familiarity,interaction_count,last_interaction,updated_at)
		VALUES (?,?,?,0.01,1,?,?) ON CONFLICT (thread_id,actor_id) DO UPDATE SET
		display_name=CASE WHEN relationship.last_interaction IS NULL OR EXCLUDED.last_interaction>=relationship.last_interaction
			THEN EXCLUDED.display_name ELSE relationship.display_name END,
		familiarity=LEAST(1, GREATEST(0, relationship.familiarity+0.01)),
		interaction_count=relationship.interaction_count+1,
		last_interaction=GREATEST(relationship.last_interaction,EXCLUDED.last_interaction),
		updated_at=GREATEST(relationship.updated_at,EXCLUDED.updated_at)`,
		e.ThreadID, r.ActorID, r.DisplayName, e.OccurredAt, e.OccurredAt).Error
}

var _ scene.ProjectionStore = (*SceneStore)(nil)
