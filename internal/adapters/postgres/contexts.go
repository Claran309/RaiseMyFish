package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"gorm.io/gorm"
)

// ContextStore 实现 context.Store。
type ContextStore struct{ db *gorm.DB }

// SaveSnapshot 保存快照与 manifest。
func (s *ContextStore) SaveSnapshot(ctx context.Context, snapshot corecontext.Snapshot) error {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	manifest, err := json.Marshal(snapshot.Manifest)
	if err != nil {
		return err
	}
	result := s.db.WithContext(ctx).Exec(`INSERT INTO context_snapshot(
		id,thread_id,event_seq,scene_version,snapshot,manifest,rendered,created_at
	) VALUES (?,?,?,?,?::jsonb,?::jsonb,?,?)
	ON CONFLICT (id) DO NOTHING`, snapshot.ID, snapshot.ThreadID, snapshot.EventSeq,
		snapshot.SceneVersion, string(raw), string(manifest), snapshot.Rendered, snapshot.CreatedAt)
	if result.Error != nil {
		return fmt.Errorf("写入上下文快照：%w", result.Error)
	}
	if result.RowsAffected == 0 {
		return corecontext.ErrSnapshotExists
	}
	return nil
}

// GetSnapshot 返回快照。
func (s *ContextStore) GetSnapshot(ctx context.Context, id string) (corecontext.Snapshot, error) {
	var row struct {
		Snapshot []byte
	}
	if err := s.db.WithContext(ctx).Raw("SELECT snapshot FROM context_snapshot WHERE id=?", id).Scan(&row).Error; err != nil {
		return corecontext.Snapshot{}, err
	}
	if len(row.Snapshot) == 0 {
		return corecontext.Snapshot{}, corecontext.ErrNotFound
	}
	var snapshot corecontext.Snapshot
	if err := json.Unmarshal(row.Snapshot, &snapshot); err != nil {
		return corecontext.Snapshot{}, err
	}
	return snapshot, nil
}

// ListSnapshots 返回线程最近快照。
func (s *ContextStore) ListSnapshots(ctx context.Context, threadID string, limit int) ([]corecontext.Snapshot, error) {
	if limit <= 0 {
		limit = 20
	}
	var rows []struct {
		Snapshot  []byte
		CreatedAt time.Time
	}
	sql := "SELECT snapshot,created_at FROM context_snapshot"
	args := []any{}
	if threadID != "" {
		sql += " WHERE thread_id=?"
		args = append(args, threadID)
	}
	sql += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]corecontext.Snapshot, 0, len(rows))
	for _, row := range rows {
		var snapshot corecontext.Snapshot
		if err := json.Unmarshal(row.Snapshot, &snapshot); err != nil {
			return nil, err
		}
		out = append(out, snapshot)
	}
	return out, nil
}

var _ corecontext.Store = (*ContextStore)(nil)
