package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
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

func openSingleConnIsolatedPGForRLS(t *testing.T) (*pg.Store, *pg.ShadowStore) {
	t.Helper()
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过原生 PG17 FORCE RLS 集成测试")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	admin, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	schema := "rls_guard_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("创建隔离 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_ = admin.DB.WithContext(cleanCtx).Exec("DROP SCHEMA " + schema + " CASCADE").Error
	})

	sep := " "
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		if strings.Contains(dsn, "?") {
			sep = "&"
		} else {
			sep = "?"
		}
		dsn = dsn + sep + "search_path=" + schema + ",public"
	} else {
		dsn = dsn + " search_path=" + schema + ",public"
	}

	// 单连接池强制复用同一物理连接，严测跨租户零串味。
	store, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{MaxOpen: 1, MaxIdle: 1})
	if err != nil {
		t.Fatalf("打开单连接隔离库失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := pg.Migrate(ctx, store.DB); err != nil {
		t.Fatalf("迁移 0001..0018 失败: %v", err)
	}
	if err := pg.Migrate(ctx, store.DB); err != nil {
		t.Fatalf("重复迁移 0018 应幂等通过: %v", err)
	}
	return store, pg.NewShadowStore(store.DB)
}

func TestPG17ForceRLSCompanionAppFailClosedAndZeroBleed(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	// 1. 核验 companion_app 角色属性与三张表 ENABLE + FORCE ROW LEVEL SECURITY
	var rolSuper, rolBypass, rolCreateDB, rolCreateRole, rolCanLogin, rolInherit bool
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT rolsuper, rolbypassrls, rolcreatedb, rolcreaterole, rolcanlogin, rolinherit
		FROM pg_roles WHERE rolname = 'companion_app'`).Row().Scan(
		&rolSuper, &rolBypass, &rolCreateDB, &rolCreateRole, &rolCanLogin, &rolInherit,
	); err != nil {
		t.Fatalf("查询 companion_app 角色失败: %v", err)
	}
	if rolSuper || rolBypass || rolCreateDB || rolCreateRole || rolCanLogin || rolInherit {
		t.Fatalf("companion_app 权限过大: super=%v bypass=%v createdb=%v createrole=%v login=%v inherit=%v",
			rolSuper, rolBypass, rolCreateDB, rolCreateRole, rolCanLogin, rolInherit)
	}

	for _, tbl := range []string{"cog_experience", "cog_state_edge", "cog_commitment"} {
		var rlsEnabled, rlsForced bool
		if err := store.DB.WithContext(ctx).Raw(`
			SELECT c.relrowsecurity, c.relforcerowsecurity
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relname = ?`, tbl).Row().Scan(&rlsEnabled, &rlsForced); err != nil {
			t.Fatalf("查询 %s RLS 状态失败: %v", tbl, err)
		}
		if !rlsEnabled || !rlsForced {
			t.Fatalf("表 %s 未开启 ENABLE+FORCE RLS: enabled=%v forced=%v", tbl, rlsEnabled, rlsForced)
		}
	}

	// 核验 companion_app 仅拥有 SELECT 策略且不包含 system_context 旁路
	var badPolicyCount int
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT count(*) FROM pg_policies
		WHERE schemaname = current_schema()
		  AND tablename IN ('cog_experience', 'cog_state_edge', 'cog_commitment')
		  AND 'companion_app' = ANY(roles)
		  AND (cmd <> 'SELECT' OR coalesce(qual, '') ILIKE '%system_context%')`).Row().Scan(&badPolicyCount); err != nil {
		t.Fatalf("核验 companion_app 策略失败: %v", err)
	}
	if badPolicyCount != 0 {
		t.Fatalf("companion_app 存在违规写策略或系统旁路: %d", badPolicyCount)
	}

	// 2. 写入多主体、全四层（public/room/user_private/system）测试数据（使用真实中文网名）
	azheAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "熬夜冠军阿哲"}
	laodanAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "烤冷面加俩蛋"}
	nananAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "晚风吹过南岸"}
	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "直播间掌柜"}

	azhe, err := shadow.ResolveOrCreate(ctx, azheAcc)
	if err != nil {
		t.Fatalf("创建阿哲身份失败: %v", err)
	}
	azhe, err = shadow.Bind(ctx, p.Change{Account: azheAcc, Version: azhe.Version, Operator: p.OwnerID, Reason: "开启私聊授权", At: now}, azhe.PersonID, true)
	if err != nil {
		t.Fatalf("授权阿哲私聊失败: %v", err)
	}

	laodan, err := shadow.ResolveOrCreate(ctx, laodanAcc)
	if err != nil {
		t.Fatalf("创建烤冷面身份失败: %v", err)
	}
	laodan, err = shadow.Bind(ctx, p.Change{Account: laodanAcc, Version: laodan.Version, Operator: p.OwnerID, Reason: "开启私聊授权", At: now}, laodan.PersonID, true)
	if err != nil {
		t.Fatalf("授权烤冷面私聊失败: %v", err)
	}

	// 晚风吹过南岸保持未授权私聊（allow_private_channel = false）
	nanan, err := shadow.ResolveOrCreate(ctx, nananAcc)
	if err != nil {
		t.Fatalf("创建南岸身份失败: %v", err)
	}

	owner, err := shadow.ResolveOrCreate(ctx, ownerAcc)
	if err != nil {
		t.Fatalf("创建主人通道身份失败: %v", err)
	}
	owner, err = shadow.Bind(ctx, p.Change{Account: ownerAcc, Version: owner.Version, Operator: p.OwnerID, Reason: "绑定主人", At: now}, p.OwnerID, true)
	if err != nil {
		t.Fatalf("绑定主人失败: %v", err)
	}

	seedRecord := func(ident p.ChannelIdentity, id string, seq int64, access p.Access, body, slot, summary, actionSummary string) {
		t.Helper()
		ev := c.ExperienceEvent{
			ID: id, SourceEventID: "src-" + id, SourceSeq: seq, OccurredAt: now.Add(time.Duration(seq) * time.Minute),
			Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
			Access: access, EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: body,
		}
		if err := shadow.RecordExperience(ctx, ev); err != nil {
			t.Fatalf("写入经历 %s 失败: %v", id, err)
		}
		if _, err := shadow.PutState(ctx, c.StateInput{
			Origin: c.OriginOf(ev), SlotKey: slot, Tier: "stable_profile", CardinalityMode: "exclusive",
			ValueJSON: fmt.Sprintf("%q", summary), SummaryText: summary, Confidence: 1,
		}); err != nil {
			t.Fatalf("写入状态边 %s 失败: %v", id, err)
		}
		if _, err := shadow.PutCommitment(ctx, c.CommitmentInput{
			Origin: c.OriginOf(ev), Final: true, Debtor: "agent", Creditor: "user",
			ActionSummary: actionSummary, CapabilityTag: "conversation",
			IdempotencyKey: "idem-" + id, DueAt: now.Add(2 * time.Hour),
		}); err != nil {
			t.Fatalf("写入承诺 %s 失败: %v", id, err)
		}
	}

	seedRecord(azhe, "exp-azhe-priv", 1, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: azhe.PersonID},
		"阿哲私密备忘：最近在准备考研复试", "study.goal", "准备考研复试", "督促背单词")
	seedRecord(laodan, "exp-laodan-priv", 2, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: laodan.PersonID},
		"烤冷面私密备忘：下周去成都出差", "travel.plan", "下周去成都出差", "记住带充电宝")
	seedRecord(nanan, "exp-nanan-priv", 3, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: nanan.PersonID},
		"南岸未授权私密备忘：密码箱在书柜底层", "home.note", "书柜底层收纳", "整理书柜")
	seedRecord(nanan, "exp-room-901", 4, p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:90101"},
		"南岸在夜宵群说今天想吃生煎包", "food.room", "群里约生煎包", "群内分享宵夜菜单")
	seedRecord(azhe, "exp-room-902", 5, p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:90202"},
		"阿哲在游戏群约晚上开黑", "game.room", "游戏群晚上开黑", "群内准时集合")
	seedRecord(azhe, "exp-public-1", 6, p.Access{Scope: event.ScopePublic},
		"公屏闲聊：今晚月色不错", "chat.public", "喜欢晴朗夜空", "公屏一起打卡")
	seedRecord(owner, "exp-system-1", 7, p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID},
		"系统内部维护日志：夜间检修窗口", "sys.maint", "夜间维护窗口", "核对夜间任务")

	// 3. SET LOCAL ROLE companion_app 未设任何 app.* 上下文：四层均 fail-closed 返回 0 行
	err = store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return err
		}
		for _, tbl := range []string{"cog_experience", "cog_state_edge", "cog_commitment"} {
			var n int
			if err := tx.Raw("SELECT count(*) FROM " + tbl).Row().Scan(&n); err != nil {
				return fmt.Errorf("未设上下文查询 %s 失败: %w", tbl, err)
			}
			if n != 0 {
				t.Fatalf("未设上下文时 %s 应 fail-closed 返回 0 行，实际 %d", tbl, n)
			}
		}
		// companion_app 即使主动设置 app.system_context='shadow_write' 也不得绕过 RLS
		if err := tx.Exec("SELECT set_config('app.system_context', 'shadow_write', true)").Error; err != nil {
			return err
		}
		for _, tbl := range []string{"cog_experience", "cog_state_edge", "cog_commitment"} {
			var n int
			if err := tx.Raw("SELECT count(*) FROM " + tbl).Row().Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Fatalf("companion_app 设置 system_context 后 %s 不得返回行，实际 %d", tbl, n)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("未设上下文 RLS 验证事务失败: %v", err)
	}

	// companion_app 不得拥有写权限（独立事务避免 42501 中止事务影响前面断言）
	writeErr := store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return err
		}
		return tx.Exec("DELETE FROM cog_experience").Error
	})
	var pgErr *pgconn.PgError
	if !errors.As(writeErr, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("companion_app DELETE 应被权限拒绝 (42501)，实际: %v", writeErr)
	}

	// 4. 哪怕直接 SELECT 绕过应用层 WHERE，跨主体/未授权 user_private/跨房间/system 全部被 RLS 拦截
	azheAud := p.Audience{Account: azheAcc, PersonID: azhe.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}
	laodanAud := p.Audience{Account: laodanAcc, PersonID: laodan.PersonID, ThreadID: "qq:bot:private:laodan", IsPrivate: true, AllowPrivateChannel: true}
	nananUnauthAud := p.Audience{Account: nananAcc, PersonID: nanan.PersonID, ThreadID: "qq:bot:private:nanan", IsPrivate: true, AllowPrivateChannel: true}
	groupForgedAud := p.Audience{Account: azheAcc, PersonID: azhe.PersonID, ThreadID: "qq:group:90101", IsPrivate: true, AllowPrivateChannel: true}
	ownerAud := p.Audience{Account: ownerAcc, PersonID: p.OwnerID, ThreadID: "dm:fish:owner", IsPrivate: true, AllowPrivateChannel: true}

	assertRawIDs := func(name string, aud p.Audience, wantExpIDs []string) int {
		t.Helper()
		var pid int
		err := shadow.WithScopedTx(ctx, aud, func(tx *gorm.DB) error {
			if err := tx.Raw("SELECT pg_backend_pid()").Row().Scan(&pid); err != nil {
				return err
			}
			for _, tbl := range []string{"cog_experience", "cog_state_edge", "cog_commitment"} {
				var rows []string
				col := "id"
				if tbl != "cog_experience" {
					col = "source_experience_id"
				}
				// 刻意不加任何应用层 WHERE，完全依赖 PG FORCE RLS 拦截
				if err := tx.Raw("SELECT " + col + " FROM " + tbl + " ORDER BY " + col).Scan(&rows).Error; err != nil {
					return err
				}
				if strings.Join(rows, ",") != strings.Join(wantExpIDs, ",") {
					t.Fatalf("[%s] 裸 SELECT %s 期望=%v 实际=%v", name, tbl, wantExpIDs, rows)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("[%s] WithScopedTx 失败: %v", name, err)
		}
		return pid
	}

	// 单连接池连续多笔不同主体事务：必须复用同一 backend PID 且零串味
	pid1 := assertRawIDs("阿哲授权私聊", azheAud, []string{"exp-azhe-priv", "exp-public-1"})
	pid2 := assertRawIDs("烤冷面授权私聊", laodanAud, []string{"exp-laodan-priv", "exp-public-1"})
	pid3 := assertRawIDs("南岸未授权私聊被降级", nananUnauthAud, []string{"exp-public-1"})
	pid4 := assertRawIDs("QQ群伪造私聊不得提权", groupForgedAud, []string{"exp-public-1", "exp-room-901"})
	pid5 := assertRawIDs("主人授权私聊可见system但不可见他人私密", ownerAud, []string{"exp-public-1", "exp-system-1"})
	if pid1 != pid2 || pid2 != pid3 || pid3 != pid4 || pid4 != pid5 {
		t.Fatalf("单连接池测试期望复用同一 backend PID，实际: %d %d %d %d %d", pid1, pid2, pid3, pid4, pid5)
	}

	// 事务提交后，同一连接上的 app.* GUC 必须自动清空（无连接级残留）
	var leakedPerson, leakedScope, leakedPriv string
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT coalesce(current_setting('app.person_id', true), ''),
		       coalesce(current_setting('app.scope', true), ''),
		       coalesce(current_setting('app.private_verified', true), '')`).Row().Scan(&leakedPerson, &leakedScope, &leakedPriv); err != nil {
		t.Fatalf("读取提交后连接 GUC 失败: %v", err)
	}
	if leakedPerson != "" || leakedScope != "" || leakedPriv != "" {
		t.Fatalf("事务结束后发现连接级 GUC 串味残留: person=%q scope=%q priv=%q", leakedPerson, leakedScope, leakedPriv)
	}

	// 再次直接 SET LOCAL ROLE companion_app 而不注入上下文，仍必须返回 0 行
	err = store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return err
		}
		var n int
		if err := tx.Raw("SELECT count(*) FROM cog_experience").Row().Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("复用连接后未设上下文应仍返回 0 行，实际 %d", n)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("复用连接零串味复核失败: %v", err)
	}
}

func TestPG17ForceRLSNonSuperuserOwnerBoundary(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)

	acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "加班续命小周"}
	ident, err := shadow.ResolveOrCreate(ctx, acc)
	if err != nil {
		t.Fatalf("创建小周身份失败: %v", err)
	}
	ev := c.ExperienceEvent{
		ID: "exp-zhou-1", SourceEventID: "src-zhou-1", SourceSeq: 1, OccurredAt: now,
		Original: acc, PersonID: ident.PersonID, BindingVersion: ident.Version,
		Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: ident.PersonID},
		EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
		SourceType: c.UserClaim, Status: c.Active, Body: "小周的私有日程",
	}
	if err := shadow.RecordExperience(ctx, ev); err != nil {
		t.Fatalf("写入小周经历失败: %v", err)
	}

	// 在回滚事务内验证：当表所有者为非超级用户（NOSUPERUSER NOBYPASSRLS）时，
	// FORCE ROW LEVEL SECURITY 对表所有者同样生效——未设 app.system_context 时返回 0 行，
	// 仅在受控事务局部 app.system_context='shadow_write' 下才可见。
	ownerRole := fmt.Sprintf("rmf_owner_probe_%d", time.Now().UnixNano())
	var curSchema string
	if err := store.DB.WithContext(ctx).Raw("SELECT current_schema()").Row().Scan(&curSchema); err != nil {
		t.Fatalf("读取 current_schema 失败: %v", err)
	}
	err = store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(fmt.Sprintf("CREATE ROLE %s NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS", ownerRole)).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf("GRANT USAGE ON SCHEMA %s TO %s", curSchema, ownerRole)).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf("ALTER TABLE %s.cog_experience OWNER TO %s", curSchema, ownerRole)).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(
			"CREATE POLICY probe_owner_system ON %s.cog_experience FOR ALL TO %s USING (NULLIF(current_setting('app.system_context', true), '') = 'shadow_write') WITH CHECK (NULLIF(current_setting('app.system_context', true), '') = 'shadow_write')",
			curSchema, ownerRole,
		)).Error; err != nil {
			return err
		}
		if err := tx.Exec("SET LOCAL ROLE " + ownerRole).Error; err != nil {
			return err
		}
		var withoutCtx int
		if err := tx.Raw("SELECT count(*) FROM cog_experience").Row().Scan(&withoutCtx); err != nil {
			return err
		}
		if withoutCtx != 0 {
			t.Fatalf("FORCE RLS 下非超管表所有者未设 system_context 应返回 0 行，实际 %d", withoutCtx)
		}
		if err := tx.Exec("SELECT set_config('app.system_context', 'shadow_write', true)").Error; err != nil {
			return err
		}
		var withCtx int
		if err := tx.Raw("SELECT count(*) FROM cog_experience").Row().Scan(&withCtx); err != nil {
			return err
		}
		if withCtx != 1 {
			t.Fatalf("非超管表所有者设置 shadow_write 后应可见 1 行，实际 %d", withCtx)
		}
		return errors.New("rollback_probe")
	})
	if err == nil || err.Error() != "rollback_probe" {
		t.Fatalf("非超管表所有者 FORCE RLS 探针异常: %v", err)
	}
}

func TestPG17ForceRLSExplainAnalyzeIndexPreservation(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	azheAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "熬夜冠军阿哲"}
	azhe, err := shadow.ResolveOrCreate(ctx, azheAcc)
	if err != nil {
		t.Fatalf("创建阿哲身份失败: %v", err)
	}
	azhe, err = shadow.Bind(ctx, p.Change{Account: azheAcc, Version: azhe.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, azhe.PersonID, true)
	if err != nil {
		t.Fatalf("授权阿哲失败: %v", err)
	}

	laodanAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "烤冷面加俩蛋"}
	laodan, err := shadow.ResolveOrCreate(ctx, laodanAcc)
	if err != nil {
		t.Fatalf("创建烤冷面身份失败: %v", err)
	}
	laodan, err = shadow.Bind(ctx, p.Change{Account: laodanAcc, Version: laodan.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, laodan.PersonID, true)
	if err != nil {
		t.Fatalf("授权烤冷面失败: %v", err)
	}

	// 批量填充足够多行，配合 VACUUM ANALYZE 刷空 GIN pending list，验证 FORCE RLS 下局部索引与 pg_trgm 索引真实执行计划
	var seq int64
	for i := range 60 {
		seq++
		ident := azhe
		body := fmt.Sprintf("阿哲日常学习记录第%03d条：复习线性代数与英语阅读", i)
		if i == 30 {
			body = "阿哲特别想吃巷口那家烤冷面加俩蛋配冰红茶"
		}
		if i%2 == 1 {
			ident = laodan
			body = fmt.Sprintf("烤冷面日常记录第%03d条：今天去公园散步拍晚霞", i)
		}
		ev := c.ExperienceEvent{
			ID: fmt.Sprintf("exp-plan-%03d", seq), SourceEventID: fmt.Sprintf("src-plan-%03d", seq), SourceSeq: seq,
			OccurredAt: now.Add(-time.Duration(900-i) * time.Minute),
			Original:   ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
			Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: ident.PersonID},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: body,
		}
		if err := shadow.RecordExperience(ctx, ev); err != nil {
			t.Fatalf("填充经历 %d 失败: %v", seq, err)
		}
		if _, err := shadow.PutState(ctx, c.StateInput{
			Origin: c.OriginOf(ev), SlotKey: fmt.Sprintf("pref.item_%02d", i),
			Tier: "stable_profile", CardinalityMode: "exclusive",
			ValueJSON: fmt.Sprintf(`"值%02d"`, i), SummaryText: fmt.Sprintf("偏好%02d", i), Confidence: 1,
		}); err != nil {
			t.Fatalf("填充状态边 %d 失败: %v", i, err)
		}
		due := now.Add(time.Duration(i+1) * time.Hour)
		if _, err := shadow.PutCommitment(ctx, c.CommitmentInput{
			Origin: c.OriginOf(ev), Final: true, Debtor: "agent", Creditor: "user",
			ActionSummary: "喝水", CapabilityTag: "reminder",
			DeliveryThread: "qq:bot:private:azhe", DueAt: due, RemindAt: due,
			IdempotencyKey: fmt.Sprintf("plan-rem-%03d", i),
		}); err != nil {
			t.Fatalf("填充承诺 %d 失败: %v", i, err)
		}
	}
	// 追加 1200 条合成经历（毫秒级批量写入），确保表行数足够触发 GIN pg_trgm 与局部索引成本优势
	if err := store.DB.WithContext(ctx).Exec(`
		INSERT INTO cog_experience(
			id, source_event_id, source_seq, original_channel, external_user_id, person_id, binding_version,
			scope, owner_person_id, thread_id, channel, authenticity, veracity, source_type, status, receipt_id, supersedes_id, body, occurred_at
		)
		SELECT
			'exp-bulk-' || g, 'src-bulk-' || g, 1000 + g,
			CASE WHEN g % 2 = 0 THEN ? ELSE ? END,
			CASE WHEN g % 2 = 0 THEN ? ELSE ? END,
			CASE WHEN g % 2 = 0 THEN ? ELSE ? END,
			CASE WHEN g % 2 = 0 THEN ?::bigint ELSE ?::bigint END,
			'user_private',
			CASE WHEN g % 2 = 0 THEN ? ELSE ? END,
			'', '', 'recorded_inbound', 'unverified_claim', 'user_claim', 'active', '', '',
			CASE WHEN g % 2 = 0 THEN '阿哲日常流水第' || g || '条：整理笔记准备模拟考试' ELSE '烤冷面日常流水第' || g || '条：散步打卡看夕阳' END,
			?::timestamptz - (g || ' minutes')::interval
		FROM generate_series(1, 1200) AS g`,
		azhe.Channel, laodan.Channel,
		azhe.ExternalUserID, laodan.ExternalUserID,
		azhe.PersonID, laodan.PersonID,
		azhe.Version, laodan.Version,
		azhe.PersonID, laodan.PersonID,
		now,
	).Error; err != nil {
		t.Fatalf("批量填充经历失败: %v", err)
	}

	if err := store.DB.WithContext(ctx).Exec("VACUUM ANALYZE cog_experience, cog_state_edge, cog_commitment").Error; err != nil {
		t.Fatalf("VACUUM ANALYZE 失败: %v", err)
	}

	azheAud := p.Audience{Account: azheAcc, PersonID: azhe.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}

	explain := func(tx *gorm.DB, query string, args ...any) string {
		t.Helper()
		rows, err := tx.Raw("EXPLAIN (ANALYZE, FORMAT TEXT) "+query, args...).Rows()
		if err != nil {
			t.Fatalf("EXPLAIN ANALYZE 失败: %v\nSQL: %s", err, query)
		}
		defer func() { _ = rows.Close() }()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatalf("读取计划行失败: %v", err)
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	}

	err = shadow.WithScopedTx(ctx, azheAud, func(tx *gorm.DB) error {
		// 关闭 seqscan 以显式证明索引在 FORCE RLS 策略下合法可用（不被非 LEAKPROOF 谓词阻断）
		if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
			return err
		}

		// 1. cog_experience 局部隐私时间线索引 (cog_exp_privacy_timeline)
		planTimeline := explain(tx, `
			SELECT id, body FROM cog_experience
			WHERE status = 'active' AND scope = 'user_private' AND owner_person_id = ?
			ORDER BY occurred_at DESC, source_seq DESC LIMIT 5`, azhe.PersonID)
		t.Logf("[EXPLAIN cog_exp_privacy_timeline]\n%s", planTimeline)
		if !strings.Contains(planTimeline, "cog_exp_privacy_timeline") {
			t.Fatalf("FORCE RLS 下 cog_exp_privacy_timeline 未被命中:\n%s", planTimeline)
		}

		// 2. cog_experience 主体近期局部索引 (cog_exp_person_recent)
		planRecent := explain(tx, `
			SELECT id, body FROM cog_experience
			WHERE status = 'active' AND person_id = ?
			ORDER BY occurred_at DESC, source_seq DESC LIMIT 5`, azhe.PersonID)
		t.Logf("[EXPLAIN cog_exp_person_recent]\n%s", planRecent)
		if !strings.Contains(planRecent, "cog_exp_person_recent") && !strings.Contains(planRecent, "cog_exp_privacy_timeline") {
			t.Fatalf("FORCE RLS 下 cog_exp_person_recent / cog_exp_privacy_timeline 未被命中:\n%s", planRecent)
		}

		// 3. cog_experience pg_trgm 检索在 FORCE RLS 下的真实行为：
		// PG17 将 texticlike(ILIKE)/similarity_op 标为 proleakproof=false，安全栅栏会禁止将其下推至 RLS 之前；
		// 优化器必须通过 LEAKPROOF 的 RLS 谓词命中局部索引（无 Seq Scan），先隔离出本人行再做文本过滤。
		var ilikeLeakproof, simLeakproof bool
		if err := tx.Raw(`
			SELECT
			  bool_or(proname = 'texticlike' AND proleakproof),
			  bool_or(proname = 'similarity_op' AND proleakproof)
			FROM pg_proc WHERE proname IN ('texticlike', 'similarity_op')`).Row().Scan(&ilikeLeakproof, &simLeakproof); err != nil {
			return err
		}
		planTrgm := explain(tx, `
			SELECT id, body FROM cog_experience
			WHERE status = 'active' AND body ILIKE ? ESCAPE '\'`, "%烤冷面加俩蛋%")
		t.Logf("[EXPLAIN cog_exp_trgm_under_force_rls (ilike_leakproof=%v sim_leakproof=%v)]\n%s", ilikeLeakproof, simLeakproof, planTrgm)
		if strings.Contains(planTrgm, "Seq Scan") {
			t.Fatalf("FORCE RLS 下 pg_trgm 检索退化为 Seq Scan:\n%s", planTrgm)
		}
		if ilikeLeakproof {
			if !strings.Contains(planTrgm, "cog_exp_body_trgm") {
				t.Fatalf("texticlike 为 LEAKPROOF 时应命中 cog_exp_body_trgm:\n%s", planTrgm)
			}
		} else if !strings.Contains(planTrgm, "cog_exp_privacy_timeline") && !strings.Contains(planTrgm, "cog_exp_body_trgm") {
			t.Fatalf("FORCE RLS 下 pg_trgm 检索未命中局部隐私索引或 GIN 索引:\n%s", planTrgm)
		}

		// 4. cog_state_edge 现行热路径覆盖索引 (cog_state_edge_active_lookup)
		planEdge := explain(tx, `
			SELECT id, summary_text, valid_from, valid_until, status FROM cog_state_edge
			WHERE superseded_at IS NULL AND status IN ('active', 'disputed')
			  AND person_id = ? AND scope = 'user_private' AND tier = 'stable_profile' AND slot_key = 'pref.item_02'`,
			azhe.PersonID)
		t.Logf("[EXPLAIN cog_state_edge_active_lookup]\n%s", planEdge)
		if !strings.Contains(planEdge, "cog_state_edge_active_lookup") {
			t.Fatalf("FORCE RLS 下 cog_state_edge_active_lookup 未被命中:\n%s", planEdge)
		}

		// 5. cog_commitment 主体活跃承诺索引 (cog_commitment_person_active)
		planCommit := explain(tx, `
			SELECT id, action_summary, due_at FROM cog_commitment
			WHERE person_id = ? AND scope = 'user_private' AND status = 'active'
			ORDER BY due_at LIMIT 5`, azhe.PersonID)
		t.Logf("[EXPLAIN cog_commitment_person_active]\n%s", planCommit)
		if !strings.Contains(planCommit, "cog_commitment_person_active") {
			t.Fatalf("FORCE RLS 下 cog_commitment_person_active 未被命中:\n%s", planCommit)
		}

		// 6. cog_commitment 提醒调度局部索引 (cog_commitment_due_scan)
		planDue := explain(tx, `
			SELECT id, remind_at FROM cog_commitment
			WHERE status = 'active' AND remind_at IS NOT NULL AND remind_at <= ?
			ORDER BY remind_at LIMIT 5`, now.Add(10*time.Hour))
		t.Logf("[EXPLAIN cog_commitment_due_scan]\n%s", planDue)
		if !strings.Contains(planDue, "cog_commitment_due_scan") {
			t.Fatalf("FORCE RLS 下 cog_commitment_due_scan 未被命中:\n%s", planDue)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("EXPLAIN ANALYZE 校验事务失败: %v", err)
	}

	// 额外确认 cog_exp_body_trgm GIN 索引本身完整可用（无 RLS 安全栅栏拦截的系统上下文下直接命中）
	err = store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
			return err
		}
		planGin := explain(tx, `
			SELECT id, body FROM cog_experience
			WHERE status = 'active' AND body % ?`, "烤冷面加俩蛋")
		t.Logf("[EXPLAIN cog_exp_body_trgm (direct GIN check)]\n%s", planGin)
		if !strings.Contains(planGin, "cog_exp_body_trgm") {
			t.Fatalf("cog_exp_body_trgm GIN 索引本身未被命中:\n%s", planGin)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("GIN 索引可用性校验失败: %v", err)
	}
}

func TestPG17NB1CrossAccountOverlaySplitUnderForceRLS(t *testing.T) {
	_, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)

	// 场景：阿哲的 QQ 号与 B 站私信号合户 -> QQ 号写入硬约束与争议边 -> B 站号写部分时段明确纠正（触发 Overlay 生成残段且 h.superseded_by 指向 B 站号的边）
	// -> 拆户将 B 站号拆回原主体 -> 在 FORCE RLS 下双端调用 TruthAt 均不跨主体 JOIN、零报错、零泄露。
	qqAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "熬夜冠军阿哲_QQ"}
	dmAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "熬夜冠军阿哲_DM"}

	qqID, err := shadow.ResolveOrCreate(ctx, qqAcc)
	if err != nil {
		t.Fatalf("创建 QQ 身份失败: %v", err)
	}
	qqID, err = shadow.Bind(ctx, p.Change{Account: qqAcc, Version: qqID.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, qqID.PersonID, true)
	if err != nil {
		t.Fatalf("授权 QQ 私聊失败: %v", err)
	}
	dmID, err := shadow.ResolveOrCreate(ctx, dmAcc)
	if err != nil {
		t.Fatalf("创建 DM 身份失败: %v", err)
	}
	dmID, err = shadow.Bind(ctx, p.Change{Account: dmAcc, Version: dmID.Version, Operator: p.OwnerID, Reason: "合户", At: now}, qqID.PersonID, true)
	if err != nil {
		t.Fatalf("合户失败: %v", err)
	}

	priv := p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: qqID.PersonID}
	mkExp := func(ident p.ChannelIdentity, id string, seq int64, body string) c.ExperienceEvent {
		ev := c.ExperienceEvent{
			ID: id, SourceEventID: "src-" + id, SourceSeq: seq, OccurredAt: now.Add(time.Duration(seq) * time.Minute),
			Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
			Access: priv, EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: body,
		}
		if err := shadow.RecordExperience(ctx, ev); err != nil {
			t.Fatalf("写入经历 %s 失败: %v", id, err)
		}
		return ev
	}

	eBase := mkExp(qqID, "nb1-base", 1, "阿哲对花生严重过敏")
	eConf := mkExp(qqID, "nb1-conf", 2, "阿哲开玩笑说想尝一口花生酱")
	eCorr := mkExp(dmID, "nb1-corr", 3, "阿哲在脱敏复查时段可少量测试")

	t0 := now
	t1 := now.Add(1 * time.Hour)
	t2 := now.Add(2 * time.Hour)
	t3 := now.Add(3 * time.Hour)

	if _, err := shadow.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eBase), SlotKey: "diet.allergy", Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"no_peanut"`, SummaryText: "花生过敏禁忌", Confidence: 1, StatedEffectiveTime: t0,
	}); err != nil {
		t.Fatalf("写入基础硬约束失败: %v", err)
	}
	if _, err := shadow.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eConf), SlotKey: "diet.allergy", Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"try_peanut"`, SummaryText: "想试花生酱", Confidence: 0.7, StatedEffectiveTime: t1,
	}); err != nil {
		t.Fatalf("写入冲突边失败: %v", err)
	}
	if _, err := shadow.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eCorr), SlotKey: "diet.allergy", Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"med_test"`, SummaryText: "医生监测脱敏时段", Confidence: 1,
		StatedEffectiveTime: t2, ValidUntil: t3, ExplicitCorrection: true,
	}); err != nil {
		t.Fatalf("跨账号 Overlay 纠正失败: %v", err)
	}

	// 拆户前：同一主体下，t1 处于左残段 [t0, t2)，应保留原硬约束与争议边；t2 处于纠正段 [t2, t3)，仅见纠正边
	qqAud := p.Audience{Account: qqAcc, PersonID: qqID.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}
	beforeT1, err := shadow.TruthAt(ctx, qqAud, t1)
	if err != nil {
		t.Fatalf("拆户前 TruthAt(t1) 失败: %v", err)
	}
	if len(beforeT1.Edges) != 2 {
		t.Fatalf("拆户前 t1 期望 2 条边（active+disputed），实际 %+v", beforeT1.Edges)
	}

	// 执行拆户：DM 账号拆回独立主体（dmID 的纠正边 s 迁移至新 person_id，但 h.superseded_by 仍记录 s.id）
	dmSplit, err := shadow.SplitMerged(ctx, p.Change{Account: dmAcc, Version: dmID.Version, Operator: p.OwnerID, Reason: "拆户隔离", At: now.Add(5 * time.Minute)})
	if err != nil {
		t.Fatalf("拆户失败: %v", err)
	}
	dmSplit, err = shadow.Bind(ctx, p.Change{Account: dmAcc, Version: dmSplit.Version, Operator: p.OwnerID, Reason: "恢复独立私聊授权", At: now.Add(6 * time.Minute)}, dmSplit.PersonID, true)
	if err != nil {
		t.Fatalf("恢复 DM 独立私聊授权失败: %v", err)
	}

	// 拆户后在 FORCE RLS 下：QQ 端读取 t1 不得跨主体 JOIN 至 DM 新主体的边，仅安全返回自身左残段
	afterQQ, err := shadow.TruthAt(ctx, qqAud, t1)
	if err != nil {
		t.Fatalf("拆户后 QQ 端 TruthAt(t1) 失败: %v", err)
	}
	if len(afterQQ.Edges) != 1 || afterQQ.Edges[0].Status != "active" || afterQQ.Edges[0].SummaryText != "花生过敏禁忌" {
		t.Fatalf("拆户后 QQ 端 t1 期望仅保留自身有效残段，实际 %+v", afterQQ.Edges)
	}
	// DM 端读取 t2 仅见自身脱敏时段边，t1 不得泄露 QQ 端任何信息
	dmAud := p.Audience{Account: dmAcc, PersonID: dmSplit.PersonID, ThreadID: "dm:fish:azhe", IsPrivate: true, AllowPrivateChannel: true}
	afterDMT2, err := shadow.TruthAt(ctx, dmAud, t2)
	if err != nil {
		t.Fatalf("拆户后 DM 端 TruthAt(t2) 失败: %v", err)
	}
	if len(afterDMT2.Edges) != 1 || afterDMT2.Edges[0].SummaryText != "医生监测脱敏时段" {
		t.Fatalf("拆户后 DM 端 t2 期望仅见自身边，实际 %+v", afterDMT2.Edges)
	}
	afterDMT1, err := shadow.TruthAt(ctx, dmAud, t1)
	if err != nil {
		t.Fatalf("拆户后 DM 端 TruthAt(t1) 失败: %v", err)
	}
	if len(afterDMT1.Edges) != 0 {
		t.Fatalf("拆户后 DM 端 t1 不得泄露 QQ 端状态，实际 %+v", afterDMT1.Edges)
	}
}

// 确保 sql 包引用用于隔离级别声明检查
var _ = sql.LevelReadCommitted
