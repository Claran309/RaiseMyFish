//go:build integration

package pg_test

import (
	"testing"
)

// 复用非 public 隔离 schema，避免仅在默认搜索路径下碰巧通过。
// 以目录中的真实权限、外键列配对和返回类型审计迁移。
func TestPG17AutonomySchemaBoundary(t *testing.T) {
	store, _ := openIsolatedAutonomyPG(t, 1)
	db := store.DB.WithContext(t.Context())
	var tables, protected int
	if err := db.Raw(`SELECT count(*), count(*) FILTER (WHERE c.relrowsecurity AND c.relforcerowsecurity
 AND c.relowner <> 'companion_app'::regrole)
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=current_schema() AND c.relkind='r'
 AND c.relname IN ('autonomous_sessions','autonomous_step_attempts','autonomous_episodes',
 'autonomous_budget_buckets','autonomous_budget_reservations','autonomous_kill_switches')`).Row().Scan(&tables, &protected); err != nil || tables != 6 || protected != 6 {
		t.Fatalf("六表强制隔离异常 tables=%d protected=%d err=%v", tables, protected, err)
	}
	var children, unsafe int
	if err := db.Raw(`WITH links AS (
 SELECT c.conrelid, c.confrelid, EXISTS (
 SELECT 1 FROM unnest(c.conkey,c.confkey) AS keys(src,dst)
 JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=keys.src
 JOIN pg_attribute b ON b.attrelid=c.confrelid AND b.attnum=keys.dst
 WHERE a.attname='owner_person_id' AND b.attname='owner_person_id') AS bound
 FROM pg_constraint c JOIN pg_class r ON r.oid=c.conrelid
 WHERE c.contype='f' AND r.relnamespace=current_schema()::regnamespace
 AND starts_with(r.relname,'autonomous_'))
 SELECT count(DISTINCT conrelid) FILTER (WHERE confrelid='autonomous_sessions'::regclass),
 count(*) FILTER (WHERE NOT bound) FROM links`).Row().Scan(&children, &unsafe); err != nil || children < 3 || unsafe != 0 {
		t.Fatalf("跨角色外键保护异常 children=%d unsafe=%d err=%v", children, unsafe, err)
	}
	var tickets int
	if err := db.Raw(`SELECT count(*) FROM pg_proc p
 WHERE p.pronamespace=current_schema()::regnamespace AND p.prosecdef
 AND pg_get_function_result(p.oid)='TABLE(owner_person_id text, session_id text)'
 AND EXISTS (SELECT 1 FROM unnest(p.proconfig) cfg WHERE cfg IN ('search_path=""','search_path='))
 AND has_function_privilege('companion_app',p.oid,'EXECUTE')
 AND NOT EXISTS (SELECT 1 FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) acl
 WHERE acl.privilege_type='EXECUTE' AND acl.grantee NOT IN (p.proowner,'companion_app'::regrole))`).Row().Scan(&tickets); err != nil || tickets != 1 {
		t.Fatalf("最小权限领票函数数量=%d err=%v", tickets, err)
	}
}
