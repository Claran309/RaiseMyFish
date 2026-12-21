package inmem

import (
	"context"
	"errors"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

type challengeTx struct{ *ShadowStore }

func (s *ShadowStore) ApplyChallenge(ctx context.Context, r p.ChallengeRequest) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := time.Now().UTC()
	for k, x := range s.challenges {
		if !now.Before(x.Expires) {
			delete(s.challenges, k)
		}
	}
	return p.Advance(challengeTx{s}, r, now)
}
func (t challengeTx) Find(a p.Account) (p.Challenge, error) {
	for _, x := range t.challenges {
		if x.Errors < 3 && (x.A.Account == a || x.B.Account == a) {
			return x, nil
		}
	}
	return p.Challenge{}, nil
}
func (t challengeTx) Save(x p.Challenge) error {
	if old, ok := t.challenges[x.Hash]; ok && (old.Errors >= 3 || old.A != x.A || old.B != x.B) {
		return errors.New("挑战摘要冲突")
	}
	// 仅补齐首次签发的新账号，保存试错次数时必须保留原版本。
	if x.A.PersonID == "" {
		x.A = t.ensureIdentity(x.A.Account)
	}
	if x.B.PersonID == "" {
		x.B = t.ensureIdentity(x.B.Account)
	}
	t.challenges[x.Hash] = x
	return nil
}
func (t challengeTx) Inspect(a p.Account) (p.ChannelIdentity, bool, bool, error) {
	v, ok := t.accounts[a]
	if !ok {
		return p.ChannelIdentity{Account: a}, true, false, nil
	}
	for _, other := range t.accounts {
		if other.PersonID == v.PersonID && other.Account != a {
			ok = false
		}
	}
	n := 0
	for _, e := range t.experiences {
		if e.Original == a && e.Scope == event.ScopeUserPrivate && e.Status == c.Active {
			n++
		}
	}
	return v, ok, n >= p.LongHistory, nil
}
func (t challengeTx) Merge(x p.Challenge, at time.Time) error {
	// Advance 已在同一锁下验证两份快照。进入不可失败的提交段后不再中途响应取消。
	a, b := x.Changes(at)
	if !x.A.AllowPrivateChannel {
		if _, err := t.changeLocked(context.Background(), a, p.Bind, x.A.PersonID, true); err != nil {
			return err
		}
	}
	_, err := t.changeLocked(context.Background(), b, p.Bind, x.A.PersonID, true)
	return err
}
func (s *ShadowStore) Expose(ctx context.Context, hashes []string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	hit := false
	now := time.Now()
	for _, h := range hashes {
		if x, ok := s.challenges[h]; ok && now.Before(x.Expires) {
			x.Errors = 3
			s.challenges[h] = x
			hit = true
		}
	}
	return hit, nil
}
