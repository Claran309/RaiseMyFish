package inmem_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

func TestHistoryRecall(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		for _, n := range []int{17, 32, 0} {
			name := fmt.Sprint(n)
			if n == 0 {
				name = "isolation"
			}
			t.Run(backend+"/"+name, func(t *testing.T) {
				f := fixture{t: t, ctx: t.Context()}
				if backend == "postgres" {
					s, _ := isolated(t, false)
					f.combined, f.w = s, s
				} else {
					b := inmem.New()
					m := b.Shadow()
					f.combined, f.w = m, inmem.NewWatermarkStore(m, b.EventLog)
				}
				if n == 0 {
					recallIsolation(t, f)
					return
				}
				recallBatch(t, f, n)
			})
		}
	}
}

func recallBatch(t *testing.T, f fixture, n int) {
	a, _ := pair(t, f)
	id := func(i int) string { return fmt.Sprintf("d%02d", i) }
	// 关键目标排在旧截断点之外，且证据最早，单靠时效也找不到。
	for i := 1; i <= n; i++ {
		e := experience(a, fmt.Sprintf("e%d", i), int64(i))
		f.add(e)
		if i == 1 {
			f.a = e
			continue
		}
		v := proposal(id(i-1), e, c.EpisodicNote).Value
		check(t, f.UpsertUnit(f.ctx, v))
	}
	target := proposal(id(n), f.a, c.EpisodicNote).Value
	target.Body = "对焦故障"
	check(t, f.UpsertUnit(f.ctx, target))
	for i := 0; i < (n+9)/10; i++ {
		f.apply(f.start(fmt.Sprintf("seed%d", i), "l2"))
	}
	e := experience(a, "repair", int64(n+1))
	e.Body = "对焦故障检修完成"
	f.add(e)
	x := f.start("repair", "l2")
	want := []string{id(n)}
	for i := n - 1; i >= n-15; i-- {
		want = append(want, id(i))
	}
	assertHistory(t, x.Snapshot, want)
	if !slices.Contains(x.Snapshot.Dependencies.Privacy, f.a.ID) {
		t.Fatal("缺少关键目标的隐私依赖")
	}
	badCAS := func(x c.ConsolidationCommit, ch c.Change) {
		t.Helper()
		x.Proposal.Noop = false
		x.Proposal.Changes = []c.Change{ch}
		if _, err := f.CommitConsolidation(f.ctx, x); !errors.Is(err, c.ErrConflict) {
			t.Fatalf("%s 版本冲突应拒绝，得到 %v", ch.Op, err)
		}
	}
	ch := proposal("replacement", e, c.EpisodicNote)
	ch.Op = "supersede"
	ch.Value.Body = e.Body
	ch.Value.SupersedesID = "missing"
	ch.Value.SupersedesVersion = 1
	rejectChange(t, f, x, ch)
	ch.Value.SupersedesID = id(n)
	ch.Value.SupersedesVersion = 2
	badCAS(x, ch)
	ch.Value.SupersedesVersion = 1
	f.apply(x, ch)
	next := experience(a, "confirm", int64(n+2))
	next.Body = e.Body
	f.add(next)
	x = f.start("close", "l2")
	want[0] = "replacement"
	assertHistory(t, x.Snapshot, want)
	if !slices.Contains(x.Snapshot.Dependencies.Privacy, f.a.ID) {
		t.Fatal("取代后丢失隐私依赖")
	}
	ch = c.Change{Op: "expire", Value: x.Snapshot.Dependencies.History[0]}
	ch.Value.Version = 2
	badCAS(x, ch)
	ch.Value.Version = 1
	f.apply(x, ch)
	recent := slices.Concat(want[1:], []string{id(n - 16)})
	req := f.request("fallback", "l2")
	read := func() {
		snap, err := f.Snapshot(f.ctx, req, x.Snapshot.Limits)
		check(t, err)
		assertHistory(t, snap, recent)
	}
	read()
	unrelated := experience(a, "unrelated", int64(n+3))
	unrelated.Body = "晴天散步"
	f.add(unrelated)
	read()
	// 下一页即便命中最早的条目，也不能参与本页评分。
	v := proposal("hidden", f.a, c.EpisodicNote).Value
	v.Body = "月球"
	check(t, f.UpsertUnit(f.ctx, v))
	later := experience(a, "later", int64(n+4))
	later.Body = "月球"
	f.add(later)
	one := x.Snapshot.Limits
	one.Page = 1
	snap, err := f.Snapshot(f.ctx, req, one)
	check(t, err)
	assertHistory(t, snap, recent)
	one.Tokens = snap.Input().Tokens() - 1
	short, err := f.Snapshot(f.ctx, req, one)
	check(t, err)
	assertHistory(t, short, recent[:15])
	if short.Input().Tokens() > one.Tokens {
		t.Fatal("超过快照预算")
	}
}

func assertHistory(t *testing.T, s c.PartitionSnapshot, want []string) {
	t.Helper()
	var got []string
	for _, v := range s.Dependencies.History {
		got = append(got, v.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("召回 %v，期望 %v", got, want)
	}
}

func recallIsolation(t *testing.T, f fixture) {
	a, b := pair(t, f)
	a, err := f.Bind(f.ctx, change(a), a.PersonID, true)
	check(t, err)
	b, err = f.Bind(f.ctx, change(b), b.PersonID, true)
	check(t, err)
	scopes := []p.Access{
		{Scope: event.ScopePublic},
		{Scope: event.ScopeRoom, ThreadID: "east", Channel: a.Channel},
		{Scope: event.ScopeRoom, ThreadID: "west", Channel: a.Channel},
		{Scope: event.ScopeUserPrivate, OwnerPersonID: a.PersonID},
		{Scope: event.ScopeUserPrivate, OwnerPersonID: b.PersonID},
	}
	for i, access := range scopes {
		who := a
		if i == 4 {
			who = b
		}
		e := experience(who, fmt.Sprintf("scope%d", i), int64(i+1))
		e.Access = access
		e.Body = "对焦故障"
		f.add(e)
		if i == 0 {
			f.a = e
		}
		v := proposal(e.ID, e, c.EpisodicNote).Value
		v.Body = e.Body
		check(t, f.UpsertUnit(f.ctx, v))
	}
	limits := c.Limits{Count: 10, Page: 10, Tokens: 8192}
	req := f.request("isolation", "l2")
	read := func(want ...string) {
		snap, err := f.Snapshot(f.ctx, req, limits)
		check(t, err)
		assertHistory(t, snap, want)
	}
	for i, access := range scopes {
		req.Access = access
		read(fmt.Sprintf("scope%d", i))
	}
	req.Access = f.a.Access
	f.apply(f.start("consume", "l2"))
	now := time.Now().UTC().Truncate(time.Second)
	for i, age := range []time.Duration{25 * time.Hour, time.Hour} {
		v := proposal(fmt.Sprintf("intent%d", i), f.a, c.OpenIntent).Value
		v.Body = f.a.Body
		v.ValidFrom = now.Add(-age)
		v.ValidUntil = v.ValidFrom.Add(24 * time.Hour)
		check(t, f.UpsertUnit(f.ctx, v))
	}
	req.Trigger = c.IntentTrigger
	read("intent1", "scope0")
	f.enqueue(req)
	stale := f.claim(req)
	check(t, f.ApplyTombstone(f.ctx, stone(f.a, c.PrivacyDelete)))
	if _, err := f.CommitConsolidation(f.ctx, stale); !errors.Is(err, c.ErrConflict) {
		t.Fatalf("删除后旧快照应冲突，得到 %v", err)
	}
	read()
}
