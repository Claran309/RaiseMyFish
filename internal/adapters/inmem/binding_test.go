package inmem_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type bindingContract interface {
	temporalContract
	p.ChallengeStore
}

func TestBinding(t *testing.T) { runBinding(t, inmem.NewShadowStore(), false) }
func TestPGBinding(t *testing.T) {
	s, db := isolated(t, false)
	runBinding(t, s, false)
	var n int
	check(t, db.Raw("SELECT count(*) FROM cog_state_edge WHERE status='superseded' AND disputed_with IS NULL AND superseded_at IS NOT NULL AND superseded_reason='unmerge_isolation'").Row().Scan(&n))
	if n != 2 {
		t.Fatalf("争议及重叠隔离数 %d", n)
	}
}
func TestBindingUnbind(t *testing.T)   { runBinding(t, inmem.NewShadowStore(), true) }
func TestPGBindingUnbind(t *testing.T) { s, _ := isolated(t, false); runBinding(t, s, true) }

func runBinding(t *testing.T, s bindingContract, unbind bool) {
	ctx := t.Context()
	a, b := pair(t, s)
	old := b.PersonID
	code, err := p.Code()
	check(t, err)
	if len(code) != 8 {
		t.Fatal("码长")
	}
	request := func(v p.ChannelIdentity, cmd, code string) p.ChallengeRequest {
		return p.ChallengeRequest{Audience: p.Audience{Account: v.Account, IsPrivate: true}, Target: b.Account, Command: cmd, Hash: p.Digest(code)}
	}
	expect := func(r p.ChallengeRequest, want string) {
		t.Helper()
		result, err := s.ApplyChallenge(ctx, r)
		check(t, err)
		if result != want {
			t.Fatalf("%s: %s != %s", r.Command, result, want)
		}
	}
	start := request(a, "bind", code)
	verify := request(b, "verify", code)
	renew := func() {
		code, err = p.Code()
		check(t, err)
		start = request(a, "bind", code)
		verify = request(b, "verify", code)
		expect(start, p.Issued)
	}
	group := start
	group.ThreadID = "qq:group:g"
	expect(group, p.Denied)
	expect(start, p.Issued)
	for range 3 {
		expect(request(b, "verify", "wrong"), p.Denied)
	}
	expect(verify, p.Denied)
	renew()
	hit, err := s.Expose(ctx, p.CandidateHashes("AA"+code+"BB"))
	check(t, err)
	if !hit {
		t.Fatal("未熔断")
	}
	expect(verify, p.Denied)
	var seq int64
	record := func(v p.ChannelIdentity) c.ExperienceEvent {
		seq++
		e := experience(v, fmt.Sprint("private-", seq), seq)
		e.Access = p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: v.PersonID}
		check(t, s.RecordExperience(ctx, e))
		return e
	}
	for range p.LongHistory {
		record(a)
		record(b)
	}
	renew()
	expect(verify, p.Pending)
	expect(request(a, "confirm", code), p.Pending)
	still, err := s.ResolveOrCreate(ctx, b.Account)
	check(t, err)
	if still != b {
		t.Fatal("单方确认提前合户")
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			got, err := s.ApplyChallenge(ctx, request(b, "confirm", code))
			if err != nil {
				t.Error(err)
			}
			if got == p.Bound {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal("核验未唯一提交")
	}
	a, err = s.ResolveOrCreate(ctx, a.Account)
	check(t, err)
	b, err = s.ResolveOrCreate(ctx, b.Account)
	check(t, err)
	if a.PersonID != b.PersonID || !a.AllowPrivateChannel || !b.AllowPrivateChannel || a.Version != 2 || b.Version != 2 {
		t.Fatal("绑定快照")
	}
	ea, eb := record(a), record(b)
	state := func(e c.ExperienceEvent, key string) c.StateEdge {
		v, err := s.PutState(ctx, c.StateInput{Origin: c.OriginOf(e), Tier: "hard_constraint", CardinalityMode: "exclusive", ValueJSON: fmt.Sprintf("%q", e.ID), SummaryText: e.ID, SlotKey: key})
		check(t, err)
		return v
	}
	state(ea, "a")
	state(eb, "b")
	if state(eb, "a").Status != "disputed" {
		t.Fatal("缺少跨源争议")
	}
	add := func(e c.ExperienceEvent, proposed bool) c.Commitment {
		v, err := s.PutCommitment(ctx, c.CommitmentInput{Origin: c.OriginOf(e), Final: true, Proposed: proposed, Debtor: "agent", Creditor: "user", ActionSummary: "读书", CapabilityTag: "conversation", IdempotencyKey: fmt.Sprint(e.ID, proposed)})
		check(t, err)
		return v
	}
	add(ea, false)
	add(eb, false)
	pending := add(eb, true)
	aud := func(v p.ChannelIdentity) p.Audience {
		return p.Audience{Account: v.Account, PersonID: v.PersonID, AllowPrivateChannel: true, IsPrivate: true}
	}
	truth := func(u p.Audience) c.Truth { v, err := s.TruthAt(ctx, u, time.Now()); check(t, err); return v }
	if v := truth(aud(a)); len(v.Edges) != 3 || len(v.Commitments) != 2 {
		t.Fatal("合户读取不完整")
	}
	forged := aud(a)
	forged.ThreadID = "qq:group:g"
	if v := truth(forged); len(v.Edges)+len(v.Commitments) != 0 {
		t.Fatal("群聊提权")
	}
	known := time.Now()
	if unbind {
		b, err = s.Unbind(ctx, change(b))
		check(t, err)
		if b.PersonID == old {
			t.Fatal("解绑未分配新主体")
		}
	} else {
		// 原主体已被第三账号使用，且存在重叠的排他边。
		other, err := s.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelDM, ExternalUserID: "third"})
		check(t, err)
		other, err = s.Bind(ctx, change(other), old, false)
		check(t, err)
		extra := experience(other, "collision-source", 100)
		extra.Access = p.Access{Scope: event.ScopeRoom, Channel: event.ChannelDM, ThreadID: "other-room"}
		check(t, s.RecordExperience(ctx, extra))
		state(extra, "collision")
		state(eb, "collision")
		known = time.Now()
		b, err = s.SplitMerged(ctx, change(b))
		check(t, err)
		if b.PersonID != old {
			t.Fatal("拆分目标")
		}
	}
	if b.AllowPrivateChannel || len(truth(aud(b)).Edges) > 0 {
		t.Fatal("拆户信任未关闭")
	}
	b, err = s.Bind(ctx, change(b), b.PersonID, true)
	check(t, err)
	for _, v := range []p.ChannelIdentity{a, b} {
		u := aud(v)
		past, err := s.StatesAsOf(ctx, u, known, known)
		check(t, err)
		if len(past) != 1 || past[0].Original != v.Account {
			t.Fatal("历史时点跨户泄露")
		}
		got := truth(u)
		if len(got.Edges) != 1 || len(got.Commitments) != 1 || got.Edges[0].Original != v.Account || got.Commitments[0].Original != v.Account {
			t.Fatalf("拆户归属错误 %d %d", len(got.Edges), len(got.Commitments))
		}
		foreign := ea
		if v == a {
			foreign = eb
		}
		_, err = s.Experience(ctx, foreign.ID, u)
		rejected(t, err)
	}
	fresh, err := s.Experience(ctx, eb.ID, aud(b))
	check(t, err)
	check(t, s.Transition(ctx, c.OriginOf(fresh), pending.ID, "proposed", "active"))
}

func TestOwnerRebind(t *testing.T) { ownerRebind(t, inmem.NewShadowStore()) }
func TestPGOwnerRebind(t *testing.T) {
	s, db := isolated(t, false)
	ownerRebind(t, s)
	var count int
	check(t, db.Raw(`SELECT (SELECT count(*) FROM cog_state_edge WHERE scope='system' AND status='superseded' AND superseded_reason='unmerge_isolation')+
 (SELECT count(*) FROM cog_commitment WHERE scope='system' AND status IN ('superseded','cancelled') AND superseded_reason='unmerge_isolation')`).Row().Scan(&count))
	if count != 3 {
		t.Fatal("主人记录未隔离")
	}
}
func ownerRebind(t *testing.T, s temporalContract) {
	ctx := t.Context()
	a, _ := pair(t, s)
	a, err := s.Bind(ctx, change(a), p.OwnerID, true)
	check(t, err)
	write := func(e c.ExperienceEvent) {
		check(t, s.RecordExperience(ctx, e))
		_, err := s.PutState(ctx, c.StateInput{Origin: c.OriginOf(e), Tier: "stable_profile", CardinalityMode: "exclusive", ValueJSON: "true", SummaryText: e.ID, SlotKey: "same-slot"})
		check(t, err)
	}
	e := experience(a, "system-edge", 1)
	e.Access = p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID}
	write(e)
	for _, proposed := range []bool{false, true} {
		_, err = s.PutCommitment(ctx, c.CommitmentInput{Origin: c.OriginOf(e), Debtor: "agent", Creditor: "user", ActionSummary: "读书", CapabilityTag: "conversation", IdempotencyKey: fmt.Sprint(proposed), Proposed: proposed, Final: true})
		check(t, err)
	}
	a, err = s.Unbind(ctx, change(a))
	check(t, err)
	write(experience(a, "after-unbind", 2))
	a, err = s.Bind(ctx, change(a), p.OwnerID, true)
	check(t, err)
	got, err := s.TruthAt(ctx, p.Audience{Account: a.Account, PersonID: p.OwnerID, IsPrivate: true, AllowPrivateChannel: true}, time.Now())
	check(t, err)
	if len(got.Edges) != 1 || got.Edges[0].SummaryText != "after-unbind" || len(got.Commitments) != 0 {
		t.Fatalf("主人残留活跃记录：边 %d，承诺 %d", len(got.Edges), len(got.Commitments))
	}
}

func TestIssueKeepsVersionOnWrongCode(t *testing.T) {
	ctx := t.Context()
	s := inmem.NewShadowStore()
	a, b := pair(t, s)
	r := p.ChallengeRequest{Audience: p.Audience{Account: a.Account, IsPrivate: true}, Command: "bind", Target: b.Account, Hash: p.Digest("ABCDEFGH")}
	got, err := s.ApplyChallenge(ctx, r)
	check(t, err)
	if got != p.Issued {
		t.Fatal(got)
	}
	_, err = s.Unbind(ctx, change(a))
	check(t, err)
	r.Account = b.Account
	r.Command = "verify"
	for _, code := range []string{"wrong", "ABCDEFGH"} {
		r.Hash = p.Digest(code)
		got, err = s.ApplyChallenge(ctx, r)
		check(t, err)
		if got != p.Denied {
			t.Fatal("试错刷新了签发时冻结的身份版本")
		}
	}
}
