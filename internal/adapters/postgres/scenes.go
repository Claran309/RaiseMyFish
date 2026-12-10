package postgres

import (
	"context"
	"encoding/json"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/social"
	"gorm.io/gorm"
)

// SceneStore 实现 scene.Store。
type SceneStore struct{ db *gorm.DB }

// EnsureThread 注册/更新线程。
func (s *SceneStore) EnsureThread(ctx context.Context, t scene.Thread) error {
	return s.db.WithContext(ctx).Exec(`
		INSERT INTO thread(id,kind,channel,room_id,peer_id,title,private,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET
			kind=EXCLUDED.kind,
			channel=EXCLUDED.channel,
			room_id=CASE WHEN EXCLUDED.room_id <> '' THEN EXCLUDED.room_id ELSE thread.room_id END,
			peer_id=CASE WHEN EXCLUDED.peer_id <> '' THEN EXCLUDED.peer_id ELSE thread.peer_id END,
			title=CASE WHEN EXCLUDED.title <> '' THEN EXCLUDED.title ELSE thread.title END,
			private=EXCLUDED.private,
			updated_at=GREATEST(thread.updated_at, EXCLUDED.updated_at)
	`, t.ID, string(t.Kind), string(t.Channel), t.RoomID, t.PeerID, t.Title, t.Private,
		t.CreatedAt, t.UpdatedAt).Error
}

// Load 读取场景快照。
func (s *SceneStore) Load(ctx context.Context, threadID string) (scene.Scene, error) {
	var row struct {
		State []byte
	}
	if err := s.db.WithContext(ctx).Raw("SELECT state FROM room_scene WHERE thread_id=?", threadID).Scan(&row).Error; err != nil {
		return scene.Scene{}, err
	}
	if len(row.State) == 0 {
		return scene.Scene{}, scene.ErrNotFound
	}
	var out scene.Scene
	if err := json.Unmarshal(row.State, &out); err != nil {
		return scene.Scene{}, err
	}
	return out, nil
}

// Save 以乐观版本保存场景并同步结构化事实。
func (s *SceneStore) Save(ctx context.Context, next scene.Scene, expectedVersion int64) error {
	state, err := json.Marshal(next)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var result *gorm.DB
		if expectedVersion == 0 {
			result = tx.Exec(`
				INSERT INTO room_scene(thread_id,version,last_seq,as_of,state,updated_at)
				VALUES (?,?,?,?,?::jsonb,now())
				ON CONFLICT (thread_id) DO NOTHING
			`, next.ThreadID, next.Version, next.LastSeq, next.AsOf, string(state))
		} else {
			result = tx.Exec(`
				UPDATE room_scene SET version=?,last_seq=?,as_of=?,state=?::jsonb,updated_at=now()
				WHERE thread_id=? AND version=?
			`, next.Version, next.LastSeq, next.AsOf, string(state), next.ThreadID, expectedVersion)
		}
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return scene.ErrVersionConflict
		}
		if err := replaceParticipants(tx, next); err != nil {
			return err
		}
		if err := replaceAliases(tx, next.ThreadID, next.Aliases); err != nil {
			return err
		}
		if err := replaceBoundaries(tx, next.ThreadID, next.Boundaries); err != nil {
			return err
		}
		if err := replaceCommitments(tx, next.ThreadID, next.Commitments); err != nil {
			return err
		}
		if err := replaceSocial(tx, next.ThreadID, next.Social); err != nil {
			return err
		}
		return tx.Exec("UPDATE thread SET updated_at=GREATEST(updated_at,?) WHERE id=?", next.AsOf, next.ThreadID).Error
	})
}

func replaceParticipants(tx *gorm.DB, s scene.Scene) error {
	if err := tx.Exec("DELETE FROM participant WHERE thread_id=?", s.ThreadID).Error; err != nil {
		return err
	}
	for _, p := range s.Participants {
		if err := tx.Exec(`INSERT INTO participant(thread_id,actor_id,display_name,first_seen_at,last_seen_at,message_count)
			VALUES (?,?,?,?,?,?)`, s.ThreadID, p.ID, p.Name, p.FirstSeenAt, p.LastSeenAt, p.MessageCount).Error; err != nil {
			return err
		}
	}
	return nil
}

func replaceAliases(tx *gorm.DB, threadID string, aliases []self.AliasBinding) error {
	if err := tx.Exec("DELETE FROM alias_binding WHERE thread_id=?", threadID).Error; err != nil {
		return err
	}
	for _, a := range aliases {
		if a.Status == self.AliasActive {
			if err := tx.Exec(`UPDATE alias_binding SET status='revoked',revoked_at=?,
				superseded_by=? WHERE thread_id=? AND owner_id=? AND status='active' AND id<>?`,
				a.EffectiveAt, a.ID, a.ThreadID, a.OwnerID, a.ID).Error; err != nil {
				return err
			}
		}
		if err := tx.Exec(`INSERT INTO alias_binding(
			id,thread_id,owner_id,alias,scope,source,source_event_id,status,effective_at,expires_at,revoked_at,superseded_by
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET thread_id=EXCLUDED.thread_id,owner_id=EXCLUDED.owner_id,
			alias=EXCLUDED.alias,scope=EXCLUDED.scope,source=EXCLUDED.source,
			source_event_id=EXCLUDED.source_event_id,status=EXCLUDED.status,
			effective_at=EXCLUDED.effective_at,expires_at=EXCLUDED.expires_at,
			revoked_at=EXCLUDED.revoked_at,superseded_by=EXCLUDED.superseded_by`,
			a.ID, a.ThreadID, a.OwnerID, a.Alias, a.Scope, a.Source,
			a.SourceEventID, string(a.Status), a.EffectiveAt, a.ExpiresAt, a.RevokedAt, a.SupersededBy).Error; err != nil {
			return err
		}
	}
	return nil
}

func replaceBoundaries(tx *gorm.DB, threadID string, boundaries []self.Boundary) error {
	if err := tx.Exec("DELETE FROM boundary WHERE thread_id=?", threadID).Error; err != nil {
		return err
	}
	for _, b := range boundaries {
		if err := tx.Exec(`INSERT INTO boundary(id,thread_id,owner_id,kind,text,source_event_id,status,effective_at,revoked_at)
			VALUES (?,?,?,?,?,?,?,?,?)`, b.ID, b.ThreadID, b.OwnerID, b.Kind, b.Text,
			b.SourceEventID, string(b.Status), b.EffectiveAt, b.RevokedAt).Error; err != nil {
			return err
		}
	}
	return nil
}

func replaceCommitments(tx *gorm.DB, threadID string, commitments []self.Commitment) error {
	if err := tx.Exec("DELETE FROM commitment WHERE thread_id=?", threadID).Error; err != nil {
		return err
	}
	for _, c := range commitments {
		if err := tx.Exec(`INSERT INTO commitment(
			id,thread_id,owner_id,recipient_id,text,due_at,status,source_event_id,fulfilled_by_action,created_at,updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?)`, c.ID, c.ThreadID, c.OwnerID, c.RecipientID, c.Text,
			c.DueAt, string(c.Status), c.SourceEventID, c.FulfilledByAction, c.CreatedAt, c.UpdatedAt).Error; err != nil {
			return err
		}
	}
	return nil
}

func replaceSocial(tx *gorm.DB, threadID string, observations []social.Observation) error {
	if err := tx.Exec("DELETE FROM social_observation WHERE thread_id=?", threadID).Error; err != nil {
		return err
	}
	for _, o := range observations {
		if err := tx.Exec(`INSERT INTO social_observation(
			id,thread_id,topic,entity_id,entity_name,stance,summary,confidence,sample_count,
			window_start,window_end,source_event_ids
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, o.ID, o.ThreadID, o.Topic, o.EntityID, o.EntityName,
			o.Stance, o.Summary, o.Confidence, o.SampleCount, o.WindowStart, o.WindowEnd,
			stringArray(o.SourceEventIDs)).Error; err != nil {
			return err
		}
	}
	return nil
}

// ListThreads 返回最近线程。
func (s *SceneStore) ListThreads(ctx context.Context, limit int) ([]scene.Thread, error) {
	if limit <= 0 {
		limit = 1000
	}
	return s.listThreads(ctx, `SELECT id,kind,channel,room_id,peer_id,title,private,created_at,updated_at
		FROM thread ORDER BY updated_at DESC LIMIT ?`, limit)
}

func (s *SceneStore) listThreads(ctx context.Context, query string, args ...any) ([]scene.Thread, error) {
	var rows []struct {
		ID        string
		Kind      string
		Channel   string
		RoomID    string
		PeerID    string
		Title     string
		Private   bool
		CreatedAt time.Time
		UpdatedAt time.Time
	}
	if err := s.db.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]scene.Thread, 0, len(rows))
	for _, row := range rows {
		out = append(out, scene.Thread{
			ID: row.ID, Kind: scene.Kind(row.Kind), Channel: event.Channel(row.Channel),
			RoomID: row.RoomID, PeerID: row.PeerID, Title: row.Title, Private: row.Private,
			CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		})
	}
	return out, nil
}

// SocialStore 实现 social.Store。
type SocialStore struct{ db *gorm.DB }

// RecentObservations 返回最近社会观察。
func (s *SocialStore) RecentObservations(ctx context.Context, threadID string, since time.Time, limit int) ([]social.Observation, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows []struct {
		ID             string
		ThreadID       string
		Topic          string
		EntityID       string
		EntityName     string
		Stance         string
		Summary        string
		Confidence     float64
		SampleCount    int
		WindowStart    time.Time
		WindowEnd      time.Time
		SourceEventIDs stringArray
	}
	sql := `SELECT id,thread_id,topic,entity_id,entity_name,stance,summary,confidence,sample_count,
		window_start,window_end,source_event_ids FROM social_observation WHERE thread_id=?`
	args := []any{threadID}
	if !since.IsZero() {
		sql += " AND window_end >= ?"
		args = append(args, since)
	}
	sql += " ORDER BY window_end ASC LIMIT ?"
	args = append(args, limit)
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]social.Observation, 0, len(rows))
	for _, row := range rows {
		out = append(out, social.Observation{
			ID: row.ID, ThreadID: row.ThreadID, Topic: row.Topic, EntityID: row.EntityID,
			EntityName: row.EntityName, Stance: row.Stance, Summary: row.Summary,
			Confidence: row.Confidence, SampleCount: row.SampleCount,
			WindowStart: row.WindowStart, WindowEnd: row.WindowEnd,
			SourceEventIDs: []string(row.SourceEventIDs),
		})
	}
	return out, nil
}

// SaveObservations 按线程替换社会观察。
func (s *SocialStore) SaveObservations(ctx context.Context, observations []social.Observation) error {
	if len(observations) == 0 {
		return nil
	}
	threadID := observations[0].ThreadID
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return replaceSocial(tx, threadID, observations)
	})
}

var _ scene.Store = (*SceneStore)(nil)
var _ social.Store = (*SocialStore)(nil)
