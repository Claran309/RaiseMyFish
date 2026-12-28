//go:build integration

package pg_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"database/sql"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	basepg "RaiseMyFish/internal/adapters/postgres"
	autpg "RaiseMyFish/internal/autonomy/store/pg"
	"RaiseMyFish/internal/core/person"
)

var isolatedSchemaSeq atomic.Uint64

var autonomySixTables = []string{
	"autonomous_sessions",
	"autonomous_step_attempts",
	"autonomous_episodes",
	"autonomous_budget_buckets",
	"autonomous_budget_reservations",
	"autonomous_kill_switches",
}

func appendSearchPath(dsn, schema string) string {
	sp := schema + ",public"
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		if u, err := url.Parse(dsn); err == nil {
			q := u.Query()
			q.Set("search_path", sp)
			u.RawQuery = q.Encode()
			return u.String()
		}
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		return dsn + sep + "search_path=" + sp
	}
	return dsn + " search_path=" + sp
}

func openIsolatedAutonomyPG(t *testing.T, maxConns int, opts ...autpg.Option) (*basepg.Store, *autpg.Store) {
	t.Helper()
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过真实 PG17 自主经历仓储集成测试")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1") || !strings.HasSuffix(u.Path, "_test") || !strings.Contains(u.Path, "autonomy") || u.Query().Get("host") != "" || u.Query().Get("dbname") != "" {
		t.Fatal("自主经历集成测试仅允许本机专用 autonomy 测试库")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)

	admin, err := basepg.Open(ctx, dsn, 5*time.Second, basepg.PoolOptions{})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	var database string
	if err := admin.DB.WithContext(ctx).Raw("SELECT current_database()").Row().Scan(&database); err != nil || "/"+database != u.Path {
		t.Fatal("测试库身份核对失败")
	}
	seq := isolatedSchemaSeq.Add(1)
	schema := fmt.Sprintf("autonomy_m51_%d_%d", time.Now().UnixNano(), seq)
	if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("创建隔离 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer stop()
		_ = admin.DB.WithContext(cleanCtx).Exec("DROP SCHEMA " + schema + " CASCADE").Error
	})

	if maxConns <= 0 {
		maxConns = 4
	}
	store, err := basepg.Open(ctx, appendSearchPath(dsn, schema), 5*time.Second, basepg.PoolOptions{
		MaxOpen: maxConns,
		MaxIdle: maxConns,
	})
	if err != nil {
		t.Fatalf("打开隔离 schema 连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := basepg.Migrate(ctx, store.DB); err != nil {
		t.Fatalf("应用迁移 0001..0025 失败: %v", err)
	}
	if err := basepg.Migrate(ctx, store.DB); err != nil {
		t.Fatalf("重复执行 Migrate 应幂等通过: %v", err)
	}
	return store, autpg.New(store.DB, opts...)
}

func makeUnitVector(axis int, secondaryAxis int, secondaryWeight float32) []float32 {
	v := make([]float32, autpg.EmbeddingDimensions)
	v[axis%autpg.EmbeddingDimensions] = 1
	if secondaryWeight != 0 {
		v[secondaryAxis%autpg.EmbeddingDimensions] += secondaryWeight
	}
	return v
}

// 验证 0025 迁移的 pg_class FORCE RLS、halfvec(1024)、HNSW 索引、SECURITY DEFINER(search_path=”) 权限，
// 以及非表主 companion_app 下：租户 B 与空 GUC 对全部 6 张表裸查均严格返回 0 行、写越权 42501、跨租户复合 FK 被拒。
func TestPG17AutonomySchemaForceRLSAndTenantIsolation(t *testing.T) {
	// 单连接池强制复用同一物理连接，严测跨租户零串味与回滚恢复。
	pgStore, store := openIsolatedAutonomyPG(t, 1)
	ctx := t.Context()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	simCtx := basepg.WithSimNow(ctx, now)

	// 1. 核验 pg_class：6 张表全部 ENABLE + FORCE ROW LEVEL SECURITY
	for _, tbl := range autonomySixTables {
		var enabled, forced bool
		if err := pgStore.DB.WithContext(ctx).Raw(`
			SELECT c.relrowsecurity, c.relforcerowsecurity
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relname = ?`, tbl,
		).Row().Scan(&enabled, &forced); err != nil {
			t.Fatalf("查询表 %s pg_class RLS 失败: %v", tbl, err)
		}
		if !enabled || !forced {
			t.Fatalf("表 %s 必须开启 ENABLE+FORCE RLS: enabled=%v forced=%v", tbl, enabled, forced)
		}
	}

	// 2. 核验 autonomous_episodes.embedding 为 halfvec(1024) 且具备 halfvec_cosine_ops 部分 HNSW 索引
	var embedType string
	if err := pgStore.DB.WithContext(ctx).Raw(`
		SELECT format_type(a.atttypid, a.atttypmod)
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname = 'autonomous_episodes' AND a.attname = 'embedding' AND NOT a.attisdropped`,
	).Row().Scan(&embedType); err != nil {
		t.Fatalf("查询 embedding 列类型失败: %v", err)
	}
	if embedType != "halfvec(1024)" {
		t.Fatalf("autonomous_episodes.embedding 必须为 halfvec(1024)，实际 %q", embedType)
	}

	var idxDef string
	if err := pgStore.DB.WithContext(ctx).Raw(`
		SELECT indexdef FROM pg_indexes
		WHERE schemaname = current_schema() AND indexname = 'idx_autonomous_episodes_embedding_hnsw'`,
	).Row().Scan(&idxDef); err != nil {
		t.Fatalf("查询 HNSW 索引定义失败: %v", err)
	}
	if !strings.Contains(idxDef, "hnsw") || !strings.Contains(idxDef, "halfvec_cosine_ops") {
		t.Fatalf("HNSW 索引定义异常: %s", idxDef)
	}

	// 3. 核验 autonomous_claim_next_ticket 为 SECURITY DEFINER、仅返 2 列票据、search_path=''、PUBLIC 无执行权、companion_app 有执行权
	var (
		proSecDef     bool
		resultType    string
		proConfigText string
		publicExec    bool
		appExec       bool
	)
	if err := pgStore.DB.WithContext(ctx).Raw(`
		SELECT p.prosecdef,
		       pg_get_function_result(p.oid),
		       COALESCE(array_to_string(p.proconfig, ','), ''),
		       has_function_privilege('public', p.oid, 'EXECUTE'),
		       has_function_privilege('companion_app', p.oid, 'EXECUTE')
		FROM pg_proc p
		JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = current_schema() AND p.proname = 'autonomous_claim_next_ticket'`,
	).Row().Scan(&proSecDef, &resultType, &proConfigText, &publicExec, &appExec); err != nil {
		t.Fatalf("查询领票函数元数据失败: %v", err)
	}
	if !proSecDef || resultType != "TABLE(owner_person_id text, session_id text)" || !strings.Contains(proConfigText, "search_path=") || publicExec || !appExec {
		t.Fatalf("领票函数安全属性不合规: secdef=%v result=%q config=%q publicExec=%v appExec=%v",
			proSecDef, resultType, proConfigText, publicExec, appExec)
	}

	// 4. 在租户 A（person:alpha）写入全部 6 张表的真实数据，再写入一条 global 急停（随后关闭）以验证空 GUC 行为
	ownerA := "person:alpha"
	ownerB := "person:beta"

	sessA, err := store.CreateSession(simCtx, autpg.CreateSessionParams{
		ID:            "sess-a-1",
		OwnerPersonID: ownerA,
		WorldID:       "media_watch",
		GoalHint:      "看看机械键盘资讯",
		HandoffBrief:  "刚翻到一篇聊轴体手感的文章",
	})
	if err != nil {
		t.Fatalf("创建租户 A 会话失败: %v", err)
	}
	ticketA, ok, err := store.ClaimNextTicket(simCtx, "worker-1", 90*time.Second)
	if err != nil || !ok || ticketA.SessionID != sessA.ID {
		t.Fatalf("认领租户 A 票据失败: ok=%v ticket=%+v err=%v", ok, ticketA, err)
	}
	stepA, created, err := store.BeginStepAttempt(simCtx, autpg.BeginStepAttemptParams{
		ID:            "step-a-1",
		OwnerPersonID: ownerA,
		SessionID:     sessA.ID,
		StepSeq:       1,
		FencingToken:  ticketA.FencingToken,
		LeaseOwner:    "worker-1",
		AffordanceID:  "inspect_item:rss_1",
		Verb:          "inspect_detail",
	})
	if err != nil || !created {
		t.Fatalf("写入租户 A 步骤失败: created=%v err=%v", created, err)
	}
	if _, err := store.FinishStepAttempt(simCtx, autpg.FinishStepAttemptParams{
		OwnerPersonID:      ownerA,
		SessionID:          sessA.ID,
		IdempotencyKey:     stepA.IdempotencyKey,
		FencingToken:       ticketA.FencingToken,
		LeaseOwner:         "worker-1",
		Status:             autpg.StepStatusOK,
		SourceURI:          "https://example.invalid/rss/1",
		FidelityLevel:      autpg.FidelityFullText,
		EvidenceDigest:     "sha256:alpha-1",
		ObjectiveFactsJSON: json.RawMessage(`[{"key":"title","value":"机械键盘手感评测","trust_level":"untrusted_external"}]`),
	}); err != nil {
		t.Fatalf("完成租户 A 步骤失败: %v", err)
	}
	if _, err := store.CreateEpisode(simCtx, autpg.CreateEpisodeParams{
		ID:               "ep-a-1",
		OwnerPersonID:    ownerA,
		SessionID:        sessA.ID,
		WorldID:          "media_watch",
		FencingToken:     ticketA.FencingToken,
		LeaseOwner:       "worker-1",
		EvidenceStepIDs:  []string{stepA.ID},
		EvidenceDigest:   "sha256:alpha-1",
		SourceDomain:     "Example.Invalid",
		FidelityLevel:    autpg.FidelityFullText,
		MemoryGist:       "刷到一篇聊键盘线性轴顺滑度的文章",
		ShareUrge:        0.8,
		EmbeddingModelID: "embed-v1",
		Embedding:        makeUnitVector(0, 0, 0),
	}); err != nil {
		t.Fatalf("写入租户 A 经历失败: %v", err)
	}
	if _, err := store.ReserveBudget(simCtx, autpg.ReserveBudgetParams{
		OwnerPersonID:  ownerA,
		SessionID:      sessA.ID,
		FencingToken:   ticketA.FencingToken,
		LeaseOwner:     "worker-1",
		IdempotencyKey: "res-a-1",
		Tokens:         1000,
		Calls:          1,
	}); err != nil {
		t.Fatalf("预留租户 A 预算失败: %v", err)
	}
	if _, _, err := store.SetOwnerKillSwitch(simCtx, autpg.SetOwnerKillSwitchParams{
		OwnerPersonID: ownerA,
		Active:        false,
		Reason:        "租户A私有开关记录",
	}); err != nil {
		t.Fatalf("写入租户 A 急停记录失败: %v", err)
	}

	// 5. 非表主 companion_app 下：空 GUC（含恶意伪造 app.system_context）对全部 6 张表裸 SELECT 必须返回 0 行
	err = pgStore.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return err
		}
		for _, tbl := range autonomySixTables {
			var n int
			if err := tx.Raw("SELECT count(*) FROM " + tbl).Row().Scan(&n); err != nil {
				return fmt.Errorf("空 GUC 查表 %s 失败: %w", tbl, err)
			}
			if n != 0 {
				t.Fatalf("空 GUC 下 companion_app 裸查 %s 应返回 0 行，实际 %d", tbl, n)
			}
		}
		// 即使 companion_app 自行设置 shadow_write / autonomy_dispatch，仍不得绕过 FORCE RLS
		for _, fakeCtx := range []string{"shadow_write", "autonomy_dispatch"} {
			if err := tx.Exec("SELECT set_config('app.system_context', ?, true)", fakeCtx).Error; err != nil {
				return err
			}
			for _, tbl := range autonomySixTables {
				var n int
				if err := tx.Raw("SELECT count(*) FROM " + tbl).Row().Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					t.Fatalf("companion_app 伪造 system_context=%s 后查 %s 必须返回 0 行，实际 %d", fakeCtx, tbl, n)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("空 GUC 裸查验证失败: %v", err)
	}

	// 6. 由测试管理连接写入一条 global 急停基线后，空 GUC 查 autonomous_kill_switches 依然必须返回 0 行（fail-closed）
	if err := basepg.WithSystemTxOptions(simCtx, pgStore.DB, basepg.ScopedTxOptions{}, func(tx *gorm.DB) error {
		return tx.Exec(`
			INSERT INTO autonomous_kill_switches (
				id, switch_scope, owner_person_id, world_id, scope, active, reason, updated_by
			) VALUES ('global:*', 'global', '*', '', 'self', false, '全局开关基线行', 'test_admin')
			ON CONFLICT (switch_scope, owner_person_id, world_id) DO UPDATE
			SET active = EXCLUDED.active, reason = EXCLUDED.reason, updated_at = rmf_now()`,
		).Error
	}); err != nil {
		t.Fatalf("测试管理连接写入 global 急停基线失败: %v", err)
	}
	err = pgStore.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return err
		}
		var n int
		if err := tx.Raw("SELECT count(*) FROM autonomous_kill_switches").Row().Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("存在 global 行时，空 GUC 裸查 autonomous_kill_switches 仍必须返回 0 行，实际 %d", n)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("空 GUC 查 kill_switches 失败: %v", err)
	}

	// 7. 租户 B（person:beta）在 companion_app 下裸查全部 6 张表：
	//    前 5 张纯租户表返回 0 行；autonomous_kill_switches 对租户 A 的 owner 行返回 0 行（仅可见 '*'）。
	var pidA, pidB int
	if err := basepg.WithScopedTxOptions(ctx, pgStore.DB, person.Audience{PersonID: ownerA}, basepg.ScopedTxOptions{}, func(tx *gorm.DB) error {
		if err := tx.Raw("SELECT pg_backend_pid()").Row().Scan(&pidA); err != nil {
			return err
		}
		for _, tbl := range autonomySixTables[:5] {
			var n int
			if err := tx.Raw("SELECT count(*) FROM " + tbl).Row().Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				t.Fatalf("租户 A 查本人 %s 应有数据，实际 0", tbl)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("租户 A 只读验证失败: %v", err)
	}

	if err := basepg.WithScopedTxOptions(ctx, pgStore.DB, person.Audience{PersonID: ownerB}, basepg.ScopedTxOptions{}, func(tx *gorm.DB) error {
		if err := tx.Raw("SELECT pg_backend_pid()").Row().Scan(&pidB); err != nil {
			return err
		}
		for _, tbl := range autonomySixTables[:5] {
			var n int
			if err := tx.Raw("SELECT count(*) FROM " + tbl).Row().Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Fatalf("租户 B 裸查 %s 应返回 0 行，实际 %d", tbl, n)
			}
		}
		var leakedA int
		if err := tx.Raw("SELECT count(*) FROM autonomous_kill_switches WHERE owner_person_id = ?", ownerA).Row().Scan(&leakedA); err != nil {
			return err
		}
		if leakedA != 0 {
			t.Fatalf("租户 B 不得看到租户 A 的 kill_switch，实际 %d", leakedA)
		}
		return nil
	}); err != nil {
		t.Fatalf("租户 B 隔离验证失败: %v", err)
	}
	if pidA != pidB {
		t.Fatalf("单连接池应复用同一物理连接，实际 pidA=%d pidB=%d", pidA, pidB)
	}

	// 8. 租户 B 在 companion_app 写事务中：禁止写入 global/world 急停，且禁止跨租户引用租户 A 的 session（复合 FK + RLS）
	for _, tc := range []struct {
		name     string
		sql      string
		wantCode string
	}{
		{
			name:     "companion_app_cannot_insert_global_kill_switch",
			sql:      "INSERT INTO autonomous_kill_switches(id, switch_scope, owner_person_id, world_id, active) VALUES ('g-forged', 'global', '*', '', true)",
			wantCode: "42501",
		},
		{
			name:     "companion_app_cannot_insert_tenant_a_session",
			sql:      "INSERT INTO autonomous_sessions(id, owner_person_id, world_id) VALUES ('forged-s', 'person:alpha', 'media_watch')",
			wantCode: "42501",
		},
		{
			name:     "composite_fk_rejects_cross_tenant_step_parent",
			sql:      "INSERT INTO autonomous_step_attempts(id, owner_person_id, session_id, step_seq, idempotency_key, fencing_token, affordance_id) VALUES ('cross-st', 'person:beta', 'sess-a-1', 1, 'cross:1', 1, 'act')",
			wantCode: "23503",
		},
	} {
		writeErr := basepg.WithScopedTxOptions(ctx, pgStore.DB, person.Audience{PersonID: ownerB}, basepg.ScopedTxOptions{
			TxOpts: &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: false},
		}, func(tx *gorm.DB) error {
			return tx.Exec(tc.sql).Error
		})
		var pgErr *pgconn.PgError
		if !errors.As(writeErr, &pgErr) || pgErr.Code != tc.wantCode {
			t.Fatalf("[%s] 期望 PG 错误码 %s，实际: %v", tc.name, tc.wantCode, writeErr)
		}
	}
}

// 验证租约接管、旧 fencing_token 与过期租约在全部写路径被拒绝、幂等 Flight Recorder、断点抢占与三级急停。
func TestPG17AutonomyLeaseTakeoverStaleTokenKillSwitchAndFlightRecorder(t *testing.T) {
	_, store := openIsolatedAutonomyPG(t, 4)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)
	ctx0 := basepg.WithSimNow(ctx, t0)
	owner := "person:luna"

	sess, err := store.CreateSession(ctx0, autpg.CreateSessionParams{
		ID:            "sess-luna-1",
		OwnerPersonID: owner,
		WorldID:       "media_watch",
		GoalHint:      "浏览播客更新",
		HandoffBrief:  "正在看播客列表",
		MaxAttempts:   2,
	})
	if err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	// 同角色同世界重复创建活跃会话必须被部分唯一索引拒绝
	if _, err := store.CreateSession(ctx0, autpg.CreateSessionParams{
		OwnerPersonID: owner,
		WorldID:       "media_watch",
	}); !errors.Is(err, autpg.ErrActiveSessionExists) {
		t.Fatalf("重复创建同世界活跃会话应返回 ErrActiveSessionExists，实际: %v", err)
	}

	// Worker-1 领票
	t1, ok, err := store.ClaimNextTicket(ctx0, "worker-1", 60*time.Second)
	if err != nil || !ok || t1.SessionID != sess.ID || t1.AttemptCount != 1 {
		t.Fatalf("Worker-1 领票异常: ok=%v ticket=%+v err=%v", ok, t1, err)
	}

	// 幂等 Flight Recorder：同幂等键写两次，第二次 created=false 且返回原记录
	st1, created1, err := store.BeginStepAttempt(ctx0, autpg.BeginStepAttemptParams{
		ID:            "step-luna-1",
		OwnerPersonID: owner,
		SessionID:     sess.ID,
		StepSeq:       1,
		FencingToken:  t1.FencingToken,
		LeaseOwner:    "worker-1",
		AffordanceID:  "browse_feed",
		Verb:          "browse_feed",
	})
	if err != nil || !created1 {
		t.Fatalf("首次 BeginStepAttempt 失败: created=%v err=%v", created1, err)
	}
	st1Dup, createdDup, err := store.BeginStepAttempt(ctx0, autpg.BeginStepAttemptParams{
		OwnerPersonID:  owner,
		SessionID:      sess.ID,
		StepSeq:        1,
		IdempotencyKey: st1.IdempotencyKey,
		FencingToken:   t1.FencingToken,
		LeaseOwner:     "worker-1",
		AffordanceID:   "browse_feed",
		Verb:           "browse_feed",
	})
	if err != nil || createdDup || st1Dup.ID != st1.ID {
		t.Fatalf("幂等重试 BeginStepAttempt 应返回原记录: created=%v got=%s want=%s err=%v", createdDup, st1Dup.ID, st1.ID, err)
	}

	// Worker-1 发起一条非幂等动作且留在 in_flight（模拟崩溃未落盘回执），用于验证租约接管自动标记 interrupted_verify_before_retry
	stNonIdem, createdNonIdem, err := store.BeginStepAttempt(ctx0, autpg.BeginStepAttemptParams{
		ID:            "step-luna-nonidem-2",
		OwnerPersonID: owner,
		SessionID:     sess.ID,
		StepSeq:       2,
		FencingToken:  t1.FencingToken,
		LeaseOwner:    "worker-1",
		AffordanceID:  "craft_plank:oak",
		Verb:          "craft",
		SideEffect:    autpg.SideEffectNonIdempotent,
	})
	if err != nil || !createdNonIdem || stNonIdem.Status != autpg.StepStatusInFlight {
		t.Fatalf("写入非幂等 in_flight 步骤失败: created=%v st=%+v err=%v", createdNonIdem, stNonIdem, err)
	}

	// 预留一笔预算以测试旧 token 结算拒绝
	res1, err := store.ReserveBudget(ctx0, autpg.ReserveBudgetParams{
		OwnerPersonID:  owner,
		SessionID:      sess.ID,
		FencingToken:   t1.FencingToken,
		LeaseOwner:     "worker-1",
		IdempotencyKey: "res-luna-1",
		Tokens:         500,
		Calls:          1,
		TTL:            10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Worker-1 预留预算失败: %v", err)
	}

	// 时钟快进 61s：Worker-1 租约过期（尚未被接管）-> 写入必须返回 ErrLeaseExpired
	ctxExpired := basepg.WithSimNow(ctx, t0.Add(61*time.Second))
	if _, err := store.RenewLease(ctxExpired, autpg.RenewLeaseParams{
		OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "worker-1", FencingToken: t1.FencingToken,
	}); !errors.Is(err, autpg.ErrLeaseExpired) {
		t.Fatalf("租约过期后续租应返回 ErrLeaseExpired，实际: %v", err)
	}
	if _, err := store.SaveCheckpoint(ctxExpired, autpg.SaveCheckpointParams{
		OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "worker-1", FencingToken: t1.FencingToken,
		CheckpointJSON: json.RawMessage(`{"cursor":"p2"}`),
	}); !errors.Is(err, autpg.ErrLeaseExpired) {
		t.Fatalf("租约过期后保存断点应返回 ErrLeaseExpired，实际: %v", err)
	}

	// Worker-2 原子接管过期租约，获得更高 fencing_token，并自动将旧轮遗留的 non_idempotent in_flight 步骤标记为 interrupted_verify_before_retry
	t2, ok, err := store.ClaimNextTicket(ctxExpired, "worker-2", 60*time.Second)
	if err != nil || !ok || t2.SessionID != sess.ID || t2.FencingToken <= t1.FencingToken || t2.AttemptCount != 2 {
		t.Fatalf("Worker-2 租约接管异常: ok=%v t1=%+v t2=%+v err=%v", ok, t1, t2, err)
	}
	stepsAfterTakeover, err := store.ListStepAttempts(ctxExpired, owner, sess.ID)
	if err != nil || len(stepsAfterTakeover) != 2 {
		t.Fatalf("接管后读取步骤列表异常: len=%d err=%v", len(stepsAfterTakeover), err)
	}
	if stepsAfterTakeover[0].Status != autpg.StepStatusInFlight || stepsAfterTakeover[1].Status != autpg.StepStatusInterruptedVerifyBeforeRetry {
		t.Fatalf("非幂等步骤接管后应自动置 interrupted_verify_before_retry，实际 step1=%s step2=%s",
			stepsAfterTakeover[0].Status, stepsAfterTakeover[1].Status)
	}

	retry := autpg.BeginStepAttemptParams{OwnerPersonID: owner, SessionID: sess.ID, StepSeq: 1, FencingToken: t2.FencingToken, LeaseOwner: "worker-2", AffordanceID: "browse_feed", Verb: "browse_feed", ParamsJSON: json.RawMessage(`{"different":true}`)}
	if _, _, e := store.BeginStepAttempt(ctxExpired, retry); !errors.Is(e, autpg.ErrInvalidArgument) {
		t.Fatalf("不同参数重复提交: %v", e)
	}
	retry.ParamsJSON = nil
	if inherited, run, e := store.BeginStepAttempt(ctxExpired, retry); e != nil || !run || inherited.ID != st1.ID || inherited.FencingToken != t2.FencingToken {
		t.Fatalf("安全动作继承失败 %v", e)
	}
	if _, e := store.FinishStepAttempt(ctxExpired, autpg.FinishStepAttemptParams{OwnerPersonID: owner, SessionID: sess.ID, IdempotencyKey: st1.IdempotencyKey, FencingToken: t2.FencingToken, LeaseOwner: "worker-2", Status: autpg.StepStatusOK}); e != nil {
		t.Fatal(e)
	}
	// 假死苏醒的 Worker-1 持旧 token 尝试全部写操作：必须一律返回 ErrStaleFencingToken
	if _, err := store.RenewLease(ctxExpired, autpg.RenewLeaseParams{
		OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "worker-1", FencingToken: t1.FencingToken,
	}); !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("旧 token RenewLease 应失败: %v", err)
	}
	if _, err := store.SaveCheckpoint(ctxExpired, autpg.SaveCheckpointParams{
		OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "worker-1", FencingToken: t1.FencingToken,
		CheckpointJSON: json.RawMessage(`{"cursor":"stale"}`),
	}); !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("旧 token SaveCheckpoint 应失败: %v", err)
	}
	if _, _, err := store.BeginStepAttempt(ctxExpired, autpg.BeginStepAttemptParams{
		OwnerPersonID: owner, SessionID: sess.ID, StepSeq: 3, FencingToken: t1.FencingToken, LeaseOwner: "worker-1", AffordanceID: "stale",
	}); !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("旧 token BeginStepAttempt 应失败: %v", err)
	}
	if _, err := store.FinishStepAttempt(ctxExpired, autpg.FinishStepAttemptParams{
		OwnerPersonID: owner, SessionID: sess.ID, IdempotencyKey: st1.IdempotencyKey, FencingToken: t1.FencingToken, LeaseOwner: "worker-1", Status: autpg.StepStatusOK,
	}); !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("旧 token FinishStepAttempt 应失败: %v", err)
	}
	if _, err := store.CreateEpisode(ctxExpired, autpg.CreateEpisodeParams{
		OwnerPersonID: owner, SessionID: sess.ID, WorldID: "media_watch", FencingToken: t1.FencingToken, LeaseOwner: "worker-1",
		EvidenceStepIDs: []string{st1.ID}, EvidenceDigest: "sha256:stale", FidelityLevel: autpg.FidelityMetadataOnly, MemoryGist: "不应写入",
	}); !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("旧 token CreateEpisode 应失败: %v", err)
	}
	if _, err := store.ReserveBudget(ctxExpired, autpg.ReserveBudgetParams{
		OwnerPersonID: owner, SessionID: sess.ID, FencingToken: t1.FencingToken, LeaseOwner: "worker-1", IdempotencyKey: "res-stale", Tokens: 100,
	}); !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("旧 token ReserveBudget 应失败: %v", err)
	}
	if _, err := store.SettleBudget(ctxExpired, autpg.SettleBudgetParams{
		OwnerPersonID: owner, ReservationID: res1.ID, FencingToken: t1.FencingToken, LeaseOwner: "worker-1", ActualTokens: 100, ActualCalls: 1,
	}); !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("旧 token SettleBudget 应失败: %v", err)
	}
	if _, err := store.TransitionSessionStatus(ctxExpired, autpg.TransitionSessionParams{
		OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "worker-1", FencingToken: t1.FencingToken, TargetStatus: autpg.SessionStatusCompleted,
	}); !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("旧 token TransitionSessionStatus 应失败: %v", err)
	}

	// System 1 抢占 + 近况点查 + Worker-2 续租感知抢占 + 保存断点
	if _, err := store.RequestPreempt(ctxExpired, owner, sess.ID, "user_message_arrived"); err != nil {
		t.Fatalf("发起抢占失败: %v", err)
	}
	brief, found, err := store.GetHandoffBrief(ctxExpired, owner)
	if err != nil || !found || brief.SessionID != sess.ID || brief.Status != autpg.SessionStatusPreempting {
		t.Fatalf("读取近况失败: found=%v brief=%+v err=%v", found, brief, err)
	}
	renewal, err := store.RenewLease(ctxExpired, autpg.RenewLeaseParams{
		OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "worker-2", FencingToken: t2.FencingToken, ActiveElapsedDeltaMS: 1200,
	})
	if err != nil || !renewal.PreemptRequested || renewal.PreemptReason != "user_message_arrived" {
		t.Fatalf("Worker-2 续租应感知抢占信号: renewal=%+v err=%v", renewal, err)
	}

	// 虚构不存在的 evidence_step_ids 必须被 CreateEpisode 拒绝（防编造证据）
	if _, err := store.CreateEpisode(ctxExpired, autpg.CreateEpisodeParams{
		OwnerPersonID: owner, SessionID: sess.ID, WorldID: "media_watch", FencingToken: t2.FencingToken, LeaseOwner: "worker-2",
		EvidenceStepIDs: []string{"non-existent-step"}, EvidenceDigest: "sha256:fake", FidelityLevel: autpg.FidelityMetadataOnly, MemoryGist: "无据经历",
	}); !errors.Is(err, autpg.ErrInvalidEvidence) {
		t.Fatalf("引用不存在的 evidence_step_id 应返回 ErrInvalidEvidence，实际: %v", err)
	}

	// 角色级急停触发（companion_app 写）：递增 fencing_token 并阻断 Worker-2 后续写入
	ks, affected, err := store.SetOwnerKillSwitch(ctxExpired, autpg.SetOwnerKillSwitchParams{
		OwnerPersonID: owner, Active: true, Reason: "主人暂停自主活动",
	})
	if err != nil || !ks.Active || affected != 1 {
		t.Fatalf("开启角色级急停失败: ks=%+v affected=%d err=%v", ks, affected, err)
	}
	if _, err := store.SaveCheckpoint(ctxExpired, autpg.SaveCheckpointParams{
		OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "worker-2", FencingToken: t2.FencingToken,
		CheckpointJSON: json.RawMessage(`{"after_kill":true}`),
	}); !errors.Is(err, autpg.ErrInvalidTransition) && !errors.Is(err, autpg.ErrStaleFencingToken) {
		t.Fatalf("急停后 Worker-2 写入必须被拒绝，实际: %v", err)
	}
	ksState, err := store.CheckKillSwitch(ctxExpired, owner, "media_watch")
	if err != nil || !ksState.Active || ksState.EffectiveScope != autpg.KillSwitchScopeOwner {
		t.Fatalf("查询三级急停状态异常: state=%+v err=%v", ksState, err)
	}
}
