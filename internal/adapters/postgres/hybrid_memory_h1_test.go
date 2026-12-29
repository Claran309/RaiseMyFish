package postgres_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	m "RaiseMyFish/internal/core/memory"
	p "RaiseMyFish/internal/core/person"
	"fmt"
	"testing"
	"time"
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
	for _, mode := range []string{"", "shared_all", "scheme_c"} {
		if mode != "" {
			if setter, ok := s.(interface{ SetCrossChannelMode(string) }); ok {
				setter.SetCrossChannelMode(mode)
			}
		}
		unverified := other
		unverified.AllowPrivateChannel = false
		for _, u := range []p.Audience{group, owner, other, unverified} {
			hits, err := s.RecallExperiences(ctx, u, c.RecallQuery{Query: "系统内核哨兵"})
			must(err)
			if (len(hits) > 0) != (u == owner) {
				t.Fatal("系统记忆越权", mode, u, hits)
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
		}{{group, "私密记录"}, {owner, "山茶海棠"}} {
			hits, err := s.RecallExperiences(ctx, pair.a, c.RecallQuery{Query: pair.query})
			must(err)
			if (len(hits) > 0) != (mode == "shared_all") {
				t.Fatal(mode, hits)
			}
		}
	}
}
