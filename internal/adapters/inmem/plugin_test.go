package inmem_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	p "RaiseMyFish/internal/core/plugin"
	"testing"
	"time"
)

type pluginStore interface {
	p.KVStore
	p.PrototypeStore
}

func TestPluginMemory(t *testing.T) { testPlugin(t, inmem.NewPluginStore()) }
func TestPluginPG(t *testing.T)     { _, db := isolated(t, true); testPlugin(t, pg.NewPluginStore(db)) }
func testPlugin(t *testing.T, s pluginStore) {
	ctx := t.Context()
	past := time.Now().Add(-time.Hour)
	check(t, s.Put(ctx, "a", "key", []byte("1"), &past))
	check(t, s.Put(ctx, "b", "key", []byte("2"), nil))
	if _, ok, e := s.Get(ctx, "a", "key"); ok || e != nil {
		t.Fatal(ok, e)
	}
	if n, e := s.CleanupExpired(ctx, "b"); n != 0 || e != nil {
		t.Fatal(n, e)
	}
	if n, e := s.CleanupExpired(ctx, "a"); n != 1 || e != nil {
		t.Fatal(n, e)
	}
	check(t, s.Delete(ctx, "a", "key"))
	if v, ok, e := s.Get(ctx, "b", "key"); !ok || string(v) != "2" || e != nil {
		t.Fatal(ok, e)
	}
	v := make([]float32, 1024)
	v[0] = 0.5
	items := []p.Prototype{{Kind: "pos", Phrase: "sample", Embedding: v}, {Kind: "neg", Phrase: "other"}}
	check(t, s.Replace(ctx, "a", items))
	check(t, s.Replace(ctx, "b", items))
	if s.Replace(ctx, "b", append(items, items[0])) == nil {
		t.Fatal("重复")
	}
	check(t, s.Replace(ctx, "a", nil))
	rows, e := s.List(ctx, "b")
	check(t, e)
	if len(rows) != 2 || rows[0].Embedding[0] != 0.5 {
		t.Fatal("隔离")
	}
	rows[0].Embedding[0] = 0
	rows, e = s.List(ctx, "b")
	check(t, e)
	if rows[0].Embedding[0] != 0.5 {
		t.Fatal("别名")
	}
}
