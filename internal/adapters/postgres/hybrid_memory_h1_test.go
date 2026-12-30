package postgres_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	m "RaiseMyFish/internal/core/memory"
	p "RaiseMyFish/internal/core/person"
	"context"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestH1Modes(t *testing.T) {
	t.Run("inmem", func(t *testing.T) { checkModes(t, inmem.NewShadowStore()) })
	t.Run("postgres", func(t *testing.T) {
		db, s, _ := openIsolatedPGForExperience(t)
		pool, err := db.DB.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(1)
		checkModes(t, s)
		var mode string
		if err := pool.QueryRowContext(t.Context(), "SELECT coalesce(current_setting('app.cross_channel_mode',true),'')").Scan(&mode); err != nil || mode != "" {
			t.Fatal(err, mode)
		}
		// 核验 companion_shared_all 最小权限属性、无成员提权、无 GUC fail-closed 及受限表 42501 拒绝。
		var badAttr bool
		if err := db.DB.WithContext(t.Context()).Raw(`
			SELECT (r.rolsuper OR r.rolbypassrls OR r.rolcreatedb OR r.rolcreaterole OR r.rolcanlogin OR r.rolinherit
				OR EXISTS(SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid))
			FROM pg_roles r WHERE r.rolname = 'companion_shared_all'`).Row().Scan(&badAttr); err != nil || badAttr {
			t.Fatalf("companion_shared_all 最小权限校验失败: err=%v badAttr=%v", err, badAttr)
		}
		if err := db.DB.WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL ROLE companion_shared_all").Error; err != nil {
				return err
			}
			for _, tbl := range []string{"core_memory_index", "cog_experience"} {
				var n int64
				if err := tx.Raw("SELECT count(*) FROM " + tbl).Row().Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					t.Fatalf("无 GUC 时 companion_shared_all 读取 %s 必须 fail-closed 返回 0 行，实际 %d", tbl, n)
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("companion_shared_all fail-closed 校验失败: %v", err)
		}
		for _, stmt := range []string{
			"SELECT count(*) FROM cog_episode",
			"SELECT count(*) FROM episode_access_stats",
			"SELECT count(*) FROM episodic_rollups",
			"SELECT count(*) FROM event_outbox",
			"DELETE FROM cog_experience",
			"DELETE FROM core_memory_index",
		} {
			denied := db.DB.WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
				if err := tx.Exec("SET LOCAL ROLE companion_shared_all").Error; err != nil {
					return err
				}
				return tx.Exec(stmt).Error
			})
			if denied == nil {
				t.Fatalf("companion_shared_all 执行受限语句 %q 必须被权限拒绝", stmt)
			}
		}
	})
}
func checkModes(t *testing.T, s schemeStore) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	bind := func(name string, owner bool) p.Audience {
		a := p.Account{Channel: event.ChannelQQ, ExternalUserID: name}
		v, err := s.ResolveOrCreate(ctx, a)
		must(err)
		target := v.PersonID
		if owner {
			target = p.OwnerID
		}
		v, err = s.Bind(ctx, p.Change{Account: a, Version: v.Version, Operator: p.OwnerID, At: time.Now(), Reason: "授权夹具"}, target, true)
		must(err)
		return p.Audience{Account: a, PersonID: v.PersonID, IsPrivate: true, AllowPrivateChannel: true, ThreadID: "qq:dm:" + name}
	}
	dm, other, owner := bind("test_alpha", false), bind("test_beta", false), bind("test_owner", true)
	group := dm
	group.ThreadID = "qq:group:large"
	group.IsPrivate = false
	room := p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: group.ThreadID}
	add := func(seq int64, a p.Audience, access p.Access, text string, vec []float32) {
		key := fmt.Sprintf("scheme-%d", seq)
		_, err := s.IngestExperience(ctx, c.ExperienceIngestInput{ID: key, SourceEventID: "src-" + key, SourceSeq: seq, Original: a.Account, Access: access, IngestSource: c.IngestInboundEvent, Body: text, Embedding: vec})
		must(err)
	}
	add(1, dm, room, "山茶与海棠", nil)
	add(2, dm, room, "星际旅行", makeUnitVector(2))
	add(3, other, room, "山茶海棠", nil)
	add(4, dm, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: dm.PersonID}, "私密记录", nil)

	add(5, owner, p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID}, "系统内核哨兵", nil)
	_, err := s.UpsertCoreMemory(ctx, owner, m.CoreMemoryInput{Summary: "私聊", CanonicalKey: "fixture"})
	must(err)
	coldID, err := s.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "cold"})
	must(err)
	cold := p.Audience{Account: coldID.Account, PersonID: coldID.PersonID, IsPrivate: true, ThreadID: "qq:fish:private:cold"}
	_, err = s.UpsertCoreMemory(ctx, owner, m.CoreMemoryInput{Summary: "大群约定", CanonicalKey: "large", Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: group.ThreadID, Origin: "owner_shared"})
	must(err)
	for _, mode := range []string{"", "shared_all", "scheme_c"} {
		if mode != "" {
			if setter, ok := s.(interface{ SetCrossChannelMode(string) }); ok {
				setter.SetCrossChannelMode(mode)
			}
		}
		unverified := other
		unverified.AllowPrivateChannel = false
		for _, u := range []p.Audience{group, owner, other, unverified, cold} {
			hits, err := s.RecallExperiences(ctx, u, c.RecallQuery{Query: "系统内核哨兵"})
			must(err)
			if (len(hits) > 0) != (u == owner) {
				t.Fatal("系统记忆越权", mode, u, hits)
			}
		}
		public, err := s.QueryExperiences(ctx, c.ExperienceQuery{Audience: cold, PublicInteractionsOnly: true, Limit: 3})
		must(err)
		if (len(public) == 3) != (mode == "shared_all") {
			t.Fatal("公开互动", mode, public)
		}
		for _, user := range []p.Audience{cold, other} {
			rows, err := s.ListCoreMemory(ctx, user, 10)
			must(err)
			if (len(rows) == 1 && rows[0].Summary == "大群约定") != (mode == "shared_all") {
				t.Errorf("群记忆 %s %v", mode, rows)
			}
			hits, err := s.(interface {
				RecallCoreMemory(context.Context, p.Audience, c.RecallQuery) ([]m.CoreMemoryIndex, error)
			}).RecallCoreMemory(ctx, user, c.RecallQuery{Query: "大群约定"})
			must(err)
			if (len(hits) > 0) != (mode == "shared_all") {
				t.Errorf("群检索 %s %v", mode, hits)
			}
		}
		v, err := s.ListCoreMemory(ctx, group, 10)
		must(err)
		if (len(v) == 1) != (mode == "shared_all") {
			t.Fatal(mode, v)
		}
		for _, pair := range []struct {
			a     p.Audience
			query string
		}{{group, "私密记录"}, {owner, "山茶海棠"}, {cold, "山茶海棠"}} {
			timeline, err := s.RecentTimeline(ctx, pair.a, c.TimelineQuery{ThreadID: pair.a.ThreadID})
			must(err)
			found := false
			for _, item := range timeline {
				if item.Body == pair.query {
					found = true
				}
			}
			if found != (mode == "shared_all") {
				t.Errorf("时间线 %s %s", mode, pair.query)
			}
			hits, err := s.RecallExperiences(ctx, pair.a, c.RecallQuery{Query: pair.query})
			must(err)
			if (len(hits) > 0) != (mode == "shared_all") {
				t.Fatal(mode, hits)
			}
		}
	}
}

func TestS4PG17SystemCore(t *testing.T) {
	db, s, _ := openIsolatedPGForExperience(t)
	ctx := t.Context()
	if err := s.BindOwnerIdentities(ctx, event.ChannelQQ, []string{"owner-fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := db.DB.WithContext(ctx).Exec(`INSERT INTO core_memory_index(id,scope,person_id,owner_person_id,canonical_key,summary,source_receipt_id)
VALUES('system-core','system','person:owner','person:owner','system-only','系统哨兵','receipt-system')`).Error; err != nil {
		t.Fatal(err)
	}
	owner := p.Audience{Account: p.Account{Channel: event.ChannelQQ, ExternalUserID: "owner-fixture"}, PersonID: p.OwnerID, ThreadID: "qq:private:owner-fixture", IsPrivate: true, AllowPrivateChannel: true}
	forged := owner
	forged.ExternalUserID = "cold"
	group := owner
	group.ThreadID = "qq:group:fixture"
	group.IsPrivate = false
	for _, mode := range []string{"scheme_c", "shared_all"} {
		s.SetCrossChannelMode(mode)
		for _, u := range []p.Audience{owner, forged, group} {
			rows, err := s.ListCoreMemory(ctx, u, 8)
			if err != nil || (len(rows) > 0) != (u == owner) {
				t.Fatal(mode, u, rows, err)
			}
		}
	}
}
