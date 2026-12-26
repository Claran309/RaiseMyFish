package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
)

var _ c.GrowthAuditStore = (*GrowthStore)(nil)

// LoadAuditSnapshotPair 在受控成长事务内原子读取指定分区的当前候选快照、直接父基线快照以及现役 L0 核心规则。
func (g *GrowthStore) LoadAuditSnapshotPair(ctx context.Context, ownerPersonID, consolidationScope string) (c.AuditSnapshotPair, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return c.AuditSnapshotPair{}, err
	}
	part := personaPartition{string(c.GrowthScopeSelf), ""}
	if c.IsPrivateDMScope(canonScope) {
		part = personaPartition{string(event.ScopeUserPrivate), canonOwner}
	}

	var pair c.AuditSnapshotPair
	pair.OwnerPersonID = canonOwner
	pair.ConsolidationScope = canonScope

	err = WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		var cand c.PersonaSnapshotRecord
		var candScope string
		if err := tx.Raw(`
			SELECT snapshot_id, COALESCE(parent_snapshot_id, ''), owner_person_id, scope,
			       rendered_static_block, content_sha256, is_current, created_at
			FROM persona_snapshots
			WHERE is_current AND `+personaPartitionSQL,
			part.scope, part.owner,
		).Row().Scan(
			&cand.SnapshotID, &cand.ParentSnapshotID, &cand.OwnerPersonID, &candScope,
			&cand.RenderedStaticBlock, &cand.ContentSHA256, &cand.IsCurrent, &cand.CreatedAt,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return c.ErrAuditNoCurrentSnapshot
			}
			return fmt.Errorf("查询当前候选快照失败: %w", err)
		}
		cand.Scope = event.Scope(candScope)
		cand.CreatedAt = cand.CreatedAt.UTC()
		if cand.ParentSnapshotID == "" {
			return c.ErrAuditNoParentSnapshot
		}

		var base c.PersonaSnapshotRecord
		var baseScope string
		if err := tx.Raw(`
			SELECT snapshot_id, COALESCE(parent_snapshot_id, ''), owner_person_id, scope,
			       rendered_static_block, content_sha256, is_current, created_at
			FROM persona_snapshots
			WHERE snapshot_id = ? AND NOT is_current AND `+personaPartitionSQL,
			cand.ParentSnapshotID, part.scope, part.owner,
		).Row().Scan(
			&base.SnapshotID, &base.ParentSnapshotID, &base.OwnerPersonID, &baseScope,
			&base.RenderedStaticBlock, &base.ContentSHA256, &base.IsCurrent, &base.CreatedAt,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return c.ErrAuditNoParentSnapshot
			}
			return fmt.Errorf("查询父基线快照失败: %w", err)
		}
		base.Scope = event.Scope(baseScope)
		base.CreatedAt = base.CreatedAt.UTC()

		var l0 []string
		if err := tx.Raw(`
			SELECT statement
			FROM persona_ledger
			WHERE layer = 'L0_CORE' AND status = 'active'
			  AND ((scope = 'self' AND owner_person_id = '' AND channel = '' AND thread_id = '')
			       OR (`+personaPartitionSQL+`))
			ORDER BY canonical_key ASC, id ASC`,
			part.scope, part.owner,
		).Scan(&l0).Error; err != nil {
			return fmt.Errorf("查询现役 L0_CORE 规则失败: %w", err)
		}

		pair.Baseline = base
		pair.Candidate = cand
		pair.L0CoreStatements = l0
		return nil
	})
	if err != nil {
		return c.AuditSnapshotPair{}, err
	}
	return pair, nil
}
