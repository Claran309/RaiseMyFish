package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

var _ corecontext.GrowthPromptSource = (*GrowthStore)(nil)

// ReadGrowthPromptState 从真实 PG17 表读取 4-Zone Prompt Cache 所需的：
// 1. 当前全局静态人格快照（persona_snapshots，仅 scope='self' 且 owner/channel/thread 全空）；
// 2. 当前全局活跃 L5_STATE 瞬时状态（persona_ledger，仅 scope IN ('self','public') 且 owner/channel/thread 全空）；
// 3. 经 companion_app + FORCE RLS + 身份绑定表复核的受众作用域、绑定版本、私聊授权状态、可见 L3_RELATION 与私密快照版本。
// 全部查询均为 ReadOnly 事务且仅使用事务局部 set_config(..., true)，确保单连接池复用零残留与零隐私串读。
func (g *GrowthStore) ReadGrowthPromptState(ctx context.Context, query corecontext.GrowthPromptQuery) (corecontext.GrowthPromptState, error) {
	if g == nil || g.db == nil {
		return corecontext.GrowthPromptState{}, errors.New("数据库未初始化")
	}
	var state corecontext.GrowthPromptState
	simNow := SimNowFromContext(ctx)

	// 事务 1：只读读取全局不可变静态人格快照（Zone 1）与全局 L5_STATE（Zone 4），绝不读取任何 user_private 行。
	if err := WithSystemTxOptions(ctx, g.db, ScopedTxOptions{
		SimNow: simNow,
		TxOpts: &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true},
	}, func(tx *gorm.DB) error {
		var snap corecontext.GrowthStaticSnapshot
		scanErr := tx.Raw(`
			SELECT snapshot_id, content_sha256, rendered_static_block, created_at
			FROM persona_snapshots
			WHERE is_current = true
			  AND scope = 'self'
			  AND owner_person_id = ''
			  AND channel = ''
			  AND thread_id = ''
			LIMIT 1`,
		).Row().Scan(&snap.SnapshotID, &snap.ContentSHA256, &snap.RenderedStaticBlock, &snap.CreatedAt)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return fmt.Errorf("读取当前静态人格快照失败：%w", scanErr)
		}
		if scanErr == nil {
			snap.CreatedAt = snap.CreatedAt.UTC()
			state.StaticSnapshot = snap
		}

		rows, qErr := tx.Raw(`
			SELECT id, canonical_key, statement, stance, confidence, updated_at
			FROM persona_ledger
			WHERE layer = 'L5_STATE'
			  AND status = 'active'
			  AND scope IN ('self', 'public')
			  AND owner_person_id = ''
			  AND channel = ''
			  AND thread_id = ''
			ORDER BY updated_at DESC, canonical_key ASC, id ASC
			LIMIT 8`,
		).Rows()
		if qErr != nil {
			return fmt.Errorf("读取当前 L5_STATE 失败：%w", qErr)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var item corecontext.GrowthL5StateItem
			if err := rows.Scan(&item.ID, &item.CanonicalKey, &item.Statement, &item.Stance, &item.Confidence, &item.UpdatedAt); err != nil {
				return fmt.Errorf("扫描 L5_STATE 失败：%w", err)
			}
			item.UpdatedAt = item.UpdatedAt.UTC()
			state.L5States = append(state.L5States, item)
		}
		return rows.Err()
	}); err != nil {
		return corecontext.GrowthPromptState{}, err
	}

	// 事务 2：切换至非特权角色 companion_app，复核受众身份绑定与私聊授权并在 FORCE RLS 下读取 L3_RELATION 与作用域版本指纹。
	actorID := strings.TrimSpace(query.ActorID)
	threadID := strings.TrimSpace(query.ThreadID)
	err := g.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return fmt.Errorf("切换非特权角色 companion_app 失败：%w", err)
		}

		var identPersonID string
		var bindingVersion int64
		var allowPrivate bool
		if query.Channel.Valid() && actorID != "" {
			scanErr := tx.Raw(`
				SELECT person_id, version, allow_private_channel
				FROM person_channel_identity
				WHERE channel = ? AND external_user_id = ?`,
				string(query.Channel), actorID,
			).Row().Scan(&identPersonID, &bindingVersion, &allowPrivate)
			if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
				return fmt.Errorf("查询受众身份绑定失败：%w", scanErr)
			}
		}

		aud := p.Audience{
			Account: p.Account{
				Channel:        query.Channel,
				ExternalUserID: actorID,
			},
			PersonID:            strings.TrimSpace(identPersonID),
			ThreadID:            threadID,
			IsPrivate:           query.Private,
			AllowPrivateChannel: allowPrivate,
		}
		sc, err := resolveScopedContext(tx, aud)
		if err != nil {
			return err
		}
		if err := applyScopedContext(tx, sc, simNow, ""); err != nil {
			return fmt.Errorf("设置受众 RLS 上下文失败：%w", err)
		}

		rows, err := tx.Raw(`
			SELECT pl.id, pl.scope, pl.canonical_key, pl.target_person_id, pl.statement,
			       pl.stance, pl.confidence, pl.version, pl.updated_at
			FROM persona_ledger pl
			WHERE pl.layer = 'L3_RELATION'
			  AND pl.status = 'active'
			  AND (
			      (pl.scope = 'user_private' AND ? <> '' AND pl.owner_person_id = ?
			          AND (pl.target_person_id = '' OR pl.target_person_id = ?))
			      OR (pl.scope = 'room' AND pl.channel = ? AND pl.thread_id = ?
			          AND (pl.target_person_id = '' OR (? <> '' AND pl.target_person_id = ?)))
			      OR (pl.scope = 'public'
			          AND (pl.target_person_id = '' OR (? <> '' AND pl.target_person_id = ?)))
			      OR (pl.scope = 'self' AND pl.owner_person_id = ''
			          AND (pl.target_person_id = '' OR (? <> '' AND pl.target_person_id = ?)))
			  )
			  AND NOT EXISTS (
			      SELECT 1 FROM persona_tombstones pt
			      WHERE pt.scope = pl.scope
			        AND pt.owner_person_id = pl.owner_person_id
			        AND pt.channel = pl.channel
			        AND pt.thread_id = pl.thread_id
			        AND pt.layer = 'L3_RELATION'
			        AND pt.canonical_key = pl.canonical_key
			        AND pt.target_person_id = pl.target_person_id
			  )
			  AND (
			      pl.scope <> 'user_private'
			      OR cardinality(pl.evidence_episode_ids) = 0
			      OR NOT EXISTS (
			          SELECT 1 FROM unnest(pl.evidence_episode_ids) AS src(eid)
			          WHERE NOT EXISTS (
			              SELECT 1 FROM cog_experience e
			              JOIN person_channel_identity i
			                ON i.channel = e.original_channel
			               AND i.external_user_id = e.external_user_id
			              WHERE e.id = src.eid
			                AND e.status = 'active'
			                AND e.scope = 'user_private'
			                AND e.owner_person_id = pl.owner_person_id
			                AND i.person_id = e.person_id
			                AND i.version = e.binding_version
			                AND i.allow_private_channel
			          )
			      )
			  )
			ORDER BY CASE pl.scope WHEN 'user_private' THEN 0 WHEN 'room' THEN 1 WHEN 'self' THEN 2 ELSE 3 END ASC,
			         pl.canonical_key ASC, pl.id ASC
			LIMIT 16`,
			sc.PersonID, sc.PersonID, sc.PersonID,
			string(sc.Channel), sc.ThreadID, sc.PersonID, sc.PersonID,
			sc.PersonID, sc.PersonID,
			sc.PersonID, sc.PersonID,
		).Rows()
		if err != nil {
			return fmt.Errorf("查询受众可见 L3_RELATION 失败：%w", err)
		}
		defer func() { _ = rows.Close() }()

		hasher := sha256.New()
		for rows.Next() {
			var rel corecontext.GrowthRelationItem
			var scopeStr string
			var updatedAt time.Time
			if err := rows.Scan(
				&rel.ID, &scopeStr, &rel.CanonicalKey, &rel.TargetPersonID, &rel.Statement,
				&rel.Stance, &rel.Confidence, &rel.Version, &updatedAt,
			); err != nil {
				return fmt.Errorf("扫描 L3_RELATION 失败：%w", err)
			}
			rel.Scope = event.Scope(scopeStr)
			state.Relations = append(state.Relations, rel)
			fmt.Fprintf(hasher, "%s|%s|%s|%s|%s|%.4f|%.4f|%d|%d\n",
				rel.ID, scopeStr, rel.CanonicalKey, rel.TargetPersonID, rel.Statement,
				rel.Stance, rel.Confidence, rel.Version, updatedAt.UTC().UnixNano(),
			)
		}
		if err := rows.Err(); err != nil {
			return err
		}

		var privSnapID string
		if sc.PrivateVerified && sc.PersonID != "" {
			scanErr := tx.Raw(`
				SELECT snapshot_id
				FROM persona_snapshots
				WHERE is_current = true
				  AND scope = 'user_private'
				  AND owner_person_id = ?
				  AND channel = ''
				  AND thread_id = ''
				LIMIT 1`,
				sc.PersonID,
			).Row().Scan(&privSnapID)
			if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
				return fmt.Errorf("查询私密人格快照版本失败：%w", scanErr)
			}
		}

		var relVersion string
		if len(state.Relations) > 0 {
			relVersion = hex.EncodeToString(hasher.Sum(nil))
		}
		var safeVer uint64
		if bindingVersion > 0 {
			safeVer = uint64(bindingVersion)
		}
		state.Scope = corecontext.GrowthScopeState{
			VerifiedScope:     sc.Scope,
			PersonID:          sc.PersonID,
			BindingVersion:    safeVer,
			PrivateVerified:   sc.PrivateVerified,
			PrivateSnapshotID: privSnapID,
			RelationVersion:   relVersion,
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if err != nil {
		return corecontext.GrowthPromptState{}, err
	}
	return state, nil
}
