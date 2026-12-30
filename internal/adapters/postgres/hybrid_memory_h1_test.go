package postgres_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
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
		if _, err := db.Events.Append(t.Context(), event.Event{
			ID:         "src-cold-apple",
			Channel:    event.ChannelQQ,
			ThreadID:   "qq:fish:private:cold",
			ActorID:    "cold",
			Scope:      event.ScopeUserPrivate,
			Kind:       event.KindMessage,
			Source:     "onebot",
			Text:       "冷启动私聊苹果",
			OccurredAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		checkModes(t, s)
		var mode, sharedDM string
		if err := pool.QueryRowContext(t.Context(), "SELECT coalesce(current_setting('app.cross_channel_mode',true),''),coalesce(current_setting('app.shared_dm_person_id',true),'')").Scan(&mode, &sharedDM); err != nil || mode != "" || sharedDM != "" {
			t.Fatal(err, mode, sharedDM)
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
	add(6, cold, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: coldID.PersonID}, "冷启动私聊经历", nil)
	if setter, ok := s.(interface{ SetCrossChannelMode(string) }); ok {
		setter.SetCrossChannelMode("shared_all")
	}
	_, err = s.UpsertCoreMemory(ctx, cold, m.CoreMemoryInput{Summary: "冷启动私聊苹果", CanonicalKey: "cold_apple", SourceEventID: "src-cold-apple", WriteKey: "wk-cold-apple", Origin: "micro_extract"})
	must(err)
	if setter, ok := s.(interface{ SetCrossChannelMode(string) }); ok {
		setter.SetCrossChannelMode("scheme_c")
	}
	_, err = s.UpsertCoreMemory(ctx, owner, m.CoreMemoryInput{Summary: "大群约定", CanonicalKey: "large", Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: group.ThreadID, Origin: "owner_shared"})
	must(err)
	for _, mode := range []string{"", "shared_all", "scheme_c"} {
		if mode != "" {
			if setter, ok := s.(interface{ SetCrossChannelMode(string) }); ok {
				setter.SetCrossChannelMode(mode)
			}
		}

		for _, ch := range []event.Channel{event.ChannelLive, event.ChannelComment} {
			for _, thread := range []string{"fixture", ""} {
				u := p.Audience{Account: p.Account{Channel: ch, ExternalUserID: "viewer"}, ThreadID: thread}
				want := mode == "shared_all" && thread != ""
				rows, err := s.ListCoreMemory(ctx, u, 10)
				must(err)
				found := false
				for _, row := range rows {
					if row.Scope != event.ScopeUserPrivate {
						t.Fatalf("房间核心记忆越权 %v", row.Scope)
					}
					found = found || row.Summary == "冷启动私聊苹果"
				}
				if found != want {
					t.Errorf("核心记忆 %s %s %q got=%v", mode, ch, thread, found)
				}
				for _, query := range []string{"私密记录", "系统内核哨兵"} {
					hits, err := s.RecallExperiences(ctx, u, c.RecallQuery{Query: query})
					must(err)
					if (len(hits) > 0) != (want && query == "私密记录") {
						t.Errorf("经历 %s %s %q %s got=%d", mode, ch, thread, query, len(hits))
					}
				}
			}
		}
		unverified := other
		unverified.AllowPrivateChannel = false
		forgedCold := cold
		forgedCold.PersonID = p.OwnerID
		for _, u := range []p.Audience{group, owner, other, unverified, cold, forgedCold} {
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
			hasRoom, hasSelfCold, hasOwnerPriv := false, false, false
			for _, r := range rows {
				switch r.Summary {
				case "大群约定":
					hasRoom = true
				case "冷启动私聊苹果":
					hasSelfCold = true
				case "私聊":
					hasOwnerPriv = true
				}
			}
			if hasRoom != (mode == "shared_all") {
				t.Errorf("群记忆 %s %v", mode, rows)
			}
			if user == cold && hasSelfCold != (mode == "shared_all") {
				t.Errorf("普通私聊读回本人核心记忆 %s %v", mode, rows)
			}
			if user == other && hasSelfCold {
				t.Errorf("跨用户私聊越权读取他人核心记忆 %s %v", mode, rows)
			}
			if hasOwnerPriv {
				t.Errorf("普通用户私聊越权读取主人核心记忆 %s %v", mode, rows)
			}
			hits, err := s.(interface {
				RecallCoreMemory(context.Context, p.Audience, c.RecallQuery) ([]m.CoreMemoryIndex, error)
			}).RecallCoreMemory(ctx, user, c.RecallQuery{Query: "大群约定"})
			must(err)
			if (len(hits) > 0) != (mode == "shared_all") {
				t.Errorf("群检索 %s %v", mode, hits)
			}
		}
		// R3 F-01: 普通未验证 QQ 用户私聊可检索本人核心记忆与私聊经历，但严禁跨用户读取他人私密或伪造主人身份。
		coldCoreHits, err := s.(interface {
			RecallCoreMemory(context.Context, p.Audience, c.RecallQuery) ([]m.CoreMemoryIndex, error)
		}).RecallCoreMemory(ctx, cold, c.RecallQuery{Query: "冷启动私聊苹果"})
		must(err)
		if (len(coldCoreHits) > 0) != (mode == "shared_all") {
			t.Errorf("普通私聊核心记忆检索 %s %v", mode, coldCoreHits)
		}
		coldExpHits, err := s.RecallExperiences(ctx, cold, c.RecallQuery{Query: "冷启动私聊经历"})
		must(err)
		if (len(coldExpHits) > 0) != (mode == "shared_all") {
			t.Errorf("普通私聊经历检索 %s %v", mode, coldExpHits)
		}
		for _, u := range []p.Audience{cold, forgedCold} {
			leakOther, err := s.RecallExperiences(ctx, u, c.RecallQuery{Query: "私密记录"})
			must(err)
			if len(leakOther) > 0 {
				t.Errorf("普通私聊越权读取他人私聊经历 %s %v %v", mode, u, leakOther)
			}
			leakOwner, err := s.ListCoreMemory(ctx, u, 10)
			must(err)
			for _, r := range leakOwner {
				if r.Summary == "私聊" {
					t.Errorf("伪造或普通私聊越权读取主人核心记忆 %s %v %v", mode, u, leakOwner)
				}
			}
		}
		v, err := s.ListCoreMemory(ctx, group, 10)
		must(err)
		if (len(v) == 2) != (mode == "shared_all") {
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
		for _, u := range []p.Audience{owner, forged, group, {Account: p.Account{Channel: event.ChannelLive}, ThreadID: "fixture"}, {Account: p.Account{Channel: event.ChannelComment}, ThreadID: "fixture"}} {
			rows, err := s.ListCoreMemory(ctx, u, 8)
			if err != nil || (len(rows) > 0) != (u == owner) {
				t.Fatal(mode, u, rows, err)
			}
		}
	}
}

// 绕过应用查询过滤，直接验证共享角色在公开房间看不到自主经历。
func TestS4BPG17SelfRLS(t *testing.T) {
	db, _, ident, at := memoryFixture(t)
	ctx := pg.WithSimNow(t.Context(), at)
	if err := pg.NewGrowthStore(db).RecordGrowthExperience(ctx, memoryInput(ident, at, 1, p.Access{Scope: c.GrowthScopeSelf})); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []event.Channel{event.ChannelLive, event.ChannelComment} {
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL ROLE companion_shared_all").Error; err != nil {
				return err
			}
			if err := tx.Exec(`SELECT set_config('app.cross_channel_mode','shared_all',true),set_config('app.scope','room',true),
 set_config('app.channel',?,true),set_config('app.thread_id','fixture',true)`, ch).Error; err != nil {
				return err
			}
			var n int
			if err := tx.Raw("SELECT count(*) FROM cog_experience WHERE scope='self'").Row().Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				return fmt.Errorf("%s 读取到自主经历", ch)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
