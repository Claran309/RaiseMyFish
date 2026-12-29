package postgres_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	m "RaiseMyFish/internal/core/memory"
	p "RaiseMyFish/internal/core/person"
)

type schemeStore interface {
	p.Store
	m.CoreMemoryStore
	m.LexicalSearcher
	c.ExperienceService
	c.ExperienceRetriever
	SetTrustedOwnerRoom(context.Context, m.TrustedOwnerRoom) error
}

func TestSchemeCInmem(t *testing.T) { exerciseScheme(t, inmem.NewShadowStore(), nil) }
func TestPG17SchemeC(t *testing.T) {
	store, s, _ := openIsolatedPGForExperience(t)
	observed := false
	err := store.DB.Callback().Row().Before("gorm:row").Register("test:observe_halfvec", func(tx *gorm.DB) {
		if !strings.Contains(tx.Statement.SQL.String(), "ORDER BY d.embedding_half <=>") {
			return
		}
		var scan, ef string
		if err := tx.Statement.ConnPool.QueryRowContext(t.Context(), "SELECT current_setting('hnsw.iterative_scan'),current_setting('hnsw.ef_search')").Scan(&scan, &ef); err != nil || scan != "relaxed_order" || ef != "150" {
			t.Errorf("向量参数 %q %q %v", scan, ef, err)
		}
		observed = true
	})
	if err != nil {
		t.Fatal(err)
	}
	exerciseScheme(t, s, s)
	err = pg.WithSystemTxOptions(t.Context(), store.DB, pg.ScopedTxOptions{}, func(tx *gorm.DB) error {
		var ok bool
		err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM core_memory_index old JOIN core_memory_index n
 ON n.person_id=old.person_id AND n.canonical_key=old.canonical_key AND old.valid_until=n.valid_from
 WHERE old.status='superseded' AND n.status='active' AND old.summary='红茶' AND n.summary='绿茶')
 AND (SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace
 AND relname IN ('trusted_owner_rooms','core_memory_index') AND relrowsecurity AND relforcerowsecurity
 AND has_table_privilege('companion_app',oid,'SELECT') AND NOT has_table_privilege('companion_app',oid,'INSERT,UPDATE,DELETE'))=2
 AND EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=current_schema() AND indexname='cog_exp_lex' AND indexdef LIKE '%USING gin (lex_tsv)%')
 AND EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=current_schema() AND indexname='cog_exp_half_hot' AND indexdef LIKE '%halfvec_cosine_ops%')`).Row().Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("版本区间、索引或权限不符合契约")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !observed {
		t.Fatal("未执行 halfvec 分支")
	}
}
func exerciseScheme(t *testing.T, s schemeStore, db *pg.ShadowStore) {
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
	q := c.RecallQuery{Query: "山茶海棠", Embedding: makeUnitVector(2)}
	hits, err := s.RecallExperiences(ctx, dm, q)
	must(err)
	if len(hits) != 2 || hits[0].Experience.ID != "scheme-2" || hits[1].Experience.ID != "scheme-1" || math.Abs(hits[0].Score-.65/61) > 1e-10 || math.Abs(hits[1].Score-.35/61) > 1e-10 {
		t.Fatalf("混合命中 %+v", hits)
	}
	for _, v := range [][]float32{nil, {1, 2}} {
		q.Embedding = v
		hits, err = s.RecallExperiences(ctx, dm, q)
		must(err)
		if len(hits) != 1 || hits[0].Experience.ID != "scheme-1" {
			t.Fatalf("词法降级 %+v", hits)
		}
	}
	ids, err := s.SearchLexical(ctx, dm, q.Query, 5)
	must(err)
	if len(ids) != 1 || ids[0] != "scheme-1" {
		t.Fatal(ids)
	}
	in := m.CoreMemoryInput{CanonicalKey: "drink", Summary: "红茶", Embedding: makeUnitVector(1)}
	old, err := s.UpsertCoreMemory(ctx, dm, in)
	must(err)
	in.Summary = "绿茶"
	rec, err := s.UpsertCoreMemory(ctx, dm, in)
	must(err)
	if rec.ReceiptID == "" || rec.ReceiptID == old.ReceiptID || rec.Status != "committed" || rec.ValidFrom.IsZero() || rec.Origin != "user_told" {
		t.Fatal(rec)
	}
	rows, err := s.ListCoreMemory(ctx, dm, 5)
	must(err)
	if len(rows) != 1 || rows[0].Summary != "绿茶" || rows[0].SourceReceiptID != rec.ReceiptID {
		t.Fatal(rows)
	}
	for _, a := range []p.Audience{group, other} {
		rows, err = s.ListCoreMemory(ctx, a, 5)
		must(err)
		if len(rows) != 0 {
			t.Fatal("私聊泄露")
		}
	}
	if _, err = s.UpsertCoreMemory(ctx, group, in); err == nil {
		t.Fatal("群聊写入")
	}
	in.Taint = "untrusted_external"
	if _, err = s.UpsertCoreMemory(ctx, dm, in); err == nil {
		t.Fatal("外部污点写入")
	}
	shared := m.CoreMemoryInput{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:source", CanonicalKey: "global", Summary: "通用约定", SharedCrossChannel: true}
	if _, err = s.UpsertCoreMemory(ctx, dm, shared); err == nil {
		t.Fatal("越权共享")
	}
	_, err = s.UpsertCoreMemory(ctx, owner, shared)
	must(err)
	shared.CanonicalKey = "limited"
	shared.SharedCrossChannel = false
	shared.Origin = "owner_shared"
	shared.Summary = "小群约定"
	_, err = s.UpsertCoreMemory(ctx, owner, shared)
	must(err)
	small := group
	small.ThreadID = "qq:group:small"
	cfg := m.TrustedOwnerRoom{Channel: small.Channel, ThreadID: small.ThreadID, Enabled: true, AddedBy: p.OwnerID}
	must(s.SetTrustedOwnerRoom(ctx, cfg))
	live := p.Audience{Account: p.Account{Channel: event.ChannelLive}, ThreadID: "live:public"}
	if err := s.SetTrustedOwnerRoom(ctx, m.TrustedOwnerRoom{Channel: live.Channel, ThreadID: live.ThreadID, AddedBy: p.OwnerID, Enabled: true}); err == nil {
		t.Fatal("直播间加入可信群")
	}
	for _, a := range []p.Audience{small, group, live, {}} {
		want := 1
		if a == small {
			want = 2
		}
		rows, err = s.ListCoreMemory(ctx, a, 5)
		must(err)
		if len(rows) != want {
			t.Fatalf("共享条目 %s %d != %d", a.ThreadID, len(rows), want)
		}
		if db == nil {
			continue
		}
		must(db.WithScopedTx(ctx, a, func(tx *gorm.DB) error {
			var n int
			var role string
			if err := tx.Raw("SELECT current_user,count(*) FILTER (WHERE scope='user_private') FROM cog_experience").Row().Scan(&role, &n); err != nil {
				return err
			}
			if role != "companion_app" || n != 0 {
				return fmt.Errorf("私聊泄露 %s %d", role, n)
			}
			if a == group {
				// 即使手动把标志改为真，非白名单房间也不能读取受限约定。
				if err := tx.Exec("SELECT set_config('app.trusted_owner_room','true',true)").Error; err != nil {
					return err
				}
			}
			var all []struct{ Scope string }
			if err := tx.Raw("SELECT * FROM core_memory_index").Scan(&all).Error; err != nil {
				return err
			}
			if len(all) != want {
				return fmt.Errorf("RLS 返回 %d 条", len(all))
			}
			for _, v := range all {
				if v.Scope != "room" {
					return fmt.Errorf("泄露 %s", v.Scope)
				}
			}
			return nil
		}))
	}
	if db != nil {
		must(db.SyncTrustedOwnerRooms(ctx, []string{small.ThreadID}))
		must(db.SyncTrustedOwnerRooms(ctx, nil))
		rows, err = s.ListCoreMemory(ctx, small, 5)
		must(err)
		if len(rows) != 1 {
			t.Fatal("配置移除后仍能读取小群约定")
		}
	}
	cfg.Enabled = false
	must(s.SetTrustedOwnerRoom(ctx, cfg))
	rows, err = s.ListCoreMemory(ctx, small, 5)
	must(err)
	if len(rows) != 1 {
		t.Fatal("撤销白名单失败")
	}
	if db != nil {
		must(db.WithScopedTx(ctx, dm, func(tx *gorm.DB) error {
			var n int
			if err := tx.Raw(`SELECT count(*) FROM cog_experience WHERE scope='room' AND
 ((id='scheme-1' AND lex_tsv @@ plainto_tsquery('simple','山茶 海棠')) OR (id='scheme-2' AND vector_dims(embedding_half)=1024))`).Row().Scan(&n); err != nil {
				return err
			}
			if n != 2 {
				return fmt.Errorf("跨场景索引 %d", n)
			}
			if err := tx.Raw(`SELECT count(*) FROM core_memory_index WHERE source_receipt_id=? AND vector_dims(embedding_half)=1024 AND lex_tsv @@ plainto_tsquery('simple','绿茶')`, rec.ReceiptID).Row().Scan(&n); err != nil {
				return err
			}
			if n != 1 {
				return fmt.Errorf("核心索引 %d", n)
			}
			return nil
		}))
	}
}
