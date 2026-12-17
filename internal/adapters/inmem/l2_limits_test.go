package inmem_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	sc "RaiseMyFish/internal/runtime/shadowcog"
	"errors"
	"testing"
	"time"
)

func rejectChange(t *testing.T, f fixture, x c.ConsolidationCommit, ch c.Change) {
	t.Helper()
	x.Proposal.Noop = false
	x.Proposal.Changes = []c.Change{ch}
	if _, err := f.CommitConsolidation(f.ctx, x); !errors.Is(err, c.ErrRejected) {
		t.Fatalf("领域提交应拒绝 %s，得到 %v", ch.Op, err)
	}
}

func interestScope(t *testing.T, s stageA, w c.WatermarkStore, _ func() stageA) {
	ctx := t.Context()
	a, b := pair(t, s)
	a, err := s.Bind(ctx, change(a), a.PersonID, true)
	check(t, err)
	b, err = s.Bind(ctx, change(b), b.PersonID, true)
	check(t, err)
	f := fixture{combined: s, w: w, t: t, ctx: ctx}
	for i, scope := range []event.Scope{event.ScopePublic, event.ScopeRoom} {
		e := experience(a, string(scope), int64(i+1))
		if scope == event.ScopeRoom {
			e.Access = person.Access{Scope: scope, Channel: a.Channel, ThreadID: "room"}
		}
		f.a = e
		f.add(e)
		x := f.start(string(scope), "l2")
		rejectChange(t, f, x, proposal("bad", e, c.TentativeInterest))
		f.apply(x)
	}
	private := func(v person.ChannelIdentity, id string, n int64) c.ExperienceEvent {
		e := experience(v, id, n)
		e.Access = person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: v.PersonID}
		return e
	}
	foreign := private(b, "other", 3)
	f.add(foreign)
	f.a = private(a, "mine", 4)
	f.add(f.a)
	x := f.start("create", "l2")
	ch := proposal("interest", f.a, c.TentativeInterest)
	bad := ch
	bad.Value.EvidenceIDs = projection(f.a, foreign).EvidenceIDs
	rejectChange(t, f, x, bad)
	f.apply(x, ch)
	f.add(private(a, "update", 5))
	x = f.start("replace", "l2")
	ch.Op = "supersede"
	ch.Value.ID = "replacement"
	ch.Value.SupersedesID = "interest"
	ch.Value.SupersedesVersion = 1
	bad = ch
	bad.Value.EvidenceIDs = projection(foreign).EvidenceIDs
	rejectChange(t, f, x, bad)
	// 合法取代只引用本人历史证据。
	f.apply(x, ch)
}

func intentTTL(t *testing.T, s stageA, w c.WatermarkStore, _ func() stageA) {
	a, _ := pair(t, s)
	f := fixture{combined: s, w: w, t: t, ctx: t.Context(), a: experience(a, "A", 1)}
	f.add(f.a)
	x := f.start("create", "l2")
	ch := proposal("intent", f.a, c.OpenIntent)
	ch.Value.ValidFrom = time.Now().UTC()
	rejectMissingEnd := func() {
		bad := ch
		bad.Value.ValidUntil = time.Time{}
		bad.Value.ValidFrom = bad.Value.ValidUntil.Add(-time.Second)
		rejectChange(t, f, x, bad)
	}
	commit := func() {
		rejectMissingEnd()
		for _, ttl := range []time.Duration{48 * time.Hour, 0, time.Second - time.Nanosecond, 24*time.Hour + time.Nanosecond} {
			ch.Value.ValidUntil = ch.Value.ValidFrom.Add(ttl)
			rejectChange(t, f, x, ch)
		}
		ch.Value.ValidUntil = ch.Value.ValidFrom.Add(24 * time.Hour)
		f.apply(x, ch)
	}
	commit()
	f.add(experience(a, "B", 2))
	x = f.start("replace", "l2")
	ch = proposal("next", experience(a, "B", 2), c.OpenIntent)
	ch.Value.ValidFrom = time.Now().UTC()
	ch.Op = "supersede"
	ch.Value.SupersedesID = "intent"
	ch.Value.SupersedesVersion = 1
	commit()
	req := f.request("continue", "l2")
	req.Trigger = c.IntentTrigger
	f.enqueue(req)
	x = f.claim(req)
	ch = proposal("continued", experience(a, "B", 2), c.OpenIntent)
	rejectMissingEnd()
	ch.Value.ValidFrom = time.Now().UTC()
	ch.Value.ValidUntil = ch.Value.ValidFrom.Add(48 * time.Hour)
	rejectChange(t, f, x, ch)
	ch.Value.ValidUntil = ch.Value.ValidFrom.Add(time.Second)
	f.apply(x, ch)
}

func TestReplayClockBoundary(t *testing.T) {
	ctx := t.Context()
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	at := start
	b := inmem.NewReplayBackend(func() time.Time { return at })
	s := b.Shadow()
	a, _ := pair(t, s)
	f := fixture{combined: s, w: inmem.NewWatermarkStore(s, b.EventLog), t: t, ctx: ctx, a: experience(a, "A", 1)}
	f.add(f.a)
	ch := proposal("intent", f.a, c.OpenIntent)
	ch.Value.ValidFrom = start
	ch.Value.ValidUntil = start.Add(24 * time.Hour)
	f.apply(f.start("seed", "l2"), ch)
	for _, elapsed := range []time.Duration{24*time.Hour - time.Nanosecond, 24 * time.Hour, 48 * time.Hour} {
		at = start.Add(elapsed)
		s = b.Shadow()
		req := f.request("read", "l2")
		req.Trigger = c.IntentTrigger
		snap, err := s.Snapshot(ctx, req, c.Limits{Count: 10, Page: 10, Tokens: 8192})
		check(t, err)
		pair, err := sc.CompileEval(ctx, s, person.Audience{}, f.a.Access, 1, ch.Value.Body, 100)
		check(t, err)
		active := elapsed < 24*time.Hour
		wantG1 := f.a.Body
		if active {
			wantG1 = ch.Value.Body + "\n" + f.a.Body
		}
		if snap.Input().CanReflect() != active || pair.G1 != wantG1 || pair.G0 != f.a.Body {
			t.Fatal("快照或上下文与轨迹时间不符", elapsed)
		}
	}
}
