package inmem

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"fmt"
	"testing"
	"time"
)

func TestChallengeExpiry(t *testing.T) {
	s := NewShadowStore()
	ctx := t.Context()
	a := p.Account{Channel: event.ChannelQQ, ExternalUserID: "source"}
	b := p.Account{Channel: event.ChannelDM, ExternalUserID: "target"}
	for _, acc := range []p.Account{a, b} {
		if _, err := s.ResolveOrCreate(ctx, acc); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	hash := p.Digest("ABCDEFGH")
	r := p.ChallengeRequest{Audience: p.Audience{Account: a, IsPrivate: true}, Command: "bind", Target: b, Hash: hash}
	tx := challengeTx{s}
	if got, err := p.Advance(tx, r, now); err != nil || got != p.Issued {
		t.Fatal(got, err)
	}
	x := s.challenges[hash]
	if x.Hash != hash || !x.Expires.Equal(now.Add(10*time.Minute)) {
		t.Fatal("挑战摘要或期限错误")
	}
	r.Command = "verify"
	r.Account = b
	if got, err := p.Advance(tx, r, x.Expires); err != nil || got != p.Denied {
		t.Fatal(got, err)
	}
	if got, err := p.Advance(tx, r, x.Expires.Add(-time.Microsecond)); err != nil || got != p.Bound {
		t.Fatal(got, err)
	}
}

func TestMixedCommitments(t *testing.T) {
	s := NewShadowStore()
	a := p.Account{Channel: event.ChannelQQ, ExternalUserID: "a"}
	b := p.ChannelIdentity{Account: p.Account{Channel: event.ChannelDM, ExternalUserID: "b"}, PersonID: "split", Version: 3}
	s.experiences["source"] = c.ExperienceEvent{Original: b.Account}
	for _, status := range []string{"active", "proposed"} {
		s.promises[status] = c.Commitment{CommitmentInput: c.CommitmentInput{Origin: c.Origin{Original: a, SourceExperienceID: "source"}}, Status: status}
	}
	s.reassignTemporal(b, true)
	for before, after := range map[string]string{"active": "superseded", "proposed": "cancelled"} {
		if x := s.promises[before]; x.Status != after || x.SupersededReason != "unmerge_isolation" {
			t.Fatal("跨户承诺未隔离")
		}
	}
}

func TestIsolationSnapshot(t *testing.T) {
	s := NewShadowStore()
	a := p.Account{Channel: event.ChannelQQ, ExternalUserID: "moving"}
	b := p.Account{Channel: event.ChannelDM, ExternalUserID: "other"}
	s.experiences["source"] = c.ExperienceEvent{Original: a}
	// 同一批中目标侧跨源边也会失效，但重叠判定必须使用更新前的活跃集合。
	for i := range 64 {
		slot := fmt.Sprint(i)
		for _, side := range []struct {
			account p.Account
			pid     string
		}{{a, "from"}, {b, "to"}} {
			id := side.pid + slot
			s.edges[id] = c.StateEdge{ID: id, Status: "active", StateInput: c.StateInput{SlotKey: slot, CardinalityMode: "exclusive", Origin: c.Origin{Original: side.account, PersonID: side.pid, SourceExperienceID: "source"}}}
		}
	}
	s.reassignTemporal(p.ChannelIdentity{Account: a, PersonID: "to", Version: 2}, true)
	for _, e := range s.edges {
		if e.Status != "superseded" || e.SupersededReason != "unmerge_isolation" {
			t.Fatal("隔离判定依赖遍历顺序")
		}
	}
}
