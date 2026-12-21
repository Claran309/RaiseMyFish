// Package silence 提供不依赖模型、存储或时钟的发言预算和判定。
package silence

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"strings"
	"time"
	"unicode"

	"RaiseMyFish/internal/core/event"
)

type Room struct {
	Channel event.Channel
	Thread  string
}
type Budget struct {
	Tokens                              float64
	UpdatedAt, LastSpoke, CooldownUntil time.Time
	ConsecutiveMisses, ConsecutiveSelf  int
	RoomSeq                             int64
}

const Gap = 12 * time.Second
const Capacity = 3
const TurnLimit = 2
const Refill = time.Minute / Capacity

func (b Budget) Check(now time.Time, peerSeq int64) string {
	if now.Before(b.CooldownUntil) {
		return "cooldown"
	}
	if !b.LastSpoke.IsZero() && now.Sub(b.LastSpoke) < Gap {
		return "min_gap"
	}
	if b.ConsecutiveSelf >= TurnLimit && peerSeq <= b.RoomSeq {
		return "self_turns"
	}
	if b.Available(now) < 1 {
		return "budget"
	}
	return ""
}

func (b Budget) Available(now time.Time) float64 {
	if b.UpdatedAt.IsZero() {
		return Capacity
	}
	return min(Capacity, b.Tokens+max(0, now.Sub(b.UpdatedAt).Seconds())/Refill.Seconds())
}

func (b Budget) Spend(now time.Time, seq, peerSeq int64) Budget {
	b.Tokens = b.Available(now) - 1
	b.LastSpoke, b.UpdatedAt = now, now
	if peerSeq > b.RoomSeq {
		b.ConsecutiveSelf = 0
	}
	b.ConsecutiveSelf++
	b.RoomSeq = seq
	return b
}

func Backoff(misses int) time.Duration {
	return min(30*time.Minute, Gap<<min(8, max(0, misses)))
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func Closure(s string) bool {
	switch clean(s) {
	case "晚安", "晚安啦", "我先忙了", "拜拜", "回头聊":
		return true
	}
	return false
}

func Yield(e event.Event, direct bool) time.Duration {
	if e.Private() || direct || !strings.ContainsAny(e.Text, "?？吗呢么") {
		return 0
	}
	switch e.Channel {
	case event.ChannelLive:
		return 5 * time.Second
	case event.ChannelQQ:
		return 20 * time.Second
	}
	return 0
}

type Echo struct {
	hashes [64][32]byte
	at     [64]time.Time
	recent [5]string
	next   int
}

func (h *Echo) Remember(text string, now time.Time) {
	s := clean(text)
	i := h.next % len(h.at)
	h.hashes[i] = sha256.Sum256([]byte(s))
	h.at[i] = now
	h.recent[h.next%5] = s
	h.next++
}

func (h *Echo) Duplicate(text string, now time.Time) bool {
	s := clean(text)
	if s == "" {
		return true
	}
	hash := sha256.Sum256([]byte(s))
	for i, t := range h.at {
		if !t.IsZero() && now.Sub(t) < 10*time.Minute && hash == h.hashes[i] {
			return true
		}
	}
	for _, old := range h.recent {
		if old != "" && similar(s, old) > 0.82 {
			return true
		}
	}
	return false
}

// 字符二元组的多重集 Dice 系数，线性空间，避免长文本编辑距离矩阵。
func similar(a, b string) float64 {
	if a == b {
		return 1
	}
	x, y := []rune(a), []rune(b)
	if len(x) < 2 || len(y) < 2 {
		return 0
	}
	pairs := make(map[[2]rune]int, len(x))
	for i := 1; i < len(x); i++ {
		pairs[[2]rune{x[i-1], x[i]}]++
	}
	hits := 0
	for i := 1; i < len(y); i++ {
		k := [2]rune{y[i-1], y[i]}
		if pairs[k] > 0 {
			hits++
			pairs[k]--
		}
	}
	return 2 * float64(hits) / float64(len(x)+len(y)-2)
}

// Repeats 的发言顺序为最新在前，限于相同场域下已确认的五条发言。
func Repeats(text string, recent []string) bool {
	if len(recent) == 0 {
		return false
	}
	value := clean(text)
	for _, old := range recent[:min(5, len(recent))] {
		if value != "" && similar(value, clean(old)) > 0.82 {
			return true
		}
	}
	return false
}

type Score struct {
	Action      string  `json:"action"`
	Proposition string  `json:"proposition"`
	Reason      string  `json:"silence_reason"`
	Utility     float64 `json:"utility_score"`
}

func Empty(s string) bool {
	s = clean(s)
	for _, filler := range []string{"确实", "是的", "没错", "哈哈", "嗯", "哈", "对", "啊", "哦", "呀", "呢", "哇", "好", "啦", "的"} {
		s = strings.ReplaceAll(s, filler, "")
	}
	return s == ""
}

func Parse(text string) Score {
	var v Score
	if json.Unmarshal([]byte(text), &v) != nil || math.IsNaN(v.Utility) || v.Utility < 0 || v.Utility > 1 {
		return Score{Action: "SILENT", Reason: "invalid_score"}
	}
	v.Proposition = strings.TrimSpace(v.Proposition)
	switch v.Action {
	case "SPEAK":
		if Empty(v.Proposition) || v.Utility < 0.7 {
			v.Action = "SILENT"
			v.Reason = "low_utility"
		}
	case "SILENT":
		if v.Reason == "" {
			v.Reason = "low_utility"
		}
	case "RECONSIDER", "DM_OWNER":
	default:
		return Score{Action: "SILENT", Reason: "invalid_score"}
	}
	return v
}
