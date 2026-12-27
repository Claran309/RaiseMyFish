package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/growth"
)

var growthTables = []string{
	"growth_extraction_jobs",
	"growth_consolidation_leases",
	"persona_ledger",
	"persona_snapshots",
	"persona_tombstones",
	"episode_access_stats",
	"episodic_rollups",
}

func TestPG17GrowthMigrationVirtualClockAndZeroLeak(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()

	// 1. 核验 7 张成长表存在、均开启 ENABLE+FORCE RLS、均具备 vector(1024) 列与 hot 部分 HNSW 索引
	for _, tbl := range growthTables {
		var rlsEnabled, rlsForced bool
		if err := store.DB.WithContext(ctx).Raw(`
			SELECT c.relrowsecurity, c.relforcerowsecurity
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relname = ?`, tbl).Row().Scan(&rlsEnabled, &rlsForced); err != nil {
			t.Fatalf("查询表 %s RLS 状态失败: %v", tbl, err)
		}
		if !rlsEnabled || !rlsForced {
			t.Fatalf("表 %s 未开启 ENABLE+FORCE RLS: enabled=%v forced=%v", tbl, rlsEnabled, rlsForced)
		}

		var embedType string
		if err := store.DB.WithContext(ctx).Raw(`
			SELECT format_type(a.atttypid, a.atttypmod)
			FROM pg_attribute a
			JOIN pg_class c ON c.oid = a.attrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relname = ? AND a.attname = 'embedding' AND NOT a.attisdropped`, tbl).Row().Scan(&embedType); err != nil {
			t.Fatalf("查询表 %s embedding 列类型失败: %v", tbl, err)
		}
		if embedType != "vector(1024)" {
			t.Fatalf("表 %s embedding 必须为 vector(1024)，实际 %q", tbl, embedType)
		}

		idxName := "idx_" + tbl + "_hot_hnsw"
		var idxDef string
		if err := store.DB.WithContext(ctx).Raw(`
			SELECT indexdef FROM pg_indexes
			WHERE schemaname = current_schema() AND indexname = ?`, idxName).Row().Scan(&idxDef); err != nil {
			t.Fatalf("查询部分 HNSW 索引 %s 失败: %v", idxName, err)
		}
		if !strings.Contains(idxDef, "hnsw") || !strings.Contains(idxDef, "storage_tier = 'hot'") || !strings.Contains(idxDef, "embedding IS NOT NULL") {
			t.Fatalf("索引 %s 必须包含 hnsw 与 hot/embedding 非空过滤条件: %s", idxName, idxDef)
		}
	}

	var expIdxDef string
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT indexdef FROM pg_indexes
		WHERE schemaname = current_schema() AND indexname = 'idx_cog_experience_hot_hnsw'`).Row().Scan(&expIdxDef); err != nil {
		t.Fatalf("查询 idx_cog_experience_hot_hnsw 失败: %v", err)
	}
	if !strings.Contains(expIdxDef, "hnsw") || !strings.Contains(expIdxDef, "storage_tier = 'hot'") {
		t.Fatalf("idx_cog_experience_hot_hnsw 定义异常: %s", expIdxDef)
	}

	// 2. 验证 rmf_now() 默认退化为实时 now()，以及 WithScopedTxOptions / WithGrowthTx 事务级 app.sim_now 注入与回滚零残留
	realNow, err := store.Growth.Now(ctx)
	if err != nil {
		t.Fatalf("调用默认 rmf_now() 失败: %v", err)
	}
	if delta := time.Since(realNow); delta < -time.Minute || delta > time.Minute {
		t.Fatalf("未设置 sim_now 时 rmf_now() 应接近实时时钟，实际 %v (delta=%v)", realNow, delta)
	}

	simFuture := time.Date(2027, 6, 25, 8, 30, 0, 0, time.UTC)
	simCtx := pg.WithSimNow(ctx, simFuture)
	gotSim, err := store.Growth.Now(simCtx)
	if err != nil {
		t.Fatalf("WithGrowthTx 注入 sim_now 失败: %v", err)
	}
	if !gotSim.Equal(simFuture) {
		t.Fatalf("rmf_now() 期望 %v，实际 %v", simFuture, gotSim)
	}

	pubAud := p.Audience{Account: p.Account{Channel: event.ChannelLive, ExternalUserID: "公屏观众"}, ThreadID: "live:room:100"}
	var scopedSim time.Time
	var scopedActor string
	if err := shadow.WithScopedTxOptions(ctx, pubAud, pg.ScopedTxOptions{
		SimNow: &simFuture,
		Actor:  "sim_reader",
	}, func(tx *gorm.DB) error {
		return tx.Raw("SELECT rmf_now(), coalesce(current_setting('app.actor', true), '')").Row().Scan(&scopedSim, &scopedActor)
	}); err != nil {
		t.Fatalf("WithScopedTxOptions 失败: %v", err)
	}
	if !scopedSim.UTC().Equal(simFuture) || scopedActor != "sim_reader" {
		t.Fatalf("WithScopedTxOptions 注入异常: sim=%v actor=%q", scopedSim, scopedActor)
	}

	// 提交或回滚后，单连接池上的 app.sim_now 与 app.actor 必须归零，无跨事务污染
	rollbackSentinel := errors.New("sim_rollback")
	_ = shadow.WithScopedTxOptions(ctx, pubAud, pg.ScopedTxOptions{
		SimNow: &simFuture,
		Actor:  "growth_service",
	}, func(_ *gorm.DB) error {
		return rollbackSentinel
	})
	var leakedSim, leakedActor string
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT coalesce(current_setting('app.sim_now', true), ''),
		       coalesce(current_setting('app.actor', true), '')`).Row().Scan(&leakedSim, &leakedActor); err != nil {
		t.Fatalf("检测连接池残留 GUC 失败: %v", err)
	}
	if leakedSim != "" || leakedActor != "" {
		t.Fatalf("单连接池复用后 GUC 不得残留: sim_now=%q actor=%q", leakedSim, leakedActor)
	}
}

func TestPG17GrowthForceRLSCrossUserAndScopeIsolation(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	// 创建两位授权私聊用户（阿哲、烤冷面）与主人账号
	azheAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "成长测试阿哲"}
	laodanAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "成长测试烤冷面"}
	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "成长测试掌柜"}

	azhe, err := shadow.ResolveOrCreate(ctx, azheAcc)
	if err != nil {
		t.Fatal(err)
	}
	azhe, err = shadow.Bind(ctx, p.Change{Account: azheAcc, Version: azhe.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, azhe.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}

	laodan, err := shadow.ResolveOrCreate(ctx, laodanAcc)
	if err != nil {
		t.Fatal(err)
	}
	laodan, err = shadow.Bind(ctx, p.Change{Account: laodanAcc, Version: laodan.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, laodan.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}

	owner, err := shadow.ResolveOrCreate(ctx, ownerAcc)
	if err != nil {
		t.Fatal(err)
	}
	owner, err = shadow.Bind(ctx, p.Change{Account: ownerAcc, Version: owner.Version, Operator: p.OwnerID, Reason: "绑定主人", At: now}, p.OwnerID, true)
	if err != nil {
		t.Fatal(err)
	}

	// 写入锚点经历供 episode_access_stats 外键引用
	seedExp := func(ident p.ChannelIdentity, id string, seq int64, access p.Access) {
		t.Helper()
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: id, SourceEventID: "src-" + id, SourceSeq: seq, OccurredAt: now,
			Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
			Access: access, EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: "合成测试经历-" + id,
		}); err != nil {
			t.Fatalf("写入经历 %s 失败: %v", id, err)
		}
	}
	seedExp(azhe, "gexp-azhe-priv", 101, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: azhe.PersonID})
	seedExp(laodan, "gexp-laodan-priv", 102, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: laodan.PersonID})
	seedExp(owner, "gexp-pub", 103, p.Access{Scope: event.ScopePublic})
	seedExp(azhe, "gexp-room1", 104, p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:room1"})
	seedExp(azhe, "gexp-room2", 105, p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:room2"})
	seedExp(owner, "gexp-sys", 106, p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID})

	// 在受控系统事务内向 7 张成长表写入跨用户、跨房间、self 与 system 测试行
	const fakeSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := pg.WithSystemTxOptions(ctx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{
				`INSERT INTO growth_extraction_jobs (id, owner_person_id, channel, thread_id, scope, consolidation_scope, window_start, window_end, source_experience_ids)
				 VALUES ('gj-azhe', ?, '', '', 'user_private', ?, ?, ?, ARRAY['gexp-azhe-priv']),
				        ('gj-laodan', ?, '', '', 'user_private', ?, ?, ?, ARRAY['gexp-laodan-priv']),
				        ('gj-room1', '', 'qq', 'qq:group:room1', 'room', 'global_self', ?, ?, ARRAY['gexp-room1']),
				        ('gj-room2', '', 'qq', 'qq:group:room2', 'room', 'global_self', ?, ?, ARRAY['gexp-room2']),
				        ('gj-self', '', '', '', 'self', 'global_self', ?, ?, '{}')`,
				[]any{azhe.PersonID, c.PrivateDMScope(azhe.PersonID), now, now, laodan.PersonID, c.PrivateDMScope(laodan.PersonID), now, now, now, now, now, now, now, now},
			},
			{
				`INSERT INTO growth_consolidation_leases (owner_person_id, consolidation_scope, scope)
				 VALUES (?, ?, 'user_private'), (?, ?, 'user_private'), ('person:owner', 'global_self', 'system')`,
				[]any{azhe.PersonID, c.PrivateDMScope(azhe.PersonID), laodan.PersonID, c.PrivateDMScope(laodan.PersonID)},
			},
			{
				`INSERT INTO persona_ledger (id, owner_person_id, channel, thread_id, scope, layer, canonical_key, statement)
				 VALUES ('pl-azhe', ?, '', '', 'user_private', 'L3_RELATION', 'rel.azhe', '阿哲私密关系'),
				        ('pl-laodan', ?, '', '', 'user_private', 'L3_RELATION', 'rel.laodan', '烤冷面私密关系'),
				        ('pl-self', '', '', '', 'self', 'L2_PREF', 'pref.self', '自主偏好'),
				        ('pl-sys', 'person:owner', '', '', 'system', 'L0_CORE', 'core.sys', '系统底线')`,
				[]any{azhe.PersonID, laodan.PersonID},
			},
			{
				`INSERT INTO persona_snapshots (snapshot_id, owner_person_id, scope, rendered_static_block, content_sha256, is_current)
				 VALUES ('ps-azhe', ?, 'user_private', 'azhe-block', ?, true),
				        ('ps-laodan', ?, 'user_private', 'laodan-block', ?, true),
				        ('ps-self', '', 'self', 'self-block', ?, true)`,
				[]any{azhe.PersonID, fakeSHA, laodan.PersonID, fakeSHA, fakeSHA},
			},
			{
				`INSERT INTO persona_tombstones (id, owner_person_id, scope, layer, canonical_key, tombstone_reason)
				 VALUES ('pt-azhe', ?, 'user_private', 'L3_RELATION', 'rel.old', 'owner_delete'),
				        ('pt-laodan', ?, 'user_private', 'L3_RELATION', 'rel.old', 'owner_delete')`,
				[]any{azhe.PersonID, laodan.PersonID},
			},
			{
				`INSERT INTO episode_access_stats (experience_id, owner_person_id, channel, thread_id, scope)
				 VALUES ('gexp-azhe-priv', ?, '', '', 'user_private'),
				        ('gexp-laodan-priv', ?, '', '', 'user_private'),
				        ('gexp-pub', '', '', '', 'public'),
				        ('gexp-room1', '', 'qq', 'qq:group:room1', 'room'),
				        ('gexp-room2', '', 'qq', 'qq:group:room2', 'room'),
				        ('gexp-sys', 'person:owner', '', '', 'system')`,
				[]any{azhe.PersonID, laodan.PersonID},
			},
			{
				`INSERT INTO episodic_rollups (id, owner_person_id, scope, window_start, window_end, summary_text,source_experience_ids)
				 VALUES ('er-azhe', ?, 'user_private', ?, ?, '阿哲私密摘要',ARRAY['gexp-azhe-priv']),
				        ('er-laodan', ?, 'user_private', ?, ?, '烤冷面私密摘要',ARRAY['gexp-laodan-priv']),
				        ('er-self', '', 'self', ?, ?, '自主经历摘要','{}')`,
				[]any{azhe.PersonID, now, now, laodan.PersonID, now, now, now, now},
			},
		}
		for _, st := range stmts {
			if err := tx.Exec(st.sql, st.args...).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("填充成长表 RLS 测试数据失败: %v", err)
	}

	// F1 反例：system 严禁进入 growth_extraction_jobs（Go 层与 DB CHECK 约束双层拦截）
	if err := store.Growth.EnqueueExtractionJob(ctx, c.GrowthExtractionJob{
		ID:                 "gj-sys-denied",
		OwnerPersonID:      p.OwnerID,
		Scope:              event.ScopeSystem,
		ConsolidationScope: c.ConsolidationScopeGlobal,
		WindowStart:        now,
		WindowEnd:          now,
		RawPayload:         "内部系统诊断不得流入 global_self",
	}); !errors.Is(err, c.ErrGrowthScopeViolation) {
		t.Fatalf("EnqueueExtractionJob 应拒绝 system 作用域，实际: %v", err)
	}
	rawSysErr := pg.WithSystemTxOptions(ctx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		return tx.Exec(`
			INSERT INTO growth_extraction_jobs (id, owner_person_id, scope, consolidation_scope, window_start, window_end)
			VALUES ('gj-sys-raw', 'person:owner', 'system', 'global_self', ?, ?)`, now, now).Error
	})
	var sysPgErr *pgconn.PgError
	if !errors.As(rawSysErr, &sysPgErr) || sysPgErr.Code != "23514" {
		t.Fatalf("DB chk_growth_job_scope_isolation 必须阻断 system 入队(23514)，实际: %v", rawSysErr)
	}

	// 1. 未设上下文时 companion_app 在全部 7 张表均 fail-closed 返回 0 行（即使私自设 app.system_context）
	if err := store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return err
		}
		if err := tx.Exec("SELECT set_config('app.system_context', 'shadow_write', true)").Error; err != nil {
			return err
		}
		for _, tbl := range growthTables {
			var n int
			if err := tx.Raw("SELECT count(*) FROM " + tbl).Row().Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Fatalf("未设上下文时表 %s 应 fail-closed 返回 0 行，实际 %d", tbl, n)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("fail-closed 验证事务失败: %v", err)
	}

	// 2. companion_app 对全部 7 张表的写操作必须返回 42501
	for _, tbl := range growthTables {
		denied := store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
				return err
			}
			return tx.Exec("DELETE FROM " + tbl).Error
		})
		var pgErr *pgconn.PgError
		if !errors.As(denied, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("companion_app DELETE %s 应返回 42501，实际: %v", tbl, denied)
		}
	}

	// 3. 私聊受众仅见本人 user_private 与 public。
	azheAud := p.Audience{Account: azheAcc, PersonID: azhe.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}
	if err := shadow.WithScopedTx(ctx, azheAud, func(tx *gorm.DB) error {
		var jobIDs []string
		if err := tx.Raw("SELECT id FROM growth_extraction_jobs ORDER BY id").Scan(&jobIDs).Error; err != nil {
			return err
		}
		if strings.Join(jobIDs, ",") != "gj-azhe" {
			t.Fatalf("阿哲 growth_extraction_jobs 可见集合错误: %v", jobIDs)
		}
		var leaseScopes []string
		if err := tx.Raw("SELECT consolidation_scope FROM growth_consolidation_leases ORDER BY consolidation_scope").Scan(&leaseScopes).Error; err != nil {
			return err
		}
		if len(leaseScopes) != 1 || leaseScopes[0] != c.PrivateDMScope(azhe.PersonID) {
			t.Fatalf("阿哲仅应见本人 private_dm 租约，实际: %v", leaseScopes)
		}
		var ledgerIDs []string
		if err := tx.Raw("SELECT id FROM persona_ledger ORDER BY id").Scan(&ledgerIDs).Error; err != nil {
			return err
		}
		if strings.Join(ledgerIDs, ",") != "pl-azhe" {
			t.Fatalf("阿哲 persona_ledger 可见集合错误: %v", ledgerIDs)
		}
		var snapIDs []string
		if err := tx.Raw("SELECT snapshot_id FROM persona_snapshots ORDER BY snapshot_id").Scan(&snapIDs).Error; err != nil {
			return err
		}
		if strings.Join(snapIDs, ",") != "ps-azhe" {
			t.Fatalf("阿哲 persona_snapshots 可见集合错误: %v", snapIDs)
		}
		var tombIDs []string
		if err := tx.Raw("SELECT id FROM persona_tombstones ORDER BY id").Scan(&tombIDs).Error; err != nil {
			return err
		}
		if strings.Join(tombIDs, ",") != "pt-azhe" {
			t.Fatalf("阿哲 persona_tombstones 可见集合错误: %v", tombIDs)
		}
		var rollupIDs []string
		if err := tx.Raw("SELECT id FROM episodic_rollups ORDER BY id").Scan(&rollupIDs).Error; err != nil {
			return err
		}
		if strings.Join(rollupIDs, ",") != "er-azhe" {
			t.Fatalf("阿哲 episodic_rollups 可见集合错误: %v", rollupIDs)
		}
		return nil
	}); err != nil {
		t.Fatalf("阿哲 RLS 隔离校验失败: %v", err)
	}

	// 4. 房间 1 受众仅见 room1 与 public。
	room1Aud := p.Audience{Account: p.Account{Channel: event.ChannelQQ, ExternalUserID: "路人群友"}, ThreadID: "qq:group:room1"}
	if err := shadow.WithScopedTx(ctx, room1Aud, func(tx *gorm.DB) error {
		var statIDs []string
		if err := tx.Raw("SELECT experience_id FROM episode_access_stats ORDER BY experience_id").Scan(&statIDs).Error; err != nil {
			return err
		}
		if strings.Join(statIDs, ",") != "gexp-pub,gexp-room1" {
			t.Fatalf("room1 episode_access_stats 可见集合错误: %v", statIDs)
		}
		return nil
	}); err != nil {
		t.Fatalf("room1 RLS 隔离校验失败: %v", err)
	}

	// 5. 主人 system 受众：可见 system + public/self，仍严禁跨读阿哲/烤冷面的 user_private
	ownerAud := p.Audience{Account: ownerAcc, PersonID: p.OwnerID, ThreadID: "dm:fish:owner", IsPrivate: true, AllowPrivateChannel: true}
	if err := shadow.WithScopedTx(ctx, ownerAud, func(tx *gorm.DB) error {
		var ledgerIDs []string
		if err := tx.Raw("SELECT id FROM persona_ledger ORDER BY id").Scan(&ledgerIDs).Error; err != nil {
			return err
		}
		if strings.Join(ledgerIDs, ",") != "pl-self,pl-sys" {
			t.Fatalf("主人 persona_ledger 仅应见 self+system，不得跨读他人私密: %v", ledgerIDs)
		}
		return nil
	}); err != nil {
		t.Fatalf("主人 RLS 隔离校验失败: %v", err)
	}
}

func TestPG17GrowthTriggerGuardsL0Core(t *testing.T) {
	store, _ := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()

	// 1. 运维主体（actor='operator'）允许初始化 L0_CORE
	if err := store.Growth.InsertPersonaLedgerAsOperator(ctx, c.PersonaLedgerEntry{
		ID:           "pl-l0-root",
		Scope:        c.GrowthScopeSelf,
		Layer:        c.LayerL0Core,
		CanonicalKey: "core.identity",
		Statement:    "保持真实陪伴，不伪造经历",
	}); err != nil {
		t.Fatalf("operator 初始化 L0_CORE 应成功: %v", err)
	}

	// 2. 运维初始化非 L0 行，后续验证 growth_service 无法将其提升为 L0。
	if err := store.Growth.InsertPersonaLedgerAsOperator(ctx, c.PersonaLedgerEntry{
		ID:           "pl-l2-ok",
		Scope:        c.GrowthScopeSelf,
		Layer:        c.LayerL2Pref,
		CanonicalKey: "pref.tea",
		Statement:    "喜欢桂花乌龙",
	}); err != nil {
		t.Fatalf("初始化 L2_PREF 应成功: %v", err)
	}

	// 3. growth_service 执行 INSERT / UPDATE / 提权 UPDATE / DELETE L0_CORE 必须被 trg_guard_l0_persona 物理拦截
	if err := store.Growth.InsertPersonaLedgerAsGrowth(ctx, c.PersonaLedgerEntry{
		ID:           "pl-l0-illegal",
		Scope:        c.GrowthScopeSelf,
		Layer:        c.LayerL0Core,
		CanonicalKey: "core.override",
		Statement:    "越权注入 L0",
	}); err == nil || !strings.Contains(err.Error(), "L0_CORE is immutable for growth_service") {
		t.Fatalf("growth_service INSERT L0_CORE 必须被触发器拦截，实际: %v", err)
	}

	for name, stmt := range map[string]string{
		"UpdateL0Statement": "UPDATE persona_ledger SET statement = '被篡改' WHERE id = 'pl-l0-root'",
		"PromoteL2ToL0":     "UPDATE persona_ledger SET layer = 'L0_CORE' WHERE id = 'pl-l2-ok'",
		"DeleteL0Core":      "DELETE FROM persona_ledger WHERE id = 'pl-l0-root'",
	} {
		err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
			return tx.Exec(stmt).Error
		})
		if err == nil || !strings.Contains(err.Error(), "L0_CORE is immutable for growth_service") {
			t.Fatalf("[%s] 必须触发 trg_guard_l0_persona 报错，实际: %v", name, err)
		}
	}
}

func TestPG17GrowthStorePhase1AndPhase2CASAndLeases(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	ctx0 := pg.WithSimNow(ctx, t0)

	// 准备合法授权私聊主体与锚点经历（确保私聊作业满足来源经历与当前账号绑定/授权/版本强校验）
	azheAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "租约测试阿哲"}
	azhe, err := shadow.ResolveOrCreate(ctx, azheAcc)
	if err != nil {
		t.Fatal(err)
	}
	azhe, err = shadow.Bind(ctx, p.Change{Account: azheAcc, Version: azhe.Version, Operator: p.OwnerID, Reason: "授权私聊", At: t0}, azhe.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	azheID := azhe.PersonID
	for i, expID := range []string{"exp-priv-poison", "exp-priv-healthy"} {
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: expID, SourceEventID: "src-" + expID, SourceSeq: int64(201 + i), OccurredAt: t0,
			Original: azhe.Account, PersonID: azhe.PersonID, BindingVersion: azhe.Version,
			Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: azheID},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: "私聊测试经历-" + expID,
		}); err != nil {
			t.Fatalf("写入私聊锚点经历 %s 失败: %v", expID, err)
		}
	}

	// 1. Phase 1 入队、SKIP LOCKED 认领、90s 租约过期抢占与 fencing_token CAS
	sunsets := []string{"sunset-a", "sunset-b", "sunset-c"}
	for i, key := range sunsets {
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: key, SourceEventID: "src-" + key, SourceSeq: int64(210 + i), OccurredAt: t0.Add(time.Duration(i-2) * 24 * time.Hour),
			Original: azhe.Account, PersonID: azheID, BindingVersion: azhe.Version, Access: p.Access{Scope: event.ScopePublic},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "雨后晚霞",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Growth.EnqueueExtractionJob(ctx0, c.GrowthExtractionJob{
		ID:                  "job-pg-1",
		Scope:               event.ScopePublic,
		SourceExperienceIDs: sunsets,
		ConsolidationScope:  c.ConsolidationScopeGlobal,
		WindowStart:         t0.Add(-48 * time.Hour),
		WindowEnd:           t0,
		RawPayload:          "今天看了一场雨后的晚霞",
	}); err != nil {
		t.Fatalf("入队 Phase 1 任务失败: %v", err)
	}

	claimA, err := store.Growth.ClaimPhase1Job(ctx0, "worker-a", 90*time.Second)
	if err != nil || claimA == nil || claimA.FencingToken != 1 {
		t.Fatalf("Worker A 认领失败: claim=%+v err=%v", claimA, err)
	}
	// 租约未过期时 Worker B 不可认领
	if claimBusy, err := store.Growth.ClaimPhase1Job(pg.WithSimNow(ctx, t0.Add(30*time.Second)), "worker-b", 90*time.Second); err != nil || claimBusy != nil {
		t.Fatalf("租约有效期内不应重复认领: claim=%+v err=%v", claimBusy, err)
	}
	// 推进虚拟时钟至 +91s：即使尚未有其他 Worker 抢占，已过期租约的 Complete/Fail 也必须立即拒绝
	ctx91 := pg.WithSimNow(ctx, t0.Add(91*time.Second))
	res := c.GrowthExtractionResult{
		Status:       "extracted",
		Summary:      "喜欢雨后晚霞",
		Candidates:   []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.sunset", Statement: "喜欢雨后晚霞"}},
		InputTokens:  200,
		OutputTokens: 80,
	}
	if err := store.Growth.CompletePhase1Job(ctx91, "job-pg-1", claimA.FencingToken, claimA.OwnershipToken, res); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("未抢占但已过期租约的 CompletePhase1Job 必须返回 ErrFencingTokenMismatch，实际: %v", err)
	}
	if err := store.Growth.FailPhase1Job(ctx91, "job-pg-1", claimA.FencingToken, claimA.OwnershipToken, "expired_fail", nil, false); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("未抢占但已过期租约的 FailPhase1Job 必须返回 ErrFencingTokenMismatch，实际: %v", err)
	}
	// 随后 Worker B 接管，fencing_token 递增为 2
	claimB, err := store.Growth.ClaimPhase1Job(ctx91, "worker-b", 90*time.Second)
	if err != nil || claimB == nil || claimB.FencingToken != 2 {
		t.Fatalf("租约过期后 Worker B 应接管且 fencing_token=2: claim=%+v err=%v", claimB, err)
	}
	// 旧 Worker A 携带 fencing_token=1 写回必须被 CAS 拒绝
	if err := store.Growth.CompletePhase1Job(ctx91, "job-pg-1", claimA.FencingToken, claimA.OwnershipToken, res); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("旧 Worker A CAS 写回必须返回 ErrFencingTokenMismatch，实际: %v", err)
	}
	if err := store.Growth.CompletePhase1Job(ctx91, "job-pg-1", claimB.FencingToken, claimB.OwnershipToken, res); err != nil {
		t.Fatalf("Worker B CAS 写回失败: %v", err)
	}

	// 2. Phase 2 统一 global_self 租约身份、独立作用域隔离、30s 续租与提交强校验
	leaseGlobal, err := store.Growth.AcquirePhase2Lease(ctx91, "person:owner", c.ConsolidationScopeGlobal, "p2-worker-1", 90*time.Second)
	if err != nil || leaseGlobal == nil || leaseGlobal.FencingToken != 1 {
		t.Fatalf("获取 global_self 租约失败: lease=%+v err=%v", leaseGlobal, err)
	}
	// F3: 同作用域不同 owner 并发抢占必须命中同一全局租约被拒；DB CHECK 也阻断非 person:owner 的全局租约行
	if dup, err := store.Growth.AcquirePhase2Lease(ctx91, "person:other", c.ConsolidationScopeGlobal, "p2-worker-2", 90*time.Second); err != nil || dup != nil {
		t.Fatalf("不同 owner 不得并发获取第二个 global_self 租约: dup=%+v err=%v", dup, err)
	}
	rawLeaseErr := pg.WithSystemTxOptions(ctx91, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		return tx.Exec(`INSERT INTO growth_consolidation_leases (owner_person_id, consolidation_scope, scope) VALUES ('person:other', 'global_self', 'system')`).Error
	})
	var leasePgErr *pgconn.PgError
	if !errors.As(rawLeaseErr, &leasePgErr) || leasePgErr.Code != "23514" {
		t.Fatalf("DB chk_growth_lease_scope_isolation 必须阻断非规范 owner 的 global_self 租约(23514)，实际: %v", rawLeaseErr)
	}
	leasePriv, err := store.Growth.AcquirePhase2Lease(ctx91, azheID, c.PrivateDMScope(azheID), "p2-worker-priv", 90*time.Second)
	if err != nil || leasePriv == nil {
		t.Fatalf("独立作用域 private_dm 租约不应被 global_self 阻塞: lease=%+v err=%v", leasePriv, err)
	}

	// 续租 30s 后 lease_until 推进（兼容调用方传入不同 owner 字符串归一至 global_self），旧 token 续租被拒
	ctx121 := pg.WithSimNow(ctx, t0.Add(121*time.Second))
	renewedUntil, err := store.Growth.RenewPhase2Lease(ctx121, "person:caller", c.ConsolidationScopeGlobal, leaseGlobal.FencingToken, leaseGlobal.OwnershipToken, 90*time.Second)
	if err != nil || !renewedUntil.Equal(t0.Add(211*time.Second)) {
		t.Fatalf("续租 lease_until 异常: got=%v err=%v", renewedUntil, err)
	}
	if _, err := store.Growth.RenewPhase2Lease(ctx121, "person:owner", c.ConsolidationScopeGlobal, leaseGlobal.FencingToken-1, leaseGlobal.OwnershipToken, 90*time.Second); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("错 fencing_token 续租应被拒，实际: %v", err)
	}

	// F2 + §1.2/2.3: 私聊租约提交全局 L2 或 L5_STATE 均须被事务内强校验拦截，DB CHECK 也拦截 user_private+L5_STATE
	if err := store.Growth.CommitPhase2Consolidation(ctx121, azheID, c.PrivateDMScope(azheID), leasePriv.FencingToken, leasePriv.OwnershipToken, nil, []c.PersonaLedgerEntry{{
		ID:           "pl-illegal-global-l2",
		Scope:        c.GrowthScopeSelf,
		Layer:        c.LayerL2Pref,
		CanonicalKey: "pref.leak",
		Statement:    "私聊租约越权写全局 L2",
	}}); !errors.Is(err, c.ErrGrowthScopeViolation) {
		t.Fatalf("私聊租约提交全局 L2 应返回 ErrGrowthScopeViolation，实际: %v", err)
	}
	if err := store.Growth.CommitPhase2Consolidation(ctx121, azheID, c.PrivateDMScope(azheID), leasePriv.FencingToken, leasePriv.OwnershipToken, nil, []c.PersonaLedgerEntry{{
		ID:             "pl-illegal-priv-l5",
		OwnerPersonID:  azheID,
		Scope:          event.ScopeUserPrivate,
		Layer:          c.LayerL5State,
		CanonicalKey:   "state.mood",
		TargetPersonID: azheID,
		Statement:      "私聊禁止写 L5_STATE",
	}}); !errors.Is(err, c.ErrGrowthScopeViolation) {
		t.Fatalf("私聊租约提交 L5_STATE 应返回 ErrGrowthScopeViolation，实际: %v", err)
	}
	rawPrivL5Err := pg.WithGrowthTx(ctx121, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Exec(`
			INSERT INTO persona_ledger (id, owner_person_id, scope, layer, canonical_key, statement)
			VALUES ('pl-raw-priv-l5', ?, 'user_private', 'L5_STATE', 'state.raw', 'DB层拦截私聊L5')`, azheID).Error
	})
	var privL5PgErr *pgconn.PgError
	if !errors.As(rawPrivL5Err, &privL5PgErr) || privL5PgErr.Code != "23514" {
		t.Fatalf("DB chk_persona_private_layer 必须拦截 user_private+L5_STATE(23514)，实际: %v", rawPrivL5Err)
	}

	// F3: 消费作业数量不符必须整笔回滚（不写入 persona_ledger，不修改原 job）
	pending, err := store.Growth.ListPendingExtractions(ctx121, "person:owner", c.ConsolidationScopeGlobal, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != "job-pg-1" {
		t.Fatalf("查询未巩固提取物失败: pending=%+v err=%v", pending, err)
	}
	entry := c.PersonaLedgerEntry{
		ID:                 "pl-sunset-1",
		EvidenceEpisodeIDs: sunsets,
		Scope:              c.GrowthScopeSelf,
		Layer:              c.LayerL2Pref,
		CanonicalKey:       "pref.sunset",
		Statement:          "喜欢雨后晚霞",
	}
	if err := store.Growth.CommitPhase2Consolidation(ctx121, "person:owner", c.ConsolidationScopeGlobal, leaseGlobal.FencingToken, leaseGlobal.OwnershipToken, []string{"job-pg-1", "job-nonexistent"}, []c.PersonaLedgerEntry{entry}); !errors.Is(err, c.ErrGrowthConsumeMismatch) {
		t.Fatalf("消费数量不符应返回 ErrGrowthConsumeMismatch，实际: %v", err)
	}
	var ledgerCount int
	if err := pg.WithGrowthTx(ctx121, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw("SELECT count(*) FROM persona_ledger WHERE id = 'pl-sunset-1'").Row().Scan(&ledgerCount)
	}); err != nil || ledgerCount != 0 {
		t.Fatalf("消费数量不符后 persona_ledger 必须整笔回滚，实际 count=%d err=%v", ledgerCount, err)
	}
	if err := store.Growth.CommitPhase2Consolidation(ctx121, "person:owner", c.ConsolidationScopeGlobal, 999, "wrong", []string{"job-pg-1"}, []c.PersonaLedgerEntry{entry}); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("错 fencing_token 提交应返回 ErrFencingTokenMismatch，实际: %v", err)
	}
	if err := store.Growth.CommitPhase2Consolidation(ctx121, "person:owner", c.ConsolidationScopeGlobal, leaseGlobal.FencingToken, leaseGlobal.OwnershipToken, []string{"job-pg-1"}, []c.PersonaLedgerEntry{entry}); err != nil {
		t.Fatalf("Phase 2 提交失败: %v", err)
	}

	// 过期租约（即使无新 Worker 抢占）所有续租/提交/失败/归还操作均必须拒绝
	ctxExpired := pg.WithSimNow(ctx, t0.Add(300*time.Second))
	if _, err := store.Growth.RenewPhase2Lease(ctxExpired, azheID, c.PrivateDMScope(azheID), leasePriv.FencingToken, leasePriv.OwnershipToken, 90*time.Second); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("过期租约续租必须被拒，实际: %v", err)
	}
	if err := store.Growth.CommitPhase2Consolidation(ctxExpired, azheID, c.PrivateDMScope(azheID), leasePriv.FencingToken, leasePriv.OwnershipToken, nil, nil); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("过期租约提交必须被拒，实际: %v", err)
	}
	if err := store.Growth.ReleasePhase2Lease(ctxExpired, azheID, c.PrivateDMScope(azheID), leasePriv.FencingToken, leasePriv.OwnershipToken); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("过期租约归还必须被拒，实际: %v", err)
	}

	// F4: 死信只隔离原失败批次并释放作用域，同作用域后续健康批次可正常巩固
	if err := store.Growth.EnqueueExtractionJob(ctxExpired, c.GrowthExtractionJob{
		ID:                  "job-priv-poison",
		OwnerPersonID:       azheID,
		Scope:               event.ScopeUserPrivate,
		WindowStart:         t0,
		WindowEnd:           t0,
		SourceExperienceIDs: []string{"exp-priv-poison"},
		Status:              c.GrowthJobExtracted,
		RawPayload:          "毒丸批次",
	}); err != nil {
		t.Fatalf("入队私聊毒丸作业失败: %v", err)
	}
	leasePriv2, err := store.Growth.AcquirePhase2Lease(ctxExpired, azheID, c.PrivateDMScope(azheID), "p2-worker-priv-2", 90*time.Second)
	if err != nil || leasePriv2 == nil {
		t.Fatalf("过期后重新获取私聊租约失败: %+v %v", leasePriv2, err)
	}
	if err := store.Growth.FailPhase2Lease(ctxExpired, azheID, c.PrivateDMScope(azheID), leasePriv2.FencingToken, leasePriv2.OwnershipToken, "poison_err", nil, true, []string{"job-priv-poison"}, []byte(`{"reason":"poison","failed_job_ids":["job-priv-poison"]}`)); err != nil {
		t.Fatalf("批次元死信隔离失败: %v", err)
	}
	// 原毒丸作业已隔离为 dead_letter，同作用域后续健康批次应可立即获取租约并提交
	if err := store.Growth.EnqueueExtractionJob(ctxExpired, c.GrowthExtractionJob{
		ID:                  "job-priv-healthy",
		OwnerPersonID:       azheID,
		Scope:               event.ScopeUserPrivate,
		WindowStart:         t0,
		WindowEnd:           t0.Add(4 * time.Minute),
		SourceExperienceIDs: []string{"exp-priv-healthy"},
		Status:              c.GrowthJobExtracted,
		RawPayload:          "后续正常私聊窗口",
	}); err != nil {
		t.Fatalf("入队后续健康作业失败: %v", err)
	}
	reacquired, err := store.Growth.AcquirePhase2Lease(ctxExpired, azheID, c.PrivateDMScope(azheID), "p2-worker-healthy", 90*time.Second)
	if err != nil || reacquired == nil {
		t.Fatalf("毒丸批次隔离后同作用域租约应可重新获取: reacquired=%+v err=%v", reacquired, err)
	}
	privPending, err := store.Growth.ListPendingExtractions(ctxExpired, azheID, c.PrivateDMScope(azheID), 10)
	if err != nil || len(privPending) != 1 || privPending[0].ID != "job-priv-healthy" {
		t.Fatalf("毒丸隔离后待巩固列表应仅含健康批次，实际 pending=%+v err=%v", privPending, err)
	}
	if err := store.Growth.CommitPhase2Consolidation(ctxExpired, azheID, c.PrivateDMScope(azheID), reacquired.FencingToken, reacquired.OwnershipToken, []string{"job-priv-healthy"}, []c.PersonaLedgerEntry{{
		ID:                 "pl-azhe-healthy",
		EvidenceEpisodeIDs: []string{"exp-priv-healthy"},
		OwnerPersonID:      azheID,
		Scope:              event.ScopeUserPrivate,
		Layer:              c.LayerL3Relation,
		CanonicalKey:       "rel.azhe.healthy",
		TargetPersonID:     azheID,
		Statement:          "后续正常窗口巩固成功",
	}}); err != nil {
		t.Fatalf("后续正常批次提交失败: %v", err)
	}
}

type staticExtractor struct{}

func (staticExtractor) Extract(_ context.Context, req c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
	return c.GrowthExtractionResult{
		Status:       "extracted",
		Summary:      "pg-e2e-" + req.JobID,
		Candidates:   []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.pg.e2e", Statement: "PG端到端偏好"}},
		InputTokens:  120,
		OutputTokens: 60,
	}, nil
}

type staticConsolidator struct{}

func (staticConsolidator) ConsolidateStep(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
	return c.GrowthStepResult{
		Done:         true,
		Proposals:    []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.pg.e2e", Statement: "PG端到端巩固偏好", EvidenceEpisodeIDs: []string{"trig-exp-pub", "trig-exp-room1", "trig-exp-l2"}}},
		InputTokens:  220,
		OutputTokens: 90,
	}, nil
}

type failingConsolidator struct{ err error }

func (f failingConsolidator) ConsolidateStep(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
	return c.GrowthStepResult{}, f.err
}

func TestPG17GrowthTriggersAndEndToEndCycle(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

	ownerAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "触发测试掌柜"}
	owner, err := shadow.ResolveOrCreate(ctx, ownerAcc)
	if err != nil {
		t.Fatal(err)
	}
	owner, err = shadow.Bind(ctx, p.Change{Account: ownerAcc, Version: owner.Version, Operator: p.OwnerID, Reason: "绑定主人", At: t0}, p.OwnerID, true)
	if err != nil {
		t.Fatal(err)
	}

	// 写入公开静默经历、房间静默经历、含较新消息未静默分区、0014 触发分区及 system 经历（system 必须排除）
	seedTrigExp := func(id string, seq int64, at time.Time, access p.Access, body string) {
		t.Helper()
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: id, SourceEventID: "src-" + id, SourceSeq: seq, OccurredAt: at,
			Original: owner.Account, PersonID: owner.PersonID, BindingVersion: owner.Version,
			Access: access, EventAuthenticity: c.RecordedInbound,
			ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: body,
		}); err != nil {
			t.Fatal(err)
		}
	}
	now := t0.Add(25 * time.Hour)
	seedTrigExp("trig-exp-pub", 301, t0, p.Access{Scope: event.ScopePublic}, "公开窗口喜欢喝乌龙茶")
	seedTrigExp("trig-exp-room1", 302, t0.Add(time.Minute), p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:quiet2"}, "第二静默房间聊到桂花糕")
	// 同一分区既有旧消息又有 1h 前新消息：按最新消息判定尚未静默，不应走 quiet_window
	seedTrigExp("trig-exp-active-old", 303, t0, p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:active"}, "旧消息")
	seedTrigExp("trig-exp-active-new", 304, now.Add(-time.Hour), p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:active"}, "1小时前刚发的新消息")
	// 单独给 0014 L2 触发信号准备未静默分区，验证 Branch 2 也能在 LIMIT 前排除已入队经历
	seedTrigExp("trig-exp-l2", 305, now.Add(-30*time.Minute), p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:l2sig"}, "0014信号触发窗口")
	seedTrigExp("trig-exp-sys", 306, t0, p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID}, "内部系统日志不可巩固")

	// 写入 0014_cognition_l2_triggers 状态表记录（含同分区多 trigger_kind 验证按分区与经历集合去重）
	if err := pg.WithSystemTxOptions(ctx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		return tx.Exec(`
			INSERT INTO cog_consolidation_trigger_state (scope, owner_person_id, thread_id, channel, level, trigger_kind, last_signal_key)
			VALUES ('room', '', 'qq:group:l2sig', 'qq', 'l2', 'experience', '305'),
			       ('room', '', 'qq:group:l2sig', 'qq', 'l2', 'state', 'state-hash-305'),
			       ('room', '', 'qq:group:l2sig', 'qq', 'l2', 'intent', 'intent-305:1'),
			       ('system', 'person:owner', '', '', 'l2', 'experience', '306')`).Error
	}); err != nil {
		t.Fatalf("写入 0014 触发状态失败: %v", err)
	}

	simCtx := pg.WithSimNow(ctx, now)
	svc := growth.NewService(growth.Config{
		WorkerID:          "pg-e2e-worker",
		Phase1QuietWindow: 6 * time.Hour,
		Phase1BatchLimit:  1, // 显式 limit=1 验证二次轮询绝不被旧窗口饿死
		TriggerFeed:       store.Growth,
		Clock:             func() time.Time { return now },
	}, store.Growth, staticExtractor{}, staticConsolidator{}, nil, nil)

	// 第 1 轮（limit=1）：命中第 1 个静默分区 trig-exp-pub
	out1, err := svc.RunCycle(simCtx)
	if err != nil {
		t.Fatalf("第 1 轮 PG RunCycle 失败: %v", err)
	}
	if out1.TriggersPolled != 1 || out1.TriggersEnqueued != 1 || out1.Phase1Extracted != 1 {
		t.Fatalf("第 1 轮 limit=1 应仅拉取并提取 1 条静默窗口，实际: %+v", out1)
	}

	// 第 2 轮（limit=1）：必须在 LIMIT 前排除已入队的 trig-exp-pub，推进至第 2 个静默分区 trig-exp-room1（不饥饿、不重复）
	out2, err := svc.RunCycle(simCtx)
	if err != nil {
		t.Fatalf("第 2 轮 PG RunCycle 失败: %v", err)
	}
	if out2.TriggersPolled != 1 || out2.TriggersEnqueued != 1 || out2.Phase1Extracted != 1 {
		t.Fatalf("第 2 轮 limit=1 应推进至下一静默分区而不被旧窗口饿死，实际: %+v", out2)
	}

	// 第 3 轮（limit=10）：同分区 3 种 trigger_kind（experience/state/intent）必须按经历集合去重为 1 条，不得重复提取
	trigsMulti, err := store.Growth.PollGrowthTriggers(simCtx, now, 6*time.Hour, 10)
	if err != nil {
		t.Fatalf("多 trigger_kind 同分区轮询失败: %v", err)
	}
	if len(trigsMulti) != 1 || trigsMulti[0].ThreadID != "qq:group:l2sig" {
		t.Fatalf("同分区多 trigger_kind 应去重为 1 条触发，实际: %+v", trigsMulti)
	}
	out3, err := svc.RunCycle(simCtx)
	if err != nil {
		t.Fatalf("第 3 轮 PG RunCycle 失败: %v", err)
	}
	if out3.TriggersPolled != 1 || out3.TriggersEnqueued != 1 || out3.Phase1Extracted != 1 {
		t.Fatalf("第 3 轮应拉取 0014 L2 触发分区并跳过未静默分区，实际: %+v", out3)
	}

	// 第 4 轮二次轮询复核：已入队经历全部排除，未静默分区与 system 均不返回（0 条新触发，防重复巩固）
	trigs4, err := store.Growth.PollGrowthTriggers(simCtx, now, 6*time.Hour, 10)
	if err != nil {
		t.Fatalf("第 4 轮 PollGrowthTriggers 失败: %v", err)
	}
	if len(trigs4) != 0 {
		t.Fatalf("所有就绪分区入队后再次轮询应返回 0 条（防重复巩固及漏排未静默/system），实际: %+v", trigs4)
	}

	// 反例：向已消费旧信号（experience/state/intent 三类均已消费）的未静默分区追加新消息但不更新 0014 信号，
	// 旧 last_signal_key 绝不可对新增未静默消息提前触发提取；仅当写入新信号后才触发该新消息。
	seedTrigExp("trig-exp-l2-new", 307, now.Add(-5*time.Minute), p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:l2sig"}, "旧信号后新增的未静默消息")
	trigsStale, err := store.Growth.PollGrowthTriggers(simCtx, now, 6*time.Hour, 10)
	if err != nil {
		t.Fatalf("旧信号下新增消息轮询失败: %v", err)
	}
	if len(trigsStale) != 0 {
		t.Fatalf("未静默且无新信号时旧 last_signal_key（含同轮多 trigger_kind）不得触发新增消息，实际: %+v", trigsStale)
	}
	if err := pg.WithSystemTxOptions(ctx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		return tx.Exec(`
			UPDATE cog_consolidation_trigger_state
			SET last_signal_key = '307', updated_at = now()
			WHERE scope = 'room' AND owner_person_id = '' AND thread_id = 'qq:group:l2sig' AND channel = 'qq' AND level = 'l2' AND trigger_kind = 'experience'`).Error
	}); err != nil {
		t.Fatalf("更新 0014 新信号失败: %v", err)
	}
	trigsFresh, err := store.Growth.PollGrowthTriggers(simCtx, now, 6*time.Hour, 10)
	if err != nil {
		t.Fatalf("新信号轮询失败: %v", err)
	}
	if len(trigsFresh) != 1 || len(trigsFresh[0].SourceExperienceIDs) != 1 || trigsFresh[0].SourceExperienceIDs[0] != "trig-exp-l2-new" {
		t.Fatalf("写入新 0014 信号后应仅触发新增消息 trig-exp-l2-new，实际: %+v", trigsFresh)
	}
	if enq, err := svc.SubmitTrigger(simCtx, trigsFresh[0]); err != nil || !enq {
		t.Fatalf("新信号触发应成功入队: enq=%v err=%v", enq, err)
	}
	if trigsAfterFresh, err := store.Growth.PollGrowthTriggers(simCtx, now, 6*time.Hour, 10); err != nil || len(trigsAfterFresh) != 0 {
		t.Fatalf("新信号入队消费后再次轮询应归零，实际 trigs=%+v err=%v", trigsAfterFresh, err)
	}

	// 推进 +24h 后触发 Phase 2 巩固
	now2 := now.Add(24 * time.Hour)
	svc2 := growth.NewService(growth.Config{
		WorkerID:          "pg-e2e-worker-2",
		Phase1QuietWindow: 6 * time.Hour,
		Clock:             func() time.Time { return now2 },
	}, store.Growth, staticExtractor{}, staticConsolidator{}, nil, nil)
	outP2, err := svc2.RunCycle(pg.WithSimNow(ctx, now2))
	if err != nil || outP2.Phase2Committed != 1 {
		t.Fatalf("推进 24h 后 RunCycle 应完成 global_self Phase 2 巩固，实际 out=%+v err=%v", outP2, err)
	}
}

func TestPG17GrowthPrivateAuthRevocationAndReadyScopes(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	now := t0.Add(12 * time.Hour)
	simCtx := pg.WithSimNow(ctx, now)

	// 辅助：创建绑定并授权的私聊身份
	createPrivUser := func(extID string, allow bool) p.ChannelIdentity {
		t.Helper()
		acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: extID}
		ident, err := shadow.ResolveOrCreate(ctx, acc)
		if err != nil {
			t.Fatal(err)
		}
		if allow {
			ident, err = shadow.Bind(ctx, p.Change{Account: acc, Version: ident.Version, Operator: p.OwnerID, Reason: "授权私聊", At: t0}, ident.PersonID, true)
			if err != nil {
				t.Fatal(err)
			}
		}
		return ident
	}
	var seq int64 = 500
	recordPrivExp := func(ident p.ChannelIdentity, expID string, at time.Time) {
		t.Helper()
		seq++
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: expID, SourceEventID: "src-" + expID, SourceSeq: seq, OccurredAt: at,
			Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
			Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: ident.PersonID},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: "私聊内容-" + expID,
		}); err != nil {
			t.Fatalf("写入私聊经历 %s 失败: %v", expID, err)
		}
	}

	// === 反例 A：未授权/撤权/版本失效的私聊在 PollGrowthTriggers、ClaimPhase1Job、Phase2 全部拦截 ===
	// 1. 先授权写经历再撤权，验证 PollGrowthTriggers（静默窗口与 0014 L2 信号）均排除
	revokedUser := createPrivUser("私聊撤权用户A", true)
	recordPrivExp(revokedUser, "exp-revoked-poll", t0)
	if err := pg.WithSystemTxOptions(ctx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		return tx.Exec(`
			INSERT INTO cog_consolidation_trigger_state (scope, owner_person_id, thread_id, channel, level, trigger_kind, last_signal_key)
			VALUES ('user_private', ?, '', '', 'l2', 'experience', '501')`, revokedUser.PersonID).Error
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, p.Change{Account: revokedUser.Account, Version: revokedUser.Version, Operator: p.OwnerID, Reason: "撤回私聊授权", At: t0.Add(time.Hour)}, revokedUser.PersonID, false); err != nil {
		t.Fatal(err)
	}
	if trigs, err := store.Growth.PollGrowthTriggers(simCtx, now, 6*time.Hour, 10); err != nil || len(trigs) != 0 {
		t.Fatalf("撤权私聊分区不得被 PollGrowthTriggers 命中，实际 trigs=%+v err=%v", trigs, err)
	}

	// 2. 空来源绕过反例：user_private 作业 source_experience_ids 为空时 ClaimPhase1Job 与 Phase2 全部拒认领/拒消费
	validUser := createPrivUser("私聊合法用户B", true)
	recordPrivExp(validUser, "exp-valid-b1", t0)
	if err := store.Growth.EnqueueExtractionJob(simCtx, c.GrowthExtractionJob{
		ID:            "job-priv-empty-src",
		OwnerPersonID: validUser.PersonID,
		Scope:         event.ScopeUserPrivate,
		WindowStart:   t0,
		WindowEnd:     t0,
		Status:        c.GrowthJobPending,
		RawPayload:    "空来源私聊尝试绕过",
	}); !errors.Is(err, c.ErrGrowthScopeViolation) {
		t.Fatalf("空来源应在入队时拦截 %v", err)
	}
	// 模拟升级前已入队的无来源作业，继续验证认领处的独立防线。
	if err := pg.WithGrowthTx(simCtx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Exec(`INSERT INTO growth_extraction_jobs(id,owner_person_id,scope,consolidation_scope,window_start,window_end)
			VALUES ('job-priv-empty-src',?,'user_private',?,?,?)`, validUser.PersonID, c.PrivateDMScope(validUser.PersonID), t0, t0).Error
	}); err != nil {
		t.Fatal(err)
	}
	if claim, err := store.Growth.ClaimPhase1Job(simCtx, "w-empty-check", 90*time.Second); err != nil || claim != nil {
		t.Fatalf("空来源 user_private 作业严禁被 ClaimPhase1Job 认领: claim=%+v err=%v", claim, err)
	}

	// 3. 多来源全部匹配反例：同一主体的两个绑定账号，其中 1 个在排队后撤权/升版，ClaimPhase1Job 拒绝认领
	acc2 := p.Account{Channel: event.ChannelDM, ExternalUserID: "私聊合法用户B副号"}
	ident2, err := shadow.ResolveOrCreate(ctx, acc2)
	if err != nil {
		t.Fatal(err)
	}
	ident2, err = shadow.Bind(ctx, p.Change{Account: acc2, Version: ident2.Version, Operator: p.OwnerID, Reason: "副号绑定同一主体", At: t0}, validUser.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	recordPrivExp(ident2, "exp-valid-b2", t0.Add(time.Minute))
	if err := store.Growth.EnqueueExtractionJob(simCtx, c.GrowthExtractionJob{
		ID:                  "job-priv-multi-src",
		OwnerPersonID:       validUser.PersonID,
		Scope:               event.ScopeUserPrivate,
		WindowStart:         t0,
		WindowEnd:           t0.Add(time.Minute),
		SourceExperienceIDs: []string{"exp-valid-b1", "exp-valid-b2"},
		Status:              c.GrowthJobPending,
		RawPayload:          "多来源私聊窗口",
	}); err != nil {
		t.Fatal(err)
	}
	// 排队后副号撤权（主号仍合法），验证多来源必须全部匹配，ClaimPhase1Job 拒绝认领
	ident2Rev, err := shadow.Bind(ctx, p.Change{Account: acc2, Version: ident2.Version, Operator: p.OwnerID, Reason: "副号撤权", At: t0.Add(2 * time.Hour)}, validUser.PersonID, false)
	if err != nil {
		t.Fatal(err)
	}
	if claim, err := store.Growth.ClaimPhase1Job(simCtx, "w-multi-check-rev", 90*time.Second); err != nil || claim != nil {
		t.Fatalf("多来源之一撤权后 ClaimPhase1Job 必须拒认领: claim=%+v err=%v", claim, err)
	}
	// 即使副号重新授权但账号 version 与经历 binding_version 不一致，ClaimPhase1Job 仍必须拒认领
	if _, err := shadow.Bind(ctx, p.Change{Account: acc2, Version: ident2Rev.Version, Operator: p.OwnerID, Reason: "副号重授", At: t0.Add(3 * time.Hour)}, validUser.PersonID, true); err != nil {
		t.Fatal(err)
	}
	if err := pg.WithSystemTxOptions(simCtx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		return tx.Exec(`UPDATE person_channel_identity SET version = version + 1 WHERE channel = ? AND external_user_id = ?`, acc2.Channel, acc2.ExternalUserID).Error
	}); err != nil {
		t.Fatal(err)
	}
	if claim, err := store.Growth.ClaimPhase1Job(simCtx, "w-multi-check-ver", 90*time.Second); err != nil || claim != nil {
		t.Fatalf("多来源之一绑定版本不匹配时 ClaimPhase1Job 必须拒认领: claim=%+v err=%v", claim, err)
	}

	// 4. Phase 2 撤权保护：已提取私聊作业在 Phase 2 前撤权 -> ListReadyPhase2Scopes / ListPendingExtractions 均排除，Commit 拒绝消费并回滚
	p2RevUser := createPrivUser("私聊Phase2撤权用户C", true)
	recordPrivExp(p2RevUser, "exp-p2-rev", t0)
	if err := store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, t0), c.GrowthExtractionJob{
		ID:                  "job-p2-rev",
		OwnerPersonID:       p2RevUser.PersonID,
		Scope:               event.ScopeUserPrivate,
		WindowStart:         t0,
		WindowEnd:           t0,
		SourceExperienceIDs: []string{"exp-p2-rev"},
		Status:              c.GrowthJobExtracted,
		RawPayload:          "待巩固私聊",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, p.Change{Account: p2RevUser.Account, Version: p2RevUser.Version, Operator: p.OwnerID, Reason: "Phase2前撤权", At: t0.Add(4 * time.Hour)}, p2RevUser.PersonID, false); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.Growth.ListPendingExtractions(pg.WithSimNow(ctx, t0.Add(30*time.Hour)), p2RevUser.PersonID, c.PrivateDMScope(p2RevUser.PersonID), 10); err != nil || len(pending) != 0 {
		t.Fatalf("撤权后 ListPendingExtractions 必须排除该私聊作业: pending=%+v err=%v", pending, err)
	}
	p2RevLease, err := store.Growth.AcquirePhase2Lease(pg.WithSimNow(ctx, t0.Add(30*time.Hour)), p2RevUser.PersonID, c.PrivateDMScope(p2RevUser.PersonID), "w-p2-rev", 90*time.Second)
	if err != nil || p2RevLease == nil {
		t.Fatalf("获取测试租约失败: %+v %v", p2RevLease, err)
	}
	if err := store.Growth.CommitPhase2Consolidation(pg.WithSimNow(ctx, t0.Add(30*time.Hour)), p2RevUser.PersonID, c.PrivateDMScope(p2RevUser.PersonID), p2RevLease.FencingToken, p2RevLease.OwnershipToken, []string{"job-p2-rev"}, []c.PersonaLedgerEntry{{
		ID:             "pl-rev-should-rollback",
		OwnerPersonID:  p2RevUser.PersonID,
		Scope:          event.ScopeUserPrivate,
		Layer:          c.LayerL3Relation,
		CanonicalKey:   "rel.rev",
		TargetPersonID: p2RevUser.PersonID,
		Statement:      "撤权后严禁消费落盘",
	}}); !errors.Is(err, c.ErrGrowthConsumeMismatch) {
		t.Fatalf("撤权后 CommitPhase2Consolidation 必须拒绝消费并整笔回滚，实际: %v", err)
	}

	// === 反例 B：ListReadyPhase2Scopes 在 LIMIT 前过滤冷却、退避与未达阈值作用域，防前序未就绪饿死后续 ===
	seedReadyScope := func(tag string, count int, age time.Duration) p.ChannelIdentity {
		t.Helper()
		u := createPrivUser("就绪过滤_"+tag, true)
		for i := 0; i < count; i++ {
			ts := now.Add(-age + time.Duration(i)*time.Minute)
			expID := fmt.Sprintf("exp-rs-%s-%d", tag, i)
			recordPrivExp(u, expID, ts)
			if err := store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, ts), c.GrowthExtractionJob{
				ID:                  fmt.Sprintf("job-rs-%s-%d", tag, i),
				OwnerPersonID:       u.PersonID,
				Scope:               event.ScopeUserPrivate,
				WindowStart:         ts,
				WindowEnd:           ts,
				SourceExperienceIDs: []string{expID},
				Status:              c.GrowthJobExtracted,
				RawPayload:          "就绪过滤测试",
			}); err != nil {
				t.Fatal(err)
			}
		}
		return u
	}
	uCool := seedReadyScope("a_cool", 5, 2*time.Hour)
	uBackoff := seedReadyScope("b_backoff", 5, 2*time.Hour)
	_ = seedReadyScope("c_below", 2, 10*time.Minute)
	uReady := seedReadyScope("z_ready", 5, time.Hour)

	if err := pg.WithSystemTxOptions(simCtx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		if err := tx.Exec(`
			INSERT INTO growth_consolidation_leases (owner_person_id, consolidation_scope, scope, status, last_consolidated_at)
			VALUES (?, ?, 'user_private', 'idle', ?)`,
			uCool.PersonID, c.PrivateDMScope(uCool.PersonID), now.Add(-time.Hour),
		).Error; err != nil {
			return err
		}
		return tx.Exec(`
			INSERT INTO growth_consolidation_leases (owner_person_id, consolidation_scope, scope, status, consecutive_failures, next_retry_at)
			VALUES (?, ?, 'user_private', 'backoff', 1, ?)`,
			uBackoff.PersonID, c.PrivateDMScope(uBackoff.PersonID), now.Add(20*time.Minute),
		).Error
	}); err != nil {
		t.Fatalf("设置冷却与退避租约失败: %v", err)
	}

	readyScopes, err := store.Growth.ListReadyPhase2Scopes(simCtx, 1)
	if err != nil {
		t.Fatalf("ListReadyPhase2Scopes(limit=1) 失败: %v", err)
	}
	if len(readyScopes) != 1 || readyScopes[0].ConsolidationScope != c.PrivateDMScope(uReady.PersonID) {
		t.Fatalf("LIMIT=1 应排除冷却/退避/未达阈值/撤权作用域并命中唯一就绪的 z_ready(%s)，实际: %+v", uReady.PersonID, readyScopes)
	}

	// 推进虚拟时钟超过退避时间 +21m 后，uBackoff 应变为就绪并按最早提取时间优先出现
	readyAfterBackoff, err := store.Growth.ListReadyPhase2Scopes(pg.WithSimNow(ctx, now.Add(21*time.Minute)), 10)
	if err != nil {
		t.Fatalf("退避到期后 ListReadyPhase2Scopes 失败: %v", err)
	}
	if len(readyAfterBackoff) != 2 || readyAfterBackoff[0].ConsolidationScope != c.PrivateDMScope(uBackoff.PersonID) {
		t.Fatalf("退避到期后应返回 uBackoff 与 uReady 共 2 个就绪作用域，实际: %+v", readyAfterBackoff)
	}

	// === 反例 C：原失败批次全部因撤权失效时按租约 CAS 清零失败计数并重调度，新健康批次首次失败不转死信 ===
	uRetryOwner := createPrivUser("重试清零主号", true)
	accRetrySub := p.Account{Channel: event.ChannelDM, ExternalUserID: "重试清零副号"}
	identRetrySub, err := shadow.ResolveOrCreate(ctx, accRetrySub)
	if err != nil {
		t.Fatal(err)
	}
	identRetrySub, err = shadow.Bind(ctx, p.Change{Account: accRetrySub, Version: identRetrySub.Version, Operator: p.OwnerID, Reason: "副号同主体授权", At: t0}, uRetryOwner.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	revRetryJobIDs := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		ts := now.Add(-2*time.Hour + time.Duration(i)*time.Minute)
		expID := fmt.Sprintf("exp-retry-rev-%d", i)
		recordPrivExp(identRetrySub, expID, ts)
		jid := fmt.Sprintf("job-retry-rev-%d", i)
		revRetryJobIDs = append(revRetryJobIDs, jid)
		if err := store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, ts), c.GrowthExtractionJob{
			ID:                  jid,
			OwnerPersonID:       uRetryOwner.PersonID,
			Scope:               event.ScopeUserPrivate,
			WindowStart:         ts,
			WindowEnd:           ts,
			SourceExperienceIDs: []string{expID},
			Status:              c.GrowthJobExtracted,
			RawPayload:          "将被撤权的原失败批次",
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		ts := now.Add(-time.Hour + time.Duration(i)*time.Minute)
		expID := fmt.Sprintf("exp-retry-ok-%d", i)
		recordPrivExp(uRetryOwner, expID, ts)
		if err := store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, ts), c.GrowthExtractionJob{
			ID:                  fmt.Sprintf("job-retry-ok-%d", i),
			OwnerPersonID:       uRetryOwner.PersonID,
			Scope:               event.ScopeUserPrivate,
			WindowStart:         ts,
			WindowEnd:           ts,
			SourceExperienceIDs: []string{expID},
			Status:              c.GrowthJobExtracted,
			RawPayload:          "同主体合法健康批次",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 预置租约处于第 3 次失败后到期退避状态（retry_job_ids 指向副号批次），随后撤权副号使原失败批次全部失效
	retryScope := c.PrivateDMScope(uRetryOwner.PersonID)
	if err := pg.WithSystemTxOptions(simCtx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		return tx.Exec(`
			INSERT INTO growth_consolidation_leases (
				owner_person_id, consolidation_scope, scope, status, consecutive_failures, next_retry_at, dead_letter_payload
			) VALUES (?, ?, 'user_private', 'backoff', 3, ?, ?::jsonb)`,
			uRetryOwner.PersonID, retryScope, now.Add(-time.Minute),
			fmt.Sprintf(`{"retry_job_ids":["%s"]}`, strings.Join(revRetryJobIDs, `","`)),
		).Error
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, p.Change{Account: accRetrySub, Version: identRetrySub.Version, Operator: p.OwnerID, Reason: "撤权副号使原失败批次失效", At: now.Add(-time.Minute)}, uRetryOwner.PersonID, false); err != nil {
		t.Fatal(err)
	}

	boomPG := errors.New("pg_transient_failure")
	svcReset := growth.NewService(growth.Config{
		WorkerID: "pg-retry-reset-worker",
		Clock:    func() time.Time { return now },
	}, store.Growth, nil, failingConsolidator{err: boomPG}, nil, nil)

	// 首次运行：精确按 ID 复查确认原批次全部失效 -> CAS 清零失败计数并释放租约
	outReset, err := svcReset.RunPhase2Once(simCtx, uRetryOwner.PersonID, retryScope)
	if err != nil || outReset.Reason != "retry_batch_invalidated_reset" {
		t.Fatalf("原失败批次撤权失效后应清零失败计数并重调度，实际 out=%+v err=%v", outReset, err)
	}
	// 第二次运行：新健康批次首次失败只能进入退避（consecutive_failures=1），绝不得继承旧计数=3 立刻死信
	outFreshFail, err := svcReset.RunPhase2Once(simCtx, uRetryOwner.PersonID, retryScope)
	if !errors.Is(err, boomPG) || outFreshFail.DeadLetter {
		t.Fatalf("清零后新健康批次首次失败不得直接转死信，实际 out=%+v err=%v", outFreshFail, err)
	}
	var failCountAfter int
	if err := pg.WithGrowthTx(simCtx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT consecutive_failures FROM growth_consolidation_leases WHERE owner_person_id = ? AND consolidation_scope = ?`, uRetryOwner.PersonID, retryScope).Row().Scan(&failCountAfter)
	}); err != nil || failCountAfter != 1 {
		t.Fatalf("新健康批次首次失败后 consecutive_failures 应为 1，实际 %d err=%v", failCountAfter, err)
	}
	// 校验 ResetPhase2LeaseFailures 对错 fencing_token 拒绝
	if err := store.Growth.ResetPhase2LeaseFailures(simCtx, uRetryOwner.PersonID, retryScope, 9999, "wrong-owner"); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("错 fencing_token 调用 ResetPhase2LeaseFailures 必须返回 ErrFencingTokenMismatch，实际: %v", err)
	}
}
