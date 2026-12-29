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

	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn = dsn + sep + "search_path=" + schema + ",public"
	} else {
		dsn = dsn + " search_path=" + schema + ",public"
	}

	// 单连接池强制复用同一物理连接，严测跨租户零串味与回滚恢复。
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

func openRawIsolatedSchema(ctx context.Context, t *testing.T, prefix string) *pg.Store {
	t.Helper()
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过原生 PG17 FORCE RLS 集成测试")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	t.Cleanup(cancel)

	admin, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	schema := prefix + "_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("创建隔离 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_ = admin.DB.WithContext(cleanCtx).Exec("DROP SCHEMA " + schema + " CASCADE").Error
	})

	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn = dsn + sep + "search_path=" + schema + ",public"
	} else {
		dsn = dsn + " search_path=" + schema + ",public"
	}

	store, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{MaxOpen: 1, MaxIdle: 1})
	if err != nil {
		t.Fatalf("打开未迁移隔离 schema 失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// F1 / F1-R1 / F5: 预置不安全的同名 companion_app 角色（BYPASSRLS / LOGIN / 挂接角色成员提权）时，
// 0018 迁移必须明确失败；且所有集群级角色修改均包裹在未提交外层事务内（defer tx.Rollback()），永不污染其他会话。
func TestPG17ForceRLSRejectsUnsafeExistingCompanionRole(t *testing.T) {
	ctx := t.Context()

	runInRolledBackTx := func(t *testing.T, prefix, mutateSQL, wantErrSubstr string) {
		t.Helper()
		store := openRawIsolatedSchema(ctx, t, prefix)
		var dbName string
		if err := store.DB.WithContext(ctx).Raw("SELECT current_database()").Row().Scan(&dbName); err != nil {
			t.Fatalf("确认当前数据库名失败: %v", err)
		}
		if !strings.Contains(dbName, "_test") && !strings.Contains(dbName, "_refactor") {
			t.Fatalf("拒绝在非 _test/_refactor 数据库执行角色探针: %s", dbName)
		}

		tx := store.DB.WithContext(ctx).Begin()
		if tx.Error != nil {
			t.Fatalf("开启外层回滚事务失败: %v", tx.Error)
		}
		defer func() { _ = tx.Rollback() }()

		if err := tx.Exec(`
			DO $$ BEGIN
				IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'companion_app') THEN
					CREATE ROLE companion_app NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS;
				END IF;
			END $$;`).Error; err != nil {
			t.Fatalf("事务内初始化 companion_app 失败: %v", err)
		}
		if err := tx.Exec(mutateSQL).Error; err != nil {
			t.Fatalf("事务内注入不安全角色属性失败: %v", err)
		}

		// pg.Migrate 在已有 tx 内自动使用 SAVEPOINT，失败回滚子保存点而不提交外层角色修改。
		err := pg.Migrate(ctx, tx)
		if err == nil || !strings.Contains(err.Error(), wantErrSubstr) {
			t.Fatalf("不安全 companion_app 应被 0018 迁移拒绝（期望包含 %q），实际: %v", wantErrSubstr, err)
		}
	}

	t.Run("RejectBypassRLS", func(t *testing.T) {
		runInRolledBackTx(t, "rls_f1_bypass", "ALTER ROLE companion_app BYPASSRLS", "least-privilege attributes")
	})

	t.Run("RejectLoginRole", func(t *testing.T) {
		runInRolledBackTx(t, "rls_f1_login", "ALTER ROLE companion_app LOGIN", "least-privilege attributes")
	})

	t.Run("RejectRoleMembershipEscalation", func(t *testing.T) {
		parentRole := fmt.Sprintf("rmf_parent_probe_%d", time.Now().UnixNano())
		mutate := fmt.Sprintf("CREATE ROLE %s NOLOGIN; GRANT %s TO companion_app;", parentRole, parentRole)
		runInRolledBackTx(t, "rls_f1_member", mutate, "membership")
	})
}

func TestPG17ForceRLSCompanionAppFailClosedAndZeroBleed(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	// 1. 核验 companion_app 角色属性、无成员关系及五张表 ENABLE + FORCE ROW LEVEL SECURITY
	var rolSuper, rolBypass, rolCreateDB, rolCreateRole, rolCanLogin, rolInherit, hasMembership bool
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT r.rolsuper, r.rolbypassrls, r.rolcreatedb, r.rolcreaterole, r.rolcanlogin, r.rolinherit,
		       EXISTS(SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid)
		FROM pg_roles r WHERE r.rolname = 'companion_app'`).Row().Scan(
		&rolSuper, &rolBypass, &rolCreateDB, &rolCreateRole, &rolCanLogin, &rolInherit, &hasMembership,
	); err != nil {
		t.Fatalf("查询 companion_app 角色失败: %v", err)
	}
	if rolSuper || rolBypass || rolCreateDB || rolCreateRole || rolCanLogin || rolInherit || hasMembership {
		t.Fatalf("companion_app 权限过大: super=%v bypass=%v createdb=%v createrole=%v login=%v inherit=%v member=%v",
			rolSuper, rolBypass, rolCreateDB, rolCreateRole, rolCanLogin, rolInherit, hasMembership)
	}

	for _, tbl := range []string{"cog_experience", "cog_state_edge", "cog_commitment", "cog_unit", "person_relationship"} {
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
		  AND tablename IN ('cog_experience', 'cog_state_edge', 'cog_commitment', 'cog_unit', 'person_relationship')
		  AND 'companion_app' = ANY(roles)
		  AND (cmd <> 'SELECT' OR coalesce(qual, '') ILIKE '%system_context%')`).Row().Scan(&badPolicyCount); err != nil {
		t.Fatalf("核验 companion_app 策略失败: %v", err)
	}
	if badPolicyCount != 0 {
		t.Fatalf("companion_app 存在违规写策略或系统旁路: %d", badPolicyCount)
	}

	// 2. 写入多主体、全四层（public/room/user_private/system）测试数据（使用真实中文网名）
	azheAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "熬夜冠军阿哲"}
	azheLiveAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "熬夜冠军阿哲_直播间"}
	azheCommentAcc := p.Account{Channel: event.ChannelComment, ExternalUserID: "熬夜冠军阿哲_评论区"}
	laodanAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "烤冷面加俩蛋"}
	nananAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "晚风吹过南岸"}
	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "直播间掌柜"}
	ownerLiveAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "直播间掌柜_公屏"}

	azhe, err := shadow.ResolveOrCreate(ctx, azheAcc)
	if err != nil {
		t.Fatalf("创建阿哲身份失败: %v", err)
	}
	azhe, err = shadow.Bind(ctx, p.Change{Account: azheAcc, Version: azhe.Version, Operator: p.OwnerID, Reason: "开启私聊授权", At: now}, azhe.PersonID, true)
	if err != nil {
		t.Fatalf("授权阿哲私聊失败: %v", err)
	}
	// F3 测试前置：即便直播/评论账号被绑定到阿哲并误设 allow_private_channel=true，也绝不得获得私聊权限
	azheLive, err := shadow.ResolveOrCreate(ctx, azheLiveAcc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, p.Change{Account: azheLiveAcc, Version: azheLive.Version, Operator: p.OwnerID, Reason: "绑定公开直播号", At: now}, azhe.PersonID, true); err != nil {
		t.Fatal(err)
	}
	azheComment, err := shadow.ResolveOrCreate(ctx, azheCommentAcc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, p.Change{Account: azheCommentAcc, Version: azheComment.Version, Operator: p.OwnerID, Reason: "绑定公开评论号", At: now}, azhe.PersonID, true); err != nil {
		t.Fatal(err)
	}

	laodan, err := shadow.ResolveOrCreate(ctx, laodanAcc)
	if err != nil {
		t.Fatalf("创建烤冷面身份失败: %v", err)
	}
	laodan, err = shadow.Bind(ctx, p.Change{Account: laodanAcc, Version: laodan.Version, Operator: p.OwnerID, Reason: "开启私聊授权", At: now}, laodan.PersonID, true)
	if err != nil {
		t.Fatalf("授权烤冷面私聊失败: %v", err)
	}

	// 先以有效授权建立历史私密数据，再撤权验证读写隔离。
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
	ownerLive, err := shadow.ResolveOrCreate(ctx, ownerLiveAcc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, p.Change{Account: ownerLiveAcc, Version: ownerLive.Version, Operator: p.OwnerID, Reason: "绑定主人公开直播号", At: now}, p.OwnerID, true); err != nil {
		t.Fatal(err)
	}

	seedRecord := func(ident p.ChannelIdentity, id string, seq int64, access p.Access, body, slot, summary, actionSummary string) c.ExperienceEvent {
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
		return ev
	}

	azhePrivExp := seedRecord(azhe, "exp-azhe-priv", 1, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: azhe.PersonID},
		"阿哲私密备忘：最近在准备考研复试", "study.goal", "准备考研复试", "督促背单词")
	laodanPrivExp := seedRecord(laodan, "exp-laodan-priv", 2, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: laodan.PersonID},
		"烤冷面私密备忘：下周去成都出差", "travel.plan", "下周去成都出差", "记住带充电宝")
	setPrivate := func(allow bool) {
		t.Helper()
		next, err := shadow.Bind(ctx, p.Change{Account: nananAcc, Version: nanan.Version, Operator: p.OwnerID, Reason: "验证私聊撤权", At: now}, nanan.PersonID, allow)
		if err != nil || next.AllowPrivateChannel != allow || next.PersonID != nanan.PersonID {
			t.Fatalf("切换私聊授权到 %t 失败: %v", allow, err)
		}
		nanan = next
	}
	setPrivate(true)
	history := seedRecord(nanan, "exp-nanan-priv", 3, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: nanan.PersonID},
		"南岸未授权私密备忘：密码箱在书柜底层", "home.note", "书柜底层收纳", "整理书柜")
	setPrivate(false)
	// 使用当前绑定版本，避免因版本过期而误判撤权保护生效。
	history.BindingVersion = nanan.Version
	if _, err := shadow.PutCommitment(ctx, c.CommitmentInput{
		Origin: c.OriginOf(history), Final: true, Debtor: "agent", Creditor: "user",
		ActionSummary: "整理书架", CapabilityTag: "conversation",
		IdempotencyKey: "idem-revoked", DueAt: now.Add(2 * time.Hour),
	}); !errors.Is(err, c.ErrConflict) {
		t.Fatalf("撤权后私密承诺应被拒绝: %v", err)
	}
	seedRecord(nanan, "exp-room-901", 4, p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:90101"},
		"南岸在夜宵群说今天想吃生煎包", "food.room", "群里约生煎包", "群内分享宵夜菜单")
	seedRecord(azhe, "exp-room-902", 5, p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:90202"},
		"阿哲在游戏群约晚上开黑", "game.room", "游戏群晚上开黑", "群内准时集合")
	seedRecord(azhe, "exp-public-1", 6, p.Access{Scope: event.ScopePublic},
		"公屏闲聊：今晚月色不错", "chat.public", "喜欢晴朗夜空", "公屏一起打卡")
	seedRecord(owner, "exp-system-1", 7, p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID},
		"系统内部维护日志：夜间检修窗口", "sys.maint", "夜间维护窗口", "核对夜间任务")

	// 写入私密派生条目（cog_episode + cog_unit）与私密关系快照，用于验证 F2 最小权限隔离
	for _, ev := range []c.ExperienceEvent{azhePrivExp, laodanPrivExp} {
		proj := c.Projection{
			ID: "proj-" + ev.ID, Status: c.Active, Access: ev.Access,
			Body:        "绝密派生摘要-" + ev.ID,
			EvidenceIDs: []c.Evidence{{ID: ev.ID, BindingVersion: ev.BindingVersion}},
		}
		if err := shadow.UpsertEpisode(ctx, c.ParentEpisode{Projection: proj}); err != nil {
			t.Fatalf("写入派生 episode 失败: %v", err)
		}
		if err := shadow.UpsertUnit(ctx, c.CognitionUnit{Projection: proj, Kind: c.EpisodicNote, ValidFrom: now}); err != nil {
			t.Fatalf("写入派生 unit 失败: %v", err)
		}
	}
	for _, item := range []struct {
		pid, secret string
	}{
		{azhe.PersonID, "阿哲私密关系边界"},
		{laodan.PersonID, "烤冷面私密关系边界"},
	} {
		rel, err := shadow.Relationship(ctx, item.pid)
		if err != nil {
			t.Fatalf("读取关系快照失败: %v", err)
		}
		rel.TrustBoundary = item.secret
		rel.SharedTopics = []string{item.secret}
		rel.InteractionStyle = item.secret
		rel.LastSeenByChannel = map[event.Channel]time.Time{
			event.ChannelLive: now,
			event.ChannelDM:   now,
		}
		if err := shadow.SaveRelationship(ctx, rel); err != nil {
			t.Fatalf("保存关系快照失败: %v", err)
		}
	}

	// 3. SET LOCAL ROLE companion_app 未设任何 app.* 上下文：五张受保护表均 fail-closed 返回 0 行
	err = store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return err
		}
		for _, q := range []string{
			"SELECT count(*) FROM cog_experience",
			"SELECT count(*) FROM cog_state_edge",
			"SELECT count(*) FROM cog_commitment",
			"SELECT count(id) FROM cog_unit",
			"SELECT count(*) FROM person_relationship",
			"SELECT count(*) FROM cog_public_relationship('" + azhe.PersonID + "')",
		} {
			var n int
			if err := tx.Raw(q).Row().Scan(&n); err != nil {
				return fmt.Errorf("未设上下文查询 [%s] 失败: %w", q, err)
			}
			if n != 0 {
				t.Fatalf("未设上下文时 [%s] 应 fail-closed 返回 0 行，实际 %d", q, n)
			}
		}
		// companion_app 即使主动设置 app.system_context='shadow_write' 也不得绕过 RLS
		if err := tx.Exec("SELECT set_config('app.system_context', 'shadow_write', true)").Error; err != nil {
			return err
		}
		for _, q := range []string{
			"SELECT count(*) FROM cog_experience",
			"SELECT count(*) FROM cog_state_edge",
			"SELECT count(*) FROM cog_commitment",
			"SELECT count(id) FROM cog_unit",
			"SELECT count(*) FROM person_relationship",
		} {
			var n int
			if err := tx.Raw(q).Row().Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Fatalf("companion_app 设置 system_context 后 [%s] 不得返回行，实际 %d", q, n)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("未设上下文 RLS 验证事务失败: %v", err)
	}

	// F2 负向权限校验：companion_app 严禁读取 cog_episode / cog_evidence_link / cog_unit.body / cog_unit.summary / 任何写操作
	for _, forbiddenSQL := range []string{
		"DELETE FROM cog_experience",
		"SELECT id FROM cog_episode",
		"SELECT experience_id FROM cog_evidence_link",
		"SELECT body FROM cog_unit",
		"SELECT summary FROM cog_unit",
		"SELECT * FROM cog_unit",
	} {
		deniedErr := store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
				return err
			}
			return tx.Exec(forbiddenSQL).Error
		})
		var pgErr *pgconn.PgError
		if !errors.As(deniedErr, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("companion_app 执行 [%s] 应返回 42501 权限拒绝，实际: %v", forbiddenSQL, deniedErr)
		}
	}

	// 4. 哪怕直接 SELECT 绕过应用层 WHERE，跨主体/未授权 user_private/跨房间/公开通道伪造/system 全部被 RLS 拦截
	azheAud := p.Audience{Account: azheAcc, PersonID: azhe.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}
	laodanAud := p.Audience{Account: laodanAcc, PersonID: laodan.PersonID, ThreadID: "qq:bot:private:laodan", IsPrivate: true, AllowPrivateChannel: true}
	nananUnauthAud := p.Audience{Account: nananAcc, PersonID: nanan.PersonID, ThreadID: "qq:bot:private:nanan", IsPrivate: true, AllowPrivateChannel: true}
	groupForgedAud := p.Audience{Account: azheAcc, PersonID: azhe.PersonID, ThreadID: "qq:group:90101", IsPrivate: true, AllowPrivateChannel: true}
	liveForgedAud := p.Audience{Account: azheLiveAcc, PersonID: azhe.PersonID, ThreadID: "live:room:77665", IsPrivate: true, AllowPrivateChannel: true}
	commentForgedAud := p.Audience{Account: azheCommentAcc, PersonID: azhe.PersonID, ThreadID: "comment:bv:77665", IsPrivate: true, AllowPrivateChannel: true}
	ownerLiveForgedAud := p.Audience{Account: ownerLiveAcc, PersonID: p.OwnerID, ThreadID: "live:room:owner", IsPrivate: true, AllowPrivateChannel: true}
	ownerAud := p.Audience{Account: ownerAcc, PersonID: p.OwnerID, ThreadID: "dm:fish:owner", IsPrivate: true, AllowPrivateChannel: true}

	assertRawIDs := func(name string, aud p.Audience, wantExpIDs []string, wantRelCount int, wantPrivFlag string) int {
		t.Helper()
		var pid int
		err := shadow.WithScopedTx(ctx, aud, func(tx *gorm.DB) error {
			if err := tx.Raw("SELECT pg_backend_pid()").Row().Scan(&pid); err != nil {
				return err
			}
			var gotPriv string
			if err := tx.Raw("SELECT coalesce(current_setting('app.private_verified', true), '')").Row().Scan(&gotPriv); err != nil {
				return err
			}
			if gotPriv != wantPrivFlag {
				t.Fatalf("[%s] app.private_verified 期望=%q 实际=%q", name, wantPrivFlag, gotPriv)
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
			var relCount int
			if err := tx.Raw("SELECT count(*) FROM person_relationship").Row().Scan(&relCount); err != nil {
				return err
			}
			if relCount != wantRelCount {
				t.Fatalf("[%s] 裸 SELECT person_relationship 期望=%d 行 实际=%d 行", name, wantRelCount, relCount)
			}
			// 同步验证 cog_unit 受 FORCE RLS 隔离（仅允许读取非正文列且跨主体为 0）
			var unitIDs []string
			if err := tx.Raw("SELECT id FROM cog_unit ORDER BY id").Scan(&unitIDs).Error; err != nil {
				return err
			}
			for _, uid := range unitIDs {
				if uid == "proj-exp-laodan-priv" && aud.PersonID != laodan.PersonID {
					t.Fatalf("[%s] cog_unit 跨主体泄露: %v", name, unitIDs)
				}
				if uid == "proj-exp-azhe-priv" && (aud.PersonID != azhe.PersonID || wantPrivFlag != "true") {
					t.Fatalf("[%s] cog_unit 私密条目越权泄露: %v", name, unitIDs)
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
	// 方案 C：复核通过的私聊承接本人参与的房间经历及其单源状态和承诺。
	pid1 := assertRawIDs("阿哲授权私聊", azheAud, []string{"exp-azhe-priv", "exp-public-1", "exp-room-902"}, 1, "true")
	pid2 := assertRawIDs("烤冷面授权私聊", laodanAud, []string{"exp-laodan-priv", "exp-public-1"}, 1, "true")
	pid3 := assertRawIDs("南岸未授权私聊被降级", nananUnauthAud, []string{"exp-public-1"}, 0, "false")
	pid4 := assertRawIDs("QQ群伪造私聊不得提权", groupForgedAud, []string{"exp-public-1", "exp-room-901"}, 0, "false")
	// F3: 已绑定且 allow_private_channel=true 的直播/评论账号伪造 IsPrivate=true 必被拒绝（PrivateVerified=false，0 私密/系统行）
	pid5 := assertRawIDs("F3_直播间已绑定信任账号伪造私聊", liveForgedAud, []string{"exp-public-1"}, 0, "false")
	pid6 := assertRawIDs("F3_评论区已绑定信任账号伪造私聊", commentForgedAud, []string{"exp-public-1"}, 0, "false")
	pid7 := assertRawIDs("F3_主人直播号伪造私聊不得见system", ownerLiveForgedAud, []string{"exp-public-1"}, 0, "false")
	// 主人授权私聊可见 system 与关系表，但仍严禁跨读其他用户的 user_private 经历/状态/承诺
	var ownerRelTotal int
	if err := store.DB.WithContext(ctx).Raw("SELECT count(*) FROM person_relationship").Row().Scan(&ownerRelTotal); err != nil {
		t.Fatal(err)
	}
	pid8 := assertRawIDs("主人授权私聊可见system但不可见他人私密", ownerAud, []string{"exp-public-1", "exp-system-1"}, ownerRelTotal, "true")
	if pid1 != pid2 || pid2 != pid3 || pid3 != pid4 || pid4 != pid5 || pid5 != pid6 || pid6 != pid7 || pid7 != pid8 {
		t.Fatalf("单连接池测试期望复用同一 backend PID，实际: %d %d %d %d %d %d %d %d", pid1, pid2, pid3, pid4, pid5, pid6, pid7, pid8)
	}

	// F2 脱敏函数验证：公开受众查纯私聊人物返回 0 行；查有公开经历人物仅返回脱敏公开字段（不含私密边界或 DM 通道）
	if err := shadow.WithScopedTx(ctx, liveForgedAud, func(tx *gorm.DB) error {
		var privOnlyCount int
		if err := tx.Raw("SELECT count(*) FROM cog_public_relationship(?)", laodan.PersonID).Row().Scan(&privOnlyCount); err != nil {
			return err
		}
		if privOnlyCount != 0 {
			t.Fatalf("cog_public_relationship 不得暴露纯私聊人物，实际 %d 行", privOnlyCount)
		}
		var role, lastSeen string
		if err := tx.Raw("SELECT role, coalesce(public_last_seen::text, '') FROM cog_public_relationship(?)", azhe.PersonID).Row().Scan(&role, &lastSeen); err != nil {
			return fmt.Errorf("公开人物脱敏摘要查询失败: %w", err)
		}
		if !strings.Contains(lastSeen, `"live"`) {
			t.Fatalf("cog_public_relationship 应保留公开通道 live 时间戳，实际: %s", lastSeen)
		}
		if strings.Contains(lastSeen, `"dm"`) || strings.Contains(lastSeen, "阿哲私密关系边界") {
			t.Fatalf("cog_public_relationship 泄露了私聊通道或敏感字段: %s", lastSeen)
		}
		// 函数返回后外层事务的 app.system_context 不得被污染
		var sysCtx string
		if err := tx.Raw("SELECT coalesce(current_setting('app.system_context', true), '')").Row().Scan(&sysCtx); err != nil {
			return err
		}
		if sysCtx != "" {
			t.Fatalf("cog_public_relationship 返回后污染了 app.system_context: %q", sysCtx)
		}
		return nil
	}); err != nil {
		t.Fatalf("cog_public_relationship 验证失败: %v", err)
	}

	// NB-B: 事务 ROLLBACK 后，同一连接上 current_user 必须自动恢复且全部 app.* GUC 清空
	var poolUserBefore string
	if err := store.DB.WithContext(ctx).Raw("SELECT current_user").Row().Scan(&poolUserBefore); err != nil {
		t.Fatal(err)
	}
	rollbackErr := errors.New("intentional_rollback_check")
	var rbPID int
	gotErr := shadow.WithScopedTx(ctx, azheAud, func(tx *gorm.DB) error {
		var roleInTx, pidInTx string
		if err := tx.Raw("SELECT pg_backend_pid(), current_user, coalesce(current_setting('app.person_id', true), '')").Row().Scan(&rbPID, &roleInTx, &pidInTx); err != nil {
			return err
		}
		if roleInTx != "companion_app" || pidInTx != azhe.PersonID {
			t.Fatalf("事务内角色或上下文异常: role=%q person=%q", roleInTx, pidInTx)
		}
		return rollbackErr
	})
	if !errors.Is(gotErr, rollbackErr) {
		t.Fatalf("期望返回回滚哨兵错误，实际: %v", gotErr)
	}
	var afterPID int
	var afterUser, leakedPerson, leakedScope, leakedChan, leakedThread, leakedPriv string
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT pg_backend_pid(),
		       current_user,
		       coalesce(current_setting('app.person_id', true), ''),
		       coalesce(current_setting('app.scope', true), ''),
		       coalesce(current_setting('app.channel', true), ''),
		       coalesce(current_setting('app.thread_id', true), ''),
		       coalesce(current_setting('app.private_verified', true), '')`).Row().Scan(
		&afterPID, &afterUser, &leakedPerson, &leakedScope, &leakedChan, &leakedThread, &leakedPriv,
	); err != nil {
		t.Fatalf("读取回滚后连接状态失败: %v", err)
	}
	if afterPID != rbPID {
		t.Fatalf("回滚验证未复用同一物理连接: before=%d after=%d", rbPID, afterPID)
	}
	if afterUser != poolUserBefore || leakedPerson != "" || leakedScope != "" || leakedChan != "" || leakedThread != "" || leakedPriv != "" {
		t.Fatalf("ROLLBACK 后连接角色或 GUC 残留: user=%q(want %q) person=%q scope=%q ch=%q th=%q priv=%q",
			afterUser, poolUserBefore, leakedPerson, leakedScope, leakedChan, leakedThread, leakedPriv)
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

// F4: 严禁关闭 enable_seqscan，也不切换表所有者连接；严格在 PG17 默认优化器配置与 companion_app + FORCE RLS 下验证真实执行计划。
func TestPG17ForceRLSExplainAnalyzeIndexPreservation(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	nicknames := []string{"熬夜冠军阿哲", "烤冷面加俩蛋", "晚风吹过南岸", "加班续命小周", "凌晨三点吃炒粉", "猫薄荷重度患者"}
	idents := make([]p.ChannelIdentity, len(nicknames))
	for i, nick := range nicknames {
		acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: nick}
		idObj, err := shadow.ResolveOrCreate(ctx, acc)
		if err != nil {
			t.Fatalf("创建身份 %s 失败: %v", nick, err)
		}
		idObj, err = shadow.Bind(ctx, p.Change{Account: acc, Version: idObj.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, idObj.PersonID, true)
		if err != nil {
			t.Fatalf("授权 %s 失败: %v", nick, err)
		}
		idents[i] = idObj
	}
	azhe := idents[0]

	// 为 6 个主体写入具备足够选择度的数据（每人 300 条经历共 1800 条、每人 120 条状态边共 720 条、每人 120 条承诺共 720 条），
	// 使 PG17 默认成本优化器在 enable_seqscan=on 下真实评估并选择局部索引。
	var seq int64
	for uIdx, ident := range idents {
		// 先写入一条锚点经历，供批量插入状态边与承诺外键引用
		seq++
		anchorID := fmt.Sprintf("exp-anchor-%d", uIdx)
		anchorBody := fmt.Sprintf("%s 的日常记录：今天整理笔记", ident.ExternalUserID)
		if uIdx == 0 {
			anchorBody = "阿哲特别想吃巷口那家烤冷面加俩蛋配冰红茶"
		}
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: anchorID, SourceEventID: "src-" + anchorID, SourceSeq: seq, OccurredAt: now.Add(-10 * time.Minute),
			Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
			Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: ident.PersonID},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: anchorBody,
		}); err != nil {
			t.Fatalf("写入锚点经历失败: %v", err)
		}

		// 批量写入每人 299 条额外经历（共 1800 条）
		uTag := strconv.Itoa(uIdx)
		if err := store.DB.WithContext(ctx).Exec(`
			INSERT INTO cog_experience(
				id, source_event_id, source_seq, original_channel, external_user_id, person_id, binding_version,
				scope, owner_person_id, thread_id, channel, authenticity, veracity, source_type, status, receipt_id, supersedes_id, body, occurred_at
			)
			SELECT
				'exp-u' || ? || '-' || g,
				'src-u' || ? || '-' || g,
				(?::bigint * 1000) + g,
				?, ?, ?, ?::bigint,
				'user_private', ?, '', '',
				'recorded_inbound', 'unverified_claim', 'user_claim', 'active', '', '',
				? || '的日常流水第' || g || '条：在自习室复习专业课并记录心得体会',
				?::timestamptz - (g || ' minutes')::interval
			FROM generate_series(1, 299) AS g`,
			uTag, uTag, uIdx+1,
			string(ident.Channel), ident.ExternalUserID, ident.PersonID, ident.Version,
			ident.PersonID, ident.ExternalUserID, now,
		).Error; err != nil {
			t.Fatalf("批量填充主体 %d 经历失败: %v", uIdx, err)
		}

		// 批量写入每人 120 条活跃状态边（共 720 条）
		if err := store.DB.WithContext(ctx).Exec(`
			INSERT INTO cog_state_edge(
				id, person_id, original_channel, external_user_id, binding_version,
				slot_key, tier, cardinality_mode, value_json, summary_text,
				status, confidence, valid_from, valid_until, recorded_at,
				source_experience_id, scope, owner_person_id, thread_id, channel
			)
			SELECT
				'edge-u' || ? || '-' || g,
				?, ?, ?, ?::bigint,
				'pref.item_' || lpad(g::text, 3, '0'), 'stable_profile', 'exclusive',
				to_jsonb('偏好值' || g), '长期偏好第' || g || '项',
				'active', 1.0, ?::timestamptz - interval '1 day', NULL, ?::timestamptz,
				?, 'user_private', ?, '', ''
			FROM generate_series(1, 120) AS g`,
			uTag, ident.PersonID, string(ident.Channel), ident.ExternalUserID, ident.Version,
			now, now, anchorID, ident.PersonID,
		).Error; err != nil {
			t.Fatalf("批量填充主体 %d 状态边失败: %v", uIdx, err)
		}

		// 批量写入每人 120 条活跃提醒承诺（共 720 条，remind_at 分散在未来 1..120 小时）
		if err := store.DB.WithContext(ctx).Exec(`
			INSERT INTO cog_commitment(
				id, person_id, original_channel, external_user_id, binding_version,
				debtor, creditor, action_summary, capability_tag, status,
				due_at, remind_at, delivery_thread, idempotency_key,
				source_experience_id, scope, owner_person_id, thread_id, channel
			)
			SELECT
				'cm-u' || ? || '-' || g,
				?, ?, ?, ?::bigint,
				'agent', 'user', '喝水打卡', 'reminder', 'active',
				?::timestamptz + (g || ' hours')::interval,
				?::timestamptz + (g || ' hours')::interval,
				'qq:bot:private:' || ?, 'idem-plan-u' || ? || '-' || g,
				?, 'user_private', ?, '', ''
			FROM generate_series(1, 120) AS g`,
			uTag, ident.PersonID, string(ident.Channel), ident.ExternalUserID, ident.Version,
			now, now, ident.ExternalUserID, uTag, anchorID, ident.PersonID,
		).Error; err != nil {
			t.Fatalf("批量填充主体 %d 承诺失败: %v", uIdx, err)
		}
	}

	if err := store.DB.WithContext(ctx).Exec("VACUUM ANALYZE cog_experience, cog_state_edge, cog_commitment").Error; err != nil {
		t.Fatalf("VACUUM ANALYZE 失败: %v", err)
	}

	azheAud := p.Audience{Account: azhe.Account, PersonID: azhe.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}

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
		if err := rows.Err(); err != nil {
			t.Fatalf("遍历计划行失败: %v", err)
		}
		return strings.Join(lines, "\n")
	}

	err := shadow.WithScopedTx(ctx, azheAud, func(tx *gorm.DB) error {
		// 严格确认使用 PG17 默认优化器配置（严禁 enable_seqscan = off）且当前角色为 companion_app
		var seqScanSetting, curRole string
		if err := tx.Raw("SELECT current_setting('enable_seqscan'), current_user").Row().Scan(&seqScanSetting, &curRole); err != nil {
			return err
		}
		if seqScanSetting != "on" || curRole != "companion_app" {
			t.Fatalf("执行环境不满足默认优化器+非特权角色前提: enable_seqscan=%q role=%q", seqScanSetting, curRole)
		}

		// 1. cog_experience 局部隐私时间线索引 (cog_exp_privacy_timeline)
		planTimeline := explain(tx, `
			SELECT id, body FROM cog_experience
			WHERE status = 'active' AND scope = 'user_private' AND owner_person_id = ?
			ORDER BY occurred_at DESC, source_seq DESC LIMIT 5`, azhe.PersonID)
		t.Logf("[EXPLAIN default-planner companion_app cog_exp_privacy_timeline]\n%s", planTimeline)
		if !strings.Contains(planTimeline, "cog_exp_privacy_timeline") || strings.Contains(planTimeline, "Seq Scan") {
			t.Fatalf("默认优化器 + FORCE RLS 下 cog_exp_privacy_timeline 未命中或退化 Seq Scan:\n%s", planTimeline)
		}

		// 2. cog_experience 主体近期局部索引 (cog_exp_person_recent)
		planRecent := explain(tx, `
			SELECT id, body FROM cog_experience
			WHERE status = 'active' AND person_id = ?
			ORDER BY occurred_at DESC, source_seq DESC LIMIT 5`, azhe.PersonID)
		t.Logf("[EXPLAIN default-planner companion_app cog_exp_person_recent]\n%s", planRecent)
		if (!strings.Contains(planRecent, "cog_exp_person_recent") && !strings.Contains(planRecent, "cog_exp_privacy_timeline")) || strings.Contains(planRecent, "Seq Scan") {
			t.Fatalf("默认优化器 + FORCE RLS 下 cog_exp_person_recent 未命中或退化 Seq Scan:\n%s", planRecent)
		}

		// 3. cog_experience pg_trgm 检索（ILIKE + similarity）：如实记录并断言 PG17 proleakproof=false 安全屏障的真实行为
		var ilikeLP, simLP, simOpLP, textEqLP bool
		if err := tx.Raw(`
			SELECT
			  bool_or(proname = 'texticlike' AND proleakproof),
			  bool_or(proname = 'similarity' AND proleakproof),
			  bool_or(proname = 'similarity_op' AND proleakproof),
			  bool_or(proname = 'texteq' AND proleakproof)
			FROM pg_proc WHERE proname IN ('texticlike', 'similarity', 'similarity_op', 'texteq')`).Row().Scan(
			&ilikeLP, &simLP, &simOpLP, &textEqLP,
		); err != nil {
			return err
		}
		if !textEqLP {
			t.Fatal("PG17 内置 texteq 预期为 LEAKPROOF")
		}
		planTrgm := explain(tx, `
			SELECT id, body FROM cog_experience
			WHERE status = 'active' AND (body ILIKE ? ESCAPE '\' OR similarity(body, ?) > 0)`, "%烤冷面加俩蛋%", "烤冷面加俩蛋")
		t.Logf("[EXPLAIN default-planner companion_app pg_trgm (ilike_lp=%v sim_lp=%v sim_op_lp=%v)]\n%s", ilikeLP, simLP, simOpLP, planTrgm)
		if strings.Contains(planTrgm, "Seq Scan") {
			t.Fatalf("默认优化器 + FORCE RLS 下 pg_trgm 检索退化为全表 Seq Scan:\n%s", planTrgm)
		}
		if !ilikeLP && !simLP {
			// 如实断言已知 PG17 安全屏障限制：texticlike/similarity 非 LEAKPROOF 时禁止先下推 GIN，
			// 优化器须走 LEAKPROOF 局部隐私索引先行隔离本人行（不触发全表扫），再在安全屏障后做文本过滤。
			if strings.Contains(planTrgm, "cog_exp_body_trgm") {
				t.Fatalf("预期外：非 LEAKPROOF 谓词下竟然下推了 cog_exp_body_trgm:\n%s", planTrgm)
			}
			if !strings.Contains(planTrgm, "cog_exp_privacy_timeline") {
				t.Fatalf("PG17 proleakproof=false 安全屏障下应先命中 cog_exp_privacy_timeline 局部索引:\n%s", planTrgm)
			}
		} else if !strings.Contains(planTrgm, "cog_exp_body_trgm") {
			t.Fatalf("当文本运算符为 LEAKPROOF 时应命中 cog_exp_body_trgm:\n%s", planTrgm)
		}

		// 4. cog_state_edge 现行热路径覆盖索引 (cog_state_edge_active_lookup)
		planEdge := explain(tx, `
			SELECT id, summary_text, valid_from, valid_until, status FROM cog_state_edge
			WHERE superseded_at IS NULL AND status IN ('active', 'disputed')
			  AND person_id = ? AND scope = 'user_private' AND tier = 'stable_profile' AND slot_key = 'pref.item_042'`,
			azhe.PersonID)
		t.Logf("[EXPLAIN default-planner companion_app cog_state_edge_active_lookup]\n%s", planEdge)
		if !strings.Contains(planEdge, "cog_state_edge_active_lookup") || strings.Contains(planEdge, "Seq Scan") {
			t.Fatalf("默认优化器 + FORCE RLS 下 cog_state_edge_active_lookup 未命中或退化 Seq Scan:\n%s", planEdge)
		}

		// 5. cog_commitment 主体活跃承诺索引 (cog_commitment_person_active)
		planCommit := explain(tx, `
			SELECT id, action_summary, due_at FROM cog_commitment
			WHERE person_id = ? AND scope = 'user_private' AND status = 'active'
			ORDER BY due_at LIMIT 5`, azhe.PersonID)
		t.Logf("[EXPLAIN default-planner companion_app cog_commitment_person_active]\n%s", planCommit)
		if !strings.Contains(planCommit, "cog_commitment_person_active") || strings.Contains(planCommit, "Seq Scan") {
			t.Fatalf("默认优化器 + FORCE RLS 下 cog_commitment_person_active 未命中或退化 Seq Scan:\n%s", planCommit)
		}

		// 6. cog_commitment 提醒调度局部索引 (cog_commitment_due_scan)
		planDue := explain(tx, `
			SELECT id, remind_at FROM cog_commitment
			WHERE status = 'active' AND remind_at IS NOT NULL AND remind_at <= ?
			ORDER BY remind_at LIMIT 5`, now.Add(3*time.Hour))
		t.Logf("[EXPLAIN default-planner companion_app cog_commitment_due_scan]\n%s", planDue)
		if !strings.Contains(planDue, "cog_commitment_due_scan") || strings.Contains(planDue, "Seq Scan") {
			t.Fatalf("默认优化器 + FORCE RLS 下 cog_commitment_due_scan 未命中或退化 Seq Scan:\n%s", planDue)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("EXPLAIN ANALYZE 校验事务失败: %v", err)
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

var _ = sql.LevelReadCommitted
