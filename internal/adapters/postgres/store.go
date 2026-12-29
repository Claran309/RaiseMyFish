package postgres

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// CleanupBatch 各表独立提交。返回最大删除行数，供调用方判断是否继续。
func (s *Store) CleanupBatch(ctx context.Context, snapshot, gate, attempt time.Time, limit int) (int, error) {
	limit = min(500, max(0, limit))
	db := s.DB.WithContext(ctx)
	snap := db.Exec(`DELETE FROM context_snapshot WHERE id IN (
 SELECT id FROM context_snapshot WHERE created_at < ? ORDER BY created_at,id LIMIT ? FOR UPDATE SKIP LOCKED)`, snapshot, limit)
	if snap.Error != nil {
		return 0, snap.Error
	}
	var logs int64
	err := NewShadowStore(s.DB).withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		r := tx.Exec(`DELETE FROM gate_decision_log WHERE id IN (
 SELECT id FROM gate_decision_log WHERE created_at < ? ORDER BY created_at,id LIMIT ? FOR UPDATE SKIP LOCKED)`, gate, limit)
		logs = r.RowsAffected
		return r.Error
	})
	if err != nil {
		return 0, err
	}
	// 锁住候选尝试和关联动作，跳过正在更新的账本。未知、重试、无主及未完成尝试均保留。
	tries := db.Exec(`DELETE FROM delivery_attempt WHERE id IN (
 SELECT d.id FROM delivery_attempt d JOIN action a ON a.id=d.action_id
 WHERE d.finished_at < ? AND d.started_at < ?
 AND a.status IN ('acked','dead','rejected')
 AND greatest(a.created_at,a.updated_at,a.committed_at,a.sent_at,a.acked_at,a.next_retry_at) < ?
 ORDER BY d.finished_at,d.id LIMIT ? FOR UPDATE OF d,a SKIP LOCKED)`, attempt, attempt, attempt, limit)
	return int(max(snap.RowsAffected, logs, tries.RowsAffected)), tries.Error
}
