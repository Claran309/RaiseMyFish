// Package silence 提供不依赖模型、存储或时钟的发言预算、直呼优先配额与场景软加权判定。
package silence

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"regexp"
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

const (
	// 公屏泛聊默认保守预算参数。
	Gap       = 12 * time.Second
	Capacity  = 3
	TurnLimit = 2
	Refill    = time.Minute / Capacity

	// 公屏显式 @她 / 直接点名独立优先通道参数。
	DirectCapacity        = 4
	DirectRefill          = time.Minute / DirectCapacity
	DirectUserCooldown    = 6 * time.Second
	DirectUserWindow      = time.Minute
	DirectUserMaxInWindow = 3
	DirectMaxSeqDrift     = int64(5)
	DirectMaxStaleAge     = 3 * time.Minute
	maxTrackedDirectUsers = 256
)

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

// SpendDirect 记录显式 @她/直接点名发言对房间时间与水位的影响，
// 不扣减普通公屏令牌桶，也不清空普通公屏冷却退避，供后续泛聊感知刚发过言。
func (b Budget) SpendDirect(now time.Time, seq, peerSeq int64) Budget {
	b.Tokens = b.Available(now)
	if b.UpdatedAt.IsZero() || now.After(b.UpdatedAt) {
		b.UpdatedAt = now
	}
	if b.LastSpoke.IsZero() || now.After(b.LastSpoke) {
		b.LastSpoke = now
	}
	if peerSeq > b.RoomSeq {
		b.ConsecutiveSelf = 0
	}
	b.ConsecutiveSelf++
	if seq > b.RoomSeq {
		b.RoomSeq = seq
	}
	return b
}

// RecentBurst 判断房间是否处于“刚连发后”状态，用于在 CAPA 软加权中抬高泛聊插话门槛。
func (b Budget) RecentBurst(now time.Time) bool {
	if b.ConsecutiveSelf <= 0 || b.LastSpoke.IsZero() {
		return false
	}
	if b.ConsecutiveSelf >= TurnLimit && now.Sub(b.LastSpoke) < 5*Gap {
		return true
	}
	return now.Sub(b.LastSpoke) < 3*Gap
}

// DirectBudget 是公屏显式 @她 / 直接点名的独立房间优先令牌桶。
type DirectBudget struct {
	Tokens    float64
	UpdatedAt time.Time
}

func (b DirectBudget) Available(now time.Time) float64 {
	if b.UpdatedAt.IsZero() {
		return DirectCapacity
	}
	return min(DirectCapacity, b.Tokens+max(0, now.Sub(b.UpdatedAt).Seconds())/DirectRefill.Seconds())
}

func (b DirectBudget) Check(now time.Time) string {
	if b.Available(now) < 1 {
		return "direct_quota"
	}
	return ""
}

func (b DirectBudget) Spend(now time.Time) DirectBudget {
	b.Tokens = max(0, b.Available(now)-1)
	b.UpdatedAt = now
	return b
}

// DirectStale 判定显式 @她 消息在生成完成后是否出现严重过期（大幅 room_seq 滚动、水位倒退或事件过旧）；
// 轻微 room_seq 滚动（0..DirectMaxSeqDrift）且在时效窗内允许放行。
func DirectStale(baseSeq, latestSeq int64, refAt, now time.Time) bool {
	if latestSeq < baseSeq {
		return true
	}
	if latestSeq-baseSeq > DirectMaxSeqDrift {
		return true
	}
	if !refAt.IsZero() && !now.IsZero() && now.Sub(refAt) > DirectMaxStaleAge {
		return true
	}
	return false
}

// UserMentionLimiter 针对单用户恶意连续 @刷屏 执行独立滑动窗口 + 短冷却限流，不影响其他用户。
type UserMentionLimiter struct {
	hits map[string][]time.Time
}

func (l *UserMentionLimiter) Check(actor string, now time.Time) string {
	actor = strings.TrimSpace(actor)
	if actor == "" || l == nil || len(l.hits) == 0 {
		return ""
	}
	entries := l.hits[actor]
	if len(entries) == 0 {
		return ""
	}
	recent := 0
	var latest time.Time
	for _, ts := range entries {
		if now.Before(ts) || now.Sub(ts) >= DirectUserWindow {
			continue
		}
		recent++
		if ts.After(latest) {
			latest = ts
		}
	}
	if recent == 0 {
		return ""
	}
	if now.Sub(latest) < DirectUserCooldown || recent >= DirectUserMaxInWindow {
		return "direct_user_rate_limit"
	}
	return ""
}

func (l *UserMentionLimiter) Record(actor string, now time.Time) {
	actor = strings.TrimSpace(actor)
	if actor == "" || l == nil {
		return
	}
	if l.hits == nil {
		l.hits = make(map[string][]time.Time)
	}
	entries := l.hits[actor]
	kept := entries[:0]
	for _, ts := range entries {
		if !now.Before(ts) && now.Sub(ts) < DirectUserWindow {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	l.hits[actor] = kept
	if len(l.hits) > maxTrackedDirectUsers {
		l.prune(now)
	}
}

func (l *UserMentionLimiter) prune(now time.Time) {
	var oldestKey string
	var oldestTime time.Time
	for k, entries := range l.hits {
		kept := entries[:0]
		var latest time.Time
		for _, ts := range entries {
			if !now.Before(ts) && now.Sub(ts) < DirectUserWindow {
				kept = append(kept, ts)
				if ts.After(latest) {
					latest = ts
				}
			}
		}
		if len(kept) == 0 {
			delete(l.hits, k)
			continue
		}
		l.hits[k] = kept
		if oldestKey == "" || latest.Before(oldestTime) {
			oldestKey = k
			oldestTime = latest
		}
	}
	if len(l.hits) > maxTrackedDirectUsers && oldestKey != "" {
		delete(l.hits, oldestKey)
	}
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

// HasContent 判断文本除去标点空白后是否包含实质字符（用于阻断纯符号/空白回复）。
func HasContent(s string) bool {
	return clean(s) != ""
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

// SceneKind 标识 CAPA 场景软加权的当前对话场景。
type SceneKind string

const (
	SceneDefault          SceneKind = ""
	SceneSpamFlood        SceneKind = "spam_flood"
	SceneFamiliarVent     SceneKind = "familiar_vent"
	SceneBanter           SceneKind = "banter"
	SceneColdWarmup       SceneKind = "cold_warmup"
	ScenePrivateCompanion SceneKind = "private_companion"
)

// CAPAContext 描述 CAPA 场景软加权所需的客观现场信号。
type CAPAContext struct {
	Scene           SceneKind
	Private         bool
	Direct          bool
	HighDensitySpam bool
	RecentSelfBurst bool
	ConsecutiveSelf int
	Familiar        bool
	ColdRoom        bool
}

// HighBar 判断当前是否处于高密刷屏公屏或刚连发后的高门槛状态。
func (c CAPAContext) HighBar() bool {
	return c.HighDensitySpam || c.RecentSelfBurst || c.Scene == SceneSpamFlood
}

// AllowsEmotionalResonance 判断当前场景是否允许自然短情绪共鸣（取消无新命题一刀切 SILENT）。
func (c CAPAContext) AllowsEmotionalResonance() bool {
	if c.Private || c.Scene == ScenePrivateCompanion {
		return true
	}
	if c.HighBar() {
		return false
	}
	switch c.Scene {
	case SceneFamiliarVent, SceneBanter, SceneColdWarmup:
		return true
	}
	return c.ColdRoom
}

type Score struct {
	Action      string  `json:"action"`
	Proposition string  `json:"proposition"`
	Reason      string  `json:"silence_reason"`
	Utility     float64 `json:"utility_score"`
	Emotion     float64 `json:"emotion_score,omitempty"`
	Scene       string  `json:"scene,omitempty"`
}

func Empty(s string) bool {
	s = clean(s)
	for _, filler := range []string{"确实", "是的", "没错", "哈哈", "嗯", "哈", "对", "啊", "哦", "呀", "呢", "哇", "好", "啦", "的"} {
		s = strings.ReplaceAll(s, filler, "")
	}
	return s == ""
}

// Parse 使用默认公屏泛聊上下文解析 CAPA 打分。
func Parse(text string) Score {
	return ParseWithContext(text, CAPAContext{})
}

// EffectiveCAPAContext 结合客观现场信号与 Fast 档输出，计算最终生效的 CAPA 场景上下文：
//  1. 客观高密刷屏或刚连发后（HighBar）拥有最高优先级，绝不允许模型自报场景降级覆盖；
//  2. Fast 档显式标明 spam_flood 时只收紧不放松；
//  3. 在非高密、非连发的默认公屏下，允许 Fast 识别的 banter / cold_warmup（及具客观前提的 familiar_vent / private_companion）
//     生效并贯穿至 Strong 后置检查。
func EffectiveCAPAContext(v Score, ctx CAPAContext) CAPAContext {
	effective := ctx
	scene := strings.ToLower(strings.TrimSpace(v.Scene))
	if scene == string(SceneSpamFlood) {
		effective.Scene = SceneSpamFlood
		return effective
	}
	if !effective.HighBar() && effective.Scene == SceneDefault {
		switch SceneKind(scene) {
		case SceneBanter, SceneColdWarmup:
			effective.Scene = SceneKind(scene)
		case SceneFamiliarVent:
			if effective.Familiar {
				effective.Scene = SceneFamiliarVent
			}
		case ScenePrivateCompanion:
			if effective.Private {
				effective.Scene = ScenePrivateCompanion
			}
		}
	}
	return effective
}

// ParseWithContext 按场景软加权解析 CAPA 决策：
// - 高密刷屏公屏或刚连发后抬高门槛并对纯附和施加重惩罚；
// - 熟人倾诉、抛梗玩梗、冷场暖场、私聊降低门槛并允许自然短情绪共鸣；
// - 普通公屏泛聊保持保守软惩罚，不因无新命题而一刀切抹杀陪伴场景。
func ParseWithContext(text string, ctx CAPAContext) Score {
	var v Score
	if json.Unmarshal([]byte(text), &v) != nil ||
		math.IsNaN(v.Utility) || math.IsInf(v.Utility, 0) || v.Utility < 0 || v.Utility > 1 ||
		math.IsNaN(v.Emotion) || math.IsInf(v.Emotion, 0) || v.Emotion < 0 || v.Emotion > 1 {
		return Score{Action: "SILENT", Reason: "invalid_score"}
	}
	v.Proposition = strings.TrimSpace(v.Proposition)
	v.Scene = strings.ToLower(strings.TrimSpace(v.Scene))

	effective := EffectiveCAPAContext(v, ctx)

	switch v.Action {
	case "SPEAK":
		weighted, threshold := capaWeightedScore(v, effective)
		if weighted < threshold {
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

func capaWeightedScore(v Score, ctx CAPAContext) (weighted, threshold float64) {
	hasProp := !Empty(v.Proposition)
	switch {
	case ctx.Private || ctx.Scene == ScenePrivateCompanion:
		threshold = 0.40
		base := v.Utility
		if v.Emotion > 0 {
			base = max(base, 0.45*v.Utility+0.55*v.Emotion)
		}
		return base, threshold

	case ctx.HighBar():
		threshold = 0.85
		if ctx.HighDensitySpam && ctx.RecentSelfBurst {
			threshold = 0.90
		}
		weighted = v.Utility
		if !hasProp {
			weighted -= 0.45
		}
		return weighted, threshold

	case ctx.AllowsEmotionalResonance():
		threshold = 0.55
		base := v.Utility
		if v.Emotion > 0 {
			base = max(base, 0.45*v.Utility+0.55*v.Emotion)
		}
		weighted = base
		if !hasProp {
			weighted -= 0.08
		}
		return weighted, threshold

	default:
		threshold = 0.70
		weighted = v.Utility
		if !hasProp {
			weighted -= 0.35
		}
		return weighted, threshold
	}
}

var noiseMarkup = regexp.MustCompile(`(?i)\[CQ:[^\]]*\]|https?://\S+`)

// ShortNoise 仅供已确认非直呼的公开消息使用。
func ShortNoise(text string) bool {
	if strings.TrimSpace(text) == "666" {
		return true
	}
	n := 0
	word := false
	for _, r := range noiseMarkup.ReplaceAllString(text, "") {
		if unicode.IsSpace(r) || r == '\ufe0f' || r == '\u200d' {
			continue
		}
		n++
		word = word || unicode.IsLetter(r) || unicode.IsNumber(r)
	}
	return n <= 2 || n <= 6 && !word
}
