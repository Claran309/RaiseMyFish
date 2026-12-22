package postgres

import (
	"context"
	"database/sql"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
)

var _ c.WatermarkStore = (*ShadowStore)(nil)

func (s *ShadowStore) Watermark(ctx context.Context) (c.WatermarkState, error) {
	var state c.WatermarkState
	err := s.db.WithContext(ctx).Raw("SELECT fast_seq,safe_seq FROM cog_shadow_watermark").Scan(&state).Error
	return state, err
}

func (s *ShadowStore) AdvanceFastSeq(ctx context.Context, n int64) error {
	return s.write(ctx, func(tx *gorm.DB) error {
		return shadowCAS(tx.Exec(`INSERT INTO cog_shadow_watermark(fast_seq) VALUES (?)
 ON CONFLICT(singleton) DO UPDATE SET fast_seq=excluded.fast_seq
 WHERE cog_shadow_watermark.fast_seq<=excluded.fast_seq`, n))
	})
}

// AdvanceSafeSeq 只检查边界，调用方负责独立的安全证明。
func (s *ShadowStore) AdvanceSafeSeq(ctx context.Context, n int64) error {
	return s.write(ctx, func(tx *gorm.DB) error {
		if err := tx.Exec("INSERT INTO cog_shadow_watermark DEFAULT VALUES ON CONFLICT DO NOTHING").Error; err != nil {
			return err
		}
		return shadowCAS(tx.Exec("UPDATE cog_shadow_watermark SET safe_seq=? WHERE safe_seq<=? AND fast_seq>=?", n, n, n))
	})
}

// Gaps 只见当前已提交记录。未提交事务与永久序号空洞都不可见，空结果不能证明安全。
func (s *ShadowStore) Gaps(ctx context.Context) ([]c.Gap, error) {
	var gaps []c.Gap
	err := s.withSystemTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT e.id AS source_event_id,e.seq AS source_seq
 FROM event_log e CROSS JOIN cog_shadow_watermark w
 WHERE e.seq>w.safe_seq AND e.seq<=w.fast_seq
 AND NOT EXISTS(SELECT 1 FROM event_metadata m WHERE m.event_id=e.id AND m.domain<>'conversation')
 AND NOT EXISTS(SELECT 1 FROM cog_experience x WHERE x.source_event_id=e.id AND x.source_seq=e.seq)
 AND NOT EXISTS(SELECT 1 FROM cog_redaction_tombstone t WHERE t.source_event_id=e.id)
 ORDER BY e.seq`).Scan(&gaps).Error
	})
	return gaps, err
}
