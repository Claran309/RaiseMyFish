package inmem_test

import (
	p "RaiseMyFish/internal/core/person"
	"strings"
	"testing"
)

func TestPGChallengeExpiry(t *testing.T) {
	ctx := t.Context()
	s, db := isolated(t, false)
	a, b := pair(t, s)
	code := "ABCDEFGH"
	hash := p.Digest(code)
	r := p.ChallengeRequest{Audience: p.Audience{Account: a.Account, IsPrivate: true}, Command: "bind", Target: b.Account, Hash: hash}
	got, err := s.ApplyChallenge(ctx, r)
	check(t, err)
	if got != p.Issued {
		t.Fatal(got)
	}
	var row string
	check(t, db.Raw("SELECT row_to_json(x)::text FROM person_bind_challenge x WHERE digest=? AND expires_at BETWEEN now()+interval '9 minutes' AND now()+interval '10 minutes'", hash).Row().Scan(&row))
	if strings.Contains(row, code) {
		t.Fatal("含明文")
	}
	check(t, db.Exec("UPDATE person_bind_challenge SET expires_at=now()").Error)
	r.Command = "verify"
	r.Account = b.Account
	got, err = s.ApplyChallenge(ctx, r)
	check(t, err)
	if got != p.Denied {
		t.Fatal("过期码有效")
	}
}

// 模拟早期导入的跨源记录。正常写入口会拒绝不匹配的 Origin。
func TestPGMixedCommitments(t *testing.T) {
	ctx := t.Context()
	s, db := isolated(t, false)
	a, b := pair(t, s)
	b, err := s.Bind(ctx, change(b), a.PersonID, true)
	check(t, err)
	ea, eb := experience(a, "a", 1), experience(b, "b", 2)
	check(t, s.RecordExperience(ctx, ea))
	check(t, s.RecordExperience(ctx, eb))
	for _, status := range []string{"active", "proposed"} {
		check(t, db.Exec(`INSERT INTO cog_commitment(id,person_id,original_channel,external_user_id,binding_version,debtor,creditor,action_summary,status,idempotency_key,source_experience_id,scope,owner_person_id,thread_id,channel)
 VALUES(?,?,?,?,?,'agent','user','合成',?,?,?,'public','','','')`, status, a.PersonID, a.Channel, a.ExternalUserID, a.Version, status, status, eb.ID).Error)
	}
	_, err = s.Unbind(ctx, change(b))
	check(t, err)
	var n int
	check(t, db.Raw("SELECT count(*) FROM cog_commitment WHERE superseded_reason='unmerge_isolation' AND ((id='active' AND status='superseded') OR (id='proposed' AND status='cancelled'))").Row().Scan(&n))
	if n != 2 {
		t.Fatal("未按 FSM 隔离")
	}
}

func TestPGIssueEligibility(t *testing.T) {
	ctx := t.Context()
	s, db := isolated(t, false)
	a, b := pair(t, s)
	target := b.Account
	target.ExternalUserID = "absent"
	r := p.ChallengeRequest{Audience: p.Audience{Account: a.Account, IsPrivate: true}, Target: target, Command: "check"}
	count := func() int { var n int; check(t, db.Raw("SELECT count(*) FROM person_entity").Row().Scan(&n)); return n }
	before := count()
	got, err := s.ApplyChallenge(ctx, r)
	check(t, err)
	if got != p.Eligible || count() != before {
		t.Fatal("预检写入了身份")
	}
	// 预检后发起方成为主人，签发时必须重新检查。
	a, err = s.Bind(ctx, change(a), p.OwnerID, true)
	check(t, err)
	before = count()
	r.Command = "bind"
	r.Hash = p.Digest("ABCDEFGH")
	got, err = s.ApplyChallenge(ctx, r)
	check(t, err)
	if got != p.Denied || count() != before {
		t.Fatal("拒绝后产生了孤户")
	}
	_, err = s.Unbind(ctx, change(a))
	check(t, err)
	before = count()
	got, err = s.ApplyChallenge(ctx, r)
	check(t, err)
	if got != p.Issued || count() != before+1 {
		t.Fatal("未在签发事务创建目标")
	}
	r.Command = "verify"
	r.Account = target
	got, err = s.ApplyChallenge(ctx, r)
	check(t, err)
	if got != p.Bound {
		t.Fatal("新目标无法核验")
	}
}
