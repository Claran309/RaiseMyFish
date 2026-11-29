package postgres

import (
	"context"
	"time"

	"RaiseMyFish/internal/core/memory"
)

// LoadMemoryExtractSeq 读取事件提炼游标。
func (s *MemoryStore) LoadMemoryExtractSeq(ctx context.Context, key string) (int64, error) {
	var seq int64
	if err := s.db.WithContext(ctx).Raw(`SELECT last_seq FROM memory_extract_cursor WHERE id=?`, key).Scan(&seq).Error; err != nil {
		return 0, err
	}
	return seq, nil
}

// SaveMemoryExtractSeq 推进提炼游标。
func (s *MemoryStore) SaveMemoryExtractSeq(ctx context.Context, key string, seq int64) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO memory_extract_cursor(id,last_seq,updated_at)
		VALUES (?,?,?) ON CONFLICT (id) DO UPDATE SET last_seq=EXCLUDED.last_seq,updated_at=EXCLUDED.updated_at`,
		key, seq, time.Now().UTC()).Error
}

// ListRecentByOwner 返回用户近期长期记忆，供写入预算与档案重建使用。
func (s *MemoryStore) ListRecentByOwner(ctx context.Context, ownerID string, since time.Time, limit int) ([]memory.Item, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var rows []memoryRow
	if err := s.db.WithContext(ctx).Raw(memorySelectSQL+` WHERE owner_id=? AND updated_at>=? AND status='active'
		ORDER BY updated_at DESC LIMIT ?`, ownerID, since, limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]memory.Item, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

var _ memory.ExtractionCursorStore = (*MemoryStore)(nil)
var _ memory.OwnerTimeline = (*MemoryStore)(nil)
