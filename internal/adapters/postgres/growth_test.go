package postgres_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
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

	// 1. 核验 7 张成长表存在、均开启 ENABLE+FORCE RLS 且带 hot 部分 HNSW 索引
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
	}

	for _, idxName := range []string{"idx_cog_experience_hot_hnsw", "idx_episodic_rollups_hot_hnsw"} {
		var idxDef string
		if err := store.DB.WithContext(ctx).Raw(`
			SELECT indexdef FROM pg_indexes
			WHERE schemaname = current_schema() AND indexname = ?`, idxName).Row().Scan(&idxDef); err != nil {
			t.Fatalf("查询部分 HNSW 索引 %s 失败: %v", idxName, err)
		}
		if !strings.Contains(idxDef, "hnsw") || !strings.Contains(idxDef, "storage_tier = 'hot'") {
			t.Fatalf("索引 %s 未包含 hnsw 与 storage_tier='hot' 过滤条件: %s", idxName, idxDef)
		}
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
				`INSERT INTO growth_extraction_jobs (id, owner_person_id, channel, thread_id, scope, consolidation_scope, window_start, window_end)
				 VALUES ('gj-azhe', ?, '', '', 'user_private', ?, ?, ?),
				        ('gj-laodan', ?, '', '', 'user_private', ?, ?, ?),
				        ('gj-room1', '', 'qq', 'qq:group:room1', 'room', 'global_self', ?, ?),
				        ('gj-room2', '', 'qq', 'qq:group:room2', 'room', 'global_self', ?, ?),
				        ('gj-self', '', '', '', 'self', 'global_self', ?, ?),
				        ('gj-sys', 'person:owner', '', '', 'system', 'global_self', ?, ?)`,
				[]any{azhe.PersonID, c.PrivateDMScope(azhe.PersonID), now, now, laodan.PersonID, c.PrivateDMScope(laodan.PersonID), now, now, now, now, now, now, now, now, now, now},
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
				`INSERT INTO episodic_rollups (id, owner_person_id, scope, window_start, window_end, summary_text)
				 VALUES ('er-azhe', ?, 'user_private', ?, ?, '阿哲私密摘要'),
				        ('er-laodan', ?, 'user_private', ?, ?, '烤冷面私密摘要'),
				        ('er-self', '', 'self', ?, ?, '自主经历摘要')`,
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

	// 3. 阿哲私聊受众：仅见本人 user_private + public/self，绝对看不到烤冷面私密、房间或 system
	azheAud := p.Audience{Account: azheAcc, PersonID: azhe.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}
	if err := shadow.WithScopedTx(ctx, azheAud, func(tx *gorm.DB) error {
		var jobIDs []string
		if err := tx.Raw("SELECT id FROM growth_extraction_jobs ORDER BY id").Scan(&jobIDs).Error; err != nil {
			return err
		}
		if strings.Join(jobIDs, ",") != "gj-azhe,gj-self" {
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
		if strings.Join(ledgerIDs, ",") != "pl-azhe,pl-self" {
			t.Fatalf("阿哲 persona_ledger 可见集合错误: %v", ledgerIDs)
		}
		var snapIDs []string
		if err := tx.Raw("SELECT snapshot_id FROM persona_snapshots ORDER BY snapshot_id").Scan(&snapIDs).Error; err != nil {
			return err
		}
		if strings.Join(snapIDs, ",") != "ps-azhe,ps-self" {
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
		if strings.Join(rollupIDs, ",") != "er-azhe,er-self" {
			t.Fatalf("阿哲 episodic_rollups 可见集合错误: %v", rollupIDs)
		}
		return nil
	}); err != nil {
		t.Fatalf("阿哲 RLS 隔离校验失败: %v", err)
	}

	// 4. 房间 1 受众：仅见 room1 + public/self，绝对不可见 room2、任何 user_private 或 system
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

	// 2. growth_service 允许写入非 L0 层级（如 L2_PREF）
	if err := store.Growth.InsertPersonaLedgerAsGrowth(ctx, c.PersonaLedgerEntry{
		ID:           "pl-l2-ok",
		Scope:        c.GrowthScopeSelf,
		Layer:        c.LayerL2Pref,
		CanonicalKey: "pref.tea",
		Statement:    "喜欢桂花乌龙",
	}); err != nil {
		t.Fatalf("growth_service 写入 L2_PREF 应成功: %v", err)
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
	store, _ := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	ctx0 := pg.WithSimNow(ctx, t0)

	// 1. Phase 1 入队、SKIP LOCKED 认领、90s 租约过期抢占与 fencing_token CAS
	if err := store.Growth.EnqueueExtractionJob(ctx0, c.GrowthExtractionJob{
		ID:                 "job-pg-1",
		Scope:              c.GrowthScopeSelf,
		ConsolidationScope: c.ConsolidationScopeGlobal,
		WindowStart:        t0.Add(-time.Hour),
		WindowEnd:          t0,
		RawPayload:         "今天看了一场雨后的晚霞",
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
	// 推进虚拟时钟至 +91s：Worker B 接管，fencing_token 递增为 2
	ctx91 := pg.WithSimNow(ctx, t0.Add(91*time.Second))
	claimB, err := store.Growth.ClaimPhase1Job(ctx91, "worker-b", 90*time.Second)
	if err != nil || claimB == nil || claimB.FencingToken != 2 {
		t.Fatalf("租约过期后 Worker B 应接管且 fencing_token=2: claim=%+v err=%v", claimB, err)
	}
	// 旧 Worker A 携带 fencing_token=1 写回必须被 CAS 拒绝
	res := c.GrowthExtractionResult{
		Status:       "extracted",
		Summary:      "喜欢雨后晚霞",
		Candidates:   []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.sunset", Statement: "喜欢雨后晚霞"}},
		InputTokens:  200,
		OutputTokens: 80,
	}
	if err := store.Growth.CompletePhase1Job(ctx91, "job-pg-1", claimA.FencingToken, claimA.OwnershipToken, res); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("旧 Worker A CAS 写回必须返回 ErrFencingTokenMismatch，实际: %v", err)
	}
	if err := store.Growth.CompletePhase1Job(ctx91, "job-pg-1", claimB.FencingToken, claimB.OwnershipToken, res); err != nil {
		t.Fatalf("Worker B CAS 写回失败: %v", err)
	}

	// 2. Phase 2 按 (owner_person_id, consolidation_scope) 独立单行租约、30s 续租与提交 CAS
	leaseGlobal, err := store.Growth.AcquirePhase2Lease(ctx91, "person:owner", c.ConsolidationScopeGlobal, "p2-worker-1", 90*time.Second)
	if err != nil || leaseGlobal == nil || leaseGlobal.FencingToken != 1 {
		t.Fatalf("获取 global_self 租约失败: lease=%+v err=%v", leaseGlobal, err)
	}
	// 同作用域并发抢占被拒，但私密作用域 private_dm:person:azhe 互不阻塞
	if dup, err := store.Growth.AcquirePhase2Lease(ctx91, "person:owner", c.ConsolidationScopeGlobal, "p2-worker-2", 90*time.Second); err != nil || dup != nil {
		t.Fatalf("同作用域租约持有期内不得重复获取: dup=%+v err=%v", dup, err)
	}
	leasePriv, err := store.Growth.AcquirePhase2Lease(ctx91, "person:azhe", c.PrivateDMScope("person:azhe"), "p2-worker-priv", 90*time.Second)
	if err != nil || leasePriv == nil {
		t.Fatalf("独立作用域 private_dm 租约不应被 global_self 阻塞: lease=%+v err=%v", leasePriv, err)
	}

	// 续租 30s 后 lease_until 推进，旧 token 续租被拒
	ctx121 := pg.WithSimNow(ctx, t0.Add(121*time.Second))
	renewedUntil, err := store.Growth.RenewPhase2Lease(ctx121, "person:owner", c.ConsolidationScopeGlobal, leaseGlobal.FencingToken, leaseGlobal.OwnershipToken, 90*time.Second)
	if err != nil || !renewedUntil.Equal(t0.Add(211*time.Second)) {
		t.Fatalf("续租 lease_until 异常: got=%v err=%v", renewedUntil, err)
	}
	if _, err := store.Growth.RenewPhase2Lease(ctx121, "person:owner", c.ConsolidationScopeGlobal, leaseGlobal.FencingToken-1, leaseGlobal.OwnershipToken, 90*time.Second); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("错 fencing_token 续租应被拒，实际: %v", err)
	}

	// 提交巩固（先测错 token 被拒，再测正确 token 成功消费 job 并写入 persona_ledger）
	pending, err := store.Growth.ListPendingExtractions(ctx121, "person:owner", c.ConsolidationScopeGlobal, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != "job-pg-1" {
		t.Fatalf("查询未巩固提取物失败: pending=%+v err=%v", pending, err)
	}
	entry := c.PersonaLedgerEntry{
		ID:           "pl-sunset-1",
		Scope:        c.GrowthScopeSelf,
		Layer:        c.LayerL2Pref,
		CanonicalKey: "pref.sunset",
		Statement:    "喜欢雨后晚霞",
	}
	if err := store.Growth.CommitPhase2Consolidation(ctx121, "person:owner", c.ConsolidationScopeGlobal, 999, "wrong", []string{"job-pg-1"}, []c.PersonaLedgerEntry{entry}); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("错 fencing_token 提交应返回 ErrFencingTokenMismatch，实际: %v", err)
	}
	if err := store.Growth.CommitPhase2Consolidation(ctx121, "person:owner", c.ConsolidationScopeGlobal, leaseGlobal.FencingToken, leaseGlobal.OwnershipToken, []string{"job-pg-1"}, []c.PersonaLedgerEntry{entry}); err != nil {
		t.Fatalf("Phase 2 提交失败: %v", err)
	}

	// 验证 dead_letter 后不再被认领
	if err := store.Growth.FailPhase2Lease(ctx121, "person:azhe", c.PrivateDMScope("person:azhe"), leasePriv.FencingToken, leasePriv.OwnershipToken, "poison_err", nil, true, []byte(`{"reason":"poison"}`)); err != nil {
		t.Fatalf("置 dead_letter 失败: %v", err)
	}
	if reacquired, err := store.Growth.AcquirePhase2Lease(pg.WithSimNow(ctx, t0.Add(48*time.Hour)), "person:azhe", c.PrivateDMScope("person:azhe"), "p2-worker-retry", 90*time.Second); err != nil || reacquired != nil {
		t.Fatalf("dead_letter 租约不得被重新认领: reacquired=%+v err=%v", reacquired, err)
	}
}
