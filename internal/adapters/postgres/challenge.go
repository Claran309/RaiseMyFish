package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	p "RaiseMyFish/internal/core/person"
	"gorm.io/gorm"
)

type challengeTx struct{ db *gorm.DB }

func (s *ShadowStore) ApplyChallenge(ctx context.Context, r p.ChallengeRequest) (string, error) {
	var outcome string
	err := s.write(ctx, func(tx *gorm.DB) error {
		var now time.Time
		if err := tx.Raw("SELECT clock_timestamp()").Row().Scan(&now); err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM person_bind_challenge WHERE expires_at<=?", now).Error; err != nil {
			return err
		}
		var err error
		outcome, err = p.Advance(challengeTx{tx}, r, now.UTC())
		return err
	})
	if err != nil {
		return "", err
	}
	return outcome, nil
}
func (t challengeTx) Find(a p.Account) (p.Challenge, error) {
	var x p.Challenge
	var data []byte
	var failures int
	err := t.db.Raw(`SELECT snapshot,failures FROM person_bind_challenge
 WHERE failures<3 AND ((a_channel,a_uid)=(?,?) OR (b_channel,b_uid)=(?,?)) FOR UPDATE`, a.Channel, a.ExternalUserID, a.Channel, a.ExternalUserID).Row().Scan(&data, &failures)
	if errors.Is(err, sql.ErrNoRows) {
		return x, nil
	}
	if err != nil {
		return x, err
	}
	if err = json.Unmarshal(data, &x); err != nil {
		return x, err
	}
	x.Errors = failures
	return x, nil
}
func (t challengeTx) Save(x p.Challenge) error {
	for _, v := range []*p.ChannelIdentity{&x.A, &x.B} {
		if v.PersonID == "" {
			created, err := createIdentity(t.db, v.Account)
			if err != nil {
				return err
			}
			*v = created
		}
	}
	data, err := json.Marshal(x)
	if err != nil {
		return err
	}
	return shadowCAS(t.db.Exec(`INSERT INTO person_bind_challenge(digest,a_channel,a_uid,b_channel,b_uid,expires_at,failures,snapshot)
 VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(digest) DO UPDATE SET failures=excluded.failures,snapshot=excluded.snapshot
 WHERE person_bind_challenge.failures<3 AND (person_bind_challenge.a_channel,person_bind_challenge.a_uid)=(excluded.a_channel,excluded.a_uid)`,
		x.Hash, x.A.Channel, x.A.ExternalUserID, x.B.Channel, x.B.ExternalUserID, x.Expires, x.Errors, string(data)))
}
func (t challengeTx) Inspect(a p.Account) (p.ChannelIdentity, bool, bool, error) {
	v, err := identity(t.db, a)
	if errors.Is(err, sql.ErrNoRows) {
		return p.ChannelIdentity{Account: a}, true, false, nil
	}
	if err != nil {
		return v, false, false, err
	}
	var alone, long bool
	err = t.db.Raw(`SELECT (SELECT count(*)=1 FROM person_channel_identity WHERE person_id=?),
 EXISTS(SELECT 1 FROM cog_experience WHERE original_channel=? AND external_user_id=? AND scope='user_private' AND status='active' OFFSET ?)`,
		v.PersonID, a.Channel, a.ExternalUserID, p.LongHistory-1).Row().Scan(&alone, &long)
	return v, alone, long, err
}
func (t challengeTx) Merge(x p.Challenge, at time.Time) error {
	a, b := x.Changes(at)
	var next p.ChannelIdentity
	if !x.A.AllowPrivateChannel {
		if err := changeIdentity(t.db, a, p.Bind, x.A.PersonID, true, &next); err != nil {
			return err
		}
	}
	return changeIdentity(t.db, b, p.Bind, x.A.PersonID, true, &next)
}
func (s *ShadowStore) Expose(ctx context.Context, hashes []string) (bool, error) {
	var hit bool
	err := s.write(ctx, func(tx *gorm.DB) error {
		res := tx.Exec("UPDATE person_bind_challenge SET failures=3 WHERE digest IN ? AND expires_at>clock_timestamp()", hashes)
		hit = res.RowsAffected > 0
		return res.Error
	})
	return hit, err
}
