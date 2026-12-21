package person

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

const (
	ChallengeTTL = 10 * time.Minute
	LongHistory  = 10
	Eligible     = "eligible"
	Issued       = "issued"
	Pending      = "pending"
	Bound        = "bound"
	Denied       = "denied"
)

// Code 只在发送边界生成，40 位独立随机比特。
func Code() (string, error) {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base32.StdEncoding.EncodeToString(b[:]), nil
}
func Digest(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

type Challenge struct {
	A, B                             ChannelIdentity
	Hash                             string
	Expires                          time.Time
	Errors                           int
	Verified, ConfirmedA, ConfirmedB bool
}
type ChallengeRequest struct {
	Audience
	Command string
	Target  Account
	Hash    string
}
type ChallengeStore interface {
	Store
	ApplyChallenge(context.Context, ChallengeRequest) (string, error)
	// Expose 作废命中的所有挑战，摘要保留至原期限，防止重复曝光进入经历。
	Expose(context.Context, []string) (bool, error)
}

// ChallengeTx 的全部操作必须在同一影子写锁内执行。
type ChallengeTx interface {
	Find(Account) (Challenge, error)
	Save(Challenge) error
	Inspect(Account) (ChannelIdentity, bool, bool, error)
	Merge(Challenge, time.Time) error
}

func validHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

// Advance 不接收明文。拒绝是业务结果，错误计数不得因事务回滚而丢失。
func Advance(tx ChallengeTx, r ChallengeRequest, now time.Time) (string, error) {
	if !r.PrivateSession() || (r.Channel != event.ChannelDM && r.Channel != event.ChannelQQ) || r.ExternalUserID == "" || (r.Command != "check" && len(r.Hash) != 64) {
		return Denied, nil
	}
	if !validHex(r.Hash) {
		return Denied, nil
	}
	x, err := tx.Find(r.Account)
	if err != nil {
		return "", err
	}
	if r.Command == "bind" || r.Command == "check" {
		if now.Before(x.Expires) || r.Target.Channel == r.Channel || (r.Target.Channel != event.ChannelDM && r.Target.Channel != event.ChannelQQ) || r.Target.ExternalUserID == "" {
			return Denied, nil
		}
		other, err := tx.Find(r.Target)
		if err != nil {
			return "", err
		}
		if now.Before(other.Expires) {
			return Denied, nil
		}
		x = Challenge{A: ChannelIdentity{Account: r.Account}, B: ChannelIdentity{Account: r.Target}, Hash: r.Hash, Expires: now.Add(ChallengeTTL)}
	} else {
		if !now.Before(x.Expires) || x.Errors >= 3 {
			return Denied, nil
		}
		if r.Command == "verify" {
			if r.Account != x.B.Account || x.Verified {
				return Denied, nil
			}
		} else if r.Command != "confirm" || !x.Verified || (r.Account != x.A.Account && r.Account != x.B.Account) {
			return Denied, nil
		}
		if subtle.ConstantTimeCompare([]byte(x.Hash), []byte(r.Hash)) != 1 {
			x.Errors++
			return Denied, tx.Save(x)
		}
	}
	a, aloneA, longA, err := tx.Inspect(x.A.Account)
	if err != nil {
		return "", err
	}
	b, aloneB, longB, err := tx.Inspect(x.B.Account)
	if err != nil {
		return "", err
	}
	if !aloneA || !aloneB || a.PersonID == OwnerID || b.PersonID == OwnerID || (a.PersonID != "" && a.PersonID == b.PersonID) {
		return Denied, nil
	}
	// 预检不占位。真正签发时在同一写锁内重新检查，Save 才物化新账号。
	if r.Command == "check" {
		return Eligible, nil
	}
	if r.Command == "bind" {
		x.A = a
		x.B = b
		return Issued, tx.Save(x)
	}
	if x.A != a || x.B != b {
		return Denied, nil
	}
	if r.Command == "confirm" {
		if r.Account == a.Account {
			x.ConfirmedA = true
		} else {
			x.ConfirmedB = true
		}
	}
	if x.Verified || longA && longB {
		x.Verified = true
		if !x.ConfirmedA || !x.ConfirmedB {
			return Pending, tx.Save(x)
		}
	}
	if err := tx.Merge(x, now); err != nil {
		return "", err
	}
	x.Errors = 3
	return Bound, tx.Save(x)
}

func (x Challenge) Changes(at time.Time) (Change, Change) {
	change := func(v ChannelIdentity) Change {
		return Change{Account: v.Account, Version: v.Version, Operator: "private_challenge", Reason: "双通道私聊核验", At: at}
	}
	return change(x.A), change(x.B)
}

// CandidateHashes 逐窗口扫描，防止在码两端拼接字符绕过熔断。
func CandidateHashes(text string) []string {
	var hashes []string
	run := 0
	for i := 0; i < len(text); i++ {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", rune(text[i])) {
			run = 0
			continue
		}
		run++
		if run >= 8 {
			hashes = append(hashes, Digest(text[i-7:i+1]))
		}
	}
	return hashes
}
