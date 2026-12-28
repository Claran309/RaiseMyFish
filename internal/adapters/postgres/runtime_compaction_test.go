package postgres_test

import (
	"context"
	"testing"

	"gorm.io/gorm"

	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

type runtimeIdentities interface {
	EnsureOwnerPrivateTrust(context.Context, event.Channel, []string) error
	ResolveOrCreate(context.Context, p.Account) (p.ChannelIdentity, error)
}

func TestRuntimeStores(t *testing.T) {
	t.Run("inmem", func(t *testing.T) {
		s := inmem.NewShadowStore()
		checkRuntime(t, s, inmem.NewRuntimeStore(s), nil)
	})
	t.Run("PG17", func(t *testing.T) {
		db, s := openSingleConnIsolatedPGForRLS(t)
		checkRuntime(t, s, pg.NewRuntimeStore(db.DB), db.DB)
	})
}

func checkRuntime(t *testing.T, ids runtimeIdentities, s interface {
	c.ArtifactStore
	c.CompactionStore
}, db *gorm.DB) {
	ctx := t.Context()
	if err := ids.EnsureOwnerPrivateTrust(ctx, event.ChannelDM, []string{"alpha", "beta"}); err != nil {
		t.Fatal(err)
	}
	audience := func(name string) p.Audience {
		id, err := ids.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelDM, ExternalUserID: name})
		if err != nil {
			t.Fatal(err)
		}
		return p.Audience{Account: id.Account, PersonID: id.PersonID, ThreadID: "dm:test", IsPrivate: true, AllowPrivateChannel: true}
	}
	alice, bob := audience("alpha"), audience("beta")
	if alice.PersonID == bob.PersonID {
		t.Fatal("夹具身份重复")
	}
	room := p.Audience{Account: p.Account{Channel: event.ChannelQQ}, ThreadID: "qq:group:a"}
	other := room
	other.ThreadID = "qq:group:b"
	for _, a := range []p.Audience{alice, room} {
		k := c.RuntimeKey{ThreadID: a.ThreadID, Channel: a.Channel, Scope: event.ScopeRoom}
		if a.IsPrivate {
			k.Scope = event.ScopeUserPrivate
			k.OwnerID = a.PersonID
		}
		art := c.ToolArtifact{RuntimeKey: k, ID: a.ThreadID, ToolName: "test", Content: "前🐟鱼后", TokenEst: 4}
		if err := s.SaveArtifact(ctx, a, art); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveArtifact(ctx, a, art); err == nil {
			t.Fatal("重复写入")
		}
		page, ok, err := s.ReadArtifact(ctx, a, k, art.ID, 1, 2)
		if err != nil || !ok || page.Content != "🐟鱼" || page.ByteSize != len(art.Content) {
			t.Fatal(page, err)
		}
		if _, _, err := s.ReadArtifact(ctx, a, k, art.ID, -1, 1); err == nil {
			t.Fatal("负偏移")
		}
		x := c.CompactionSnapshot{RuntimeKey: k, ID: a.ThreadID, StartSeq: 1, EndSeq: 8, SummaryText: "摘要", SideConstraints: []c.SideConstraint{{Kind: "约定", Content: "待办"}}}
		if err := s.SaveCompaction(ctx, a, x); err != nil {
			t.Fatal(err)
		}
		x.SideConstraints[0].Content = "更改"
		x.ID += "-older"
		x.EndSeq = 5
		if err := s.SaveCompaction(ctx, a, x); err != nil {
			t.Fatal(err)
		}
		rows, err := s.ListCompactions(ctx, a, k, 2)
		if err != nil || len(rows) != 2 || rows[0].EndSeq != 8 || rows[1].EndSeq != 5 {
			t.Fatal(rows, err)
		}
		rows[0].SideConstraints[0].Content = "外部修改"
		got, ok, err := s.LatestCompaction(ctx, a, k)
		if err != nil || !ok || got.SideConstraints[0].Content != "待办" || got.TailKeepTurns != 14 {
			t.Fatal(got, err)
		}
		bad := other
		if a.IsPrivate {
			bad = bob
		}
		if _, ok, _ := s.ReadArtifact(ctx, bad, k, art.ID, 0, 1); ok {
			t.Fatal("越权读取产物")
		}
		if _, ok, _ := s.LatestCompaction(ctx, bad, k); ok {
			t.Fatal("越权读取快照")
		}
		x.ID += "-wrong"
		art.ID += "-wrong"
		if s.SaveCompaction(ctx, bad, x) == nil || s.SaveArtifact(ctx, bad, art) == nil {
			t.Fatal("越权写入")
		}
	}
	forged := alice
	forged.ExternalUserID = bob.ExternalUserID
	k := c.RuntimeKey{ThreadID: alice.ThreadID, Channel: alice.Channel, Scope: event.ScopeUserPrivate, OwnerID: alice.PersonID}
	if _, ok, err := s.ReadArtifact(ctx, forged, k, alice.ThreadID, 0, 1); err != nil || ok {
		t.Fatal("伪造身份", err)
	}
	if db == nil {
		return
	}
	var count int
	if err := db.Raw(`SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relname IN ('tool_artifacts','session_compactions') AND relrowsecurity AND relforcerowsecurity`).Row().Scan(&count); err != nil || count != 2 {
		t.Fatal("FORCE RLS", count, err)
	}
	// 不附加仓储 WHERE，直接检查 companion_app 可见行。
	for _, tc := range []struct {
		a p.Audience
		n int
	}{{alice, 1}, {bob, 0}, {room, 1}, {other, 0}, {forged, 0}, {p.Audience{}, 0}} {
		err := pg.WithScopedTx(ctx, db, tc.a, func(tx *gorm.DB) error {
			var artifacts, snapshots int
			var writable bool
			if err := tx.Raw(`SELECT (SELECT count(*) FROM tool_artifacts),(SELECT count(*) FROM session_compactions),
 has_table_privilege(current_user,'tool_artifacts','INSERT,UPDATE,DELETE') OR has_table_privilege(current_user,'session_compactions','INSERT,UPDATE,DELETE')`).Row().Scan(&artifacts, &snapshots, &writable); err != nil {
				return err
			}
			if artifacts != tc.n || snapshots != 2*tc.n || writable {
				t.Errorf("RLS 预期 %d 得到 %d/%d 可写 %v", tc.n, artifacts, snapshots, writable)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
