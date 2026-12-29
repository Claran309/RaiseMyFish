package cognition

import (
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/core/person"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Origin 由可信经历生成，写入时再次与来源和绑定逐项比对。
type Origin struct {
	SourceExperienceID, PersonID string
	Original                     person.Account
	BindingVersion               uint64
	person.Access
}

func OriginOf(e ExperienceEvent) Origin {
	return Origin{e.ID, e.PersonID, e.Original, e.BindingVersion, e.Access}
}
func (o Origin) Matches(e ExperienceEvent, a person.ChannelIdentity) bool {
	return o == OriginOf(e) && e.Status == Active && o.Valid() && a.Account == o.Original && a.Version == o.BindingVersion && a.PersonID == o.PersonID &&
		(o.OwnerPersonID == "" || o.OwnerPersonID == o.PersonID) && (o.Channel == "" || o.Channel == o.Original.Channel)
}

type StateInput struct {
	Origin
	SlotKey, Tier, CardinalityMode, ValueJSON, SummaryText string
	Confidence                                             float64
	StatedEffectiveTime, ValidUntil                        time.Time
	ExplicitCorrection, Proposed                           bool
}
type StateEdge struct {
	StateInput
	ID, Status, DisputedWith, SupersededBy, SupersededReason string
	ValidFrom, RecordedAt, SupersededAt                      time.Time
}
type CommitmentInput struct {
	Origin
	Debtor, Creditor, ActionSummary, CapabilityTag, IdempotencyKey, DeliveryThread string
	DueAt, RemindAt                                                                time.Time
	Final, ThirdParty, Proposed                                                    bool
}
type Commitment struct {
	CommitmentInput
	ID, Status, SupersededReason string
	SourceEventID                string
	LeaseLockedUntil             time.Time
}
type Truth struct {
	Edges       []StateEdge
	Commitments []Commitment
	Covered     map[string]time.Time
}
type TemporalStore interface {
	IdentityReader
	PutState(context.Context, StateInput) (StateEdge, error)
	TruthAt(context.Context, person.Audience, time.Time) (Truth, error)
	StatesAsOf(context.Context, person.Audience, time.Time, time.Time) ([]StateEdge, error)
	PutCommitment(context.Context, CommitmentInput) (Commitment, error)
	Transition(context.Context, Origin, string, string, string) error
	ClaimReminders(context.Context, int) ([]Commitment, error)
	ListenReminders(context.Context, func()) error
}

func Micro(t time.Time) time.Time     { return t.UTC().Truncate(time.Microsecond) }
func beforeEnd(t, end time.Time) bool { return end.IsZero() || t.Before(end) }
func (e StateEdge) Contains(t time.Time) bool {
	return !t.Before(e.ValidFrom) && beforeEnd(t, e.ValidUntil)
}
func (s StateInput) NewEdge(occurred, now time.Time) (StateEdge, error) {
	from := Micro(s.StatedEffectiveTime)
	if from.IsZero() {
		from = Micro(occurred)
	}
	s.ValidUntil = Micro(s.ValidUntil)
	var value any
	if from.IsZero() || !beforeEnd(from, s.ValidUntil) || strings.TrimSpace(s.SlotKey) == "" || len(s.SlotKey) > 180 || strings.TrimSpace(s.SummaryText) == "" || len(s.SummaryText) > 1600 ||
		transientState(s.SummaryText) ||
		(s.Tier != "hard_constraint" && s.Tier != "stable_profile") || (s.CardinalityMode != "exclusive" && s.CardinalityMode != "multi") ||
		math.IsNaN(s.Confidence) || s.Confidence < 0 || s.Confidence > 1 || json.Unmarshal([]byte(s.ValueJSON), &value) != nil || value == nil {
		return StateEdge{}, errors.New("状态分级、区间或内容无效")
	}
	b, err := json.Marshal(value)
	if err != nil {
		return StateEdge{}, err
	}
	s.ValueJSON = string(b)
	status := "active"
	if s.Proposed {
		status = "proposed"
	}
	return StateEdge{StateInput: s, ID: id.New("edge"), ValidFrom: from, RecordedAt: Micro(now), Status: status}, nil
}

func transientState(summary string) bool {
	for _, word := range []string{"假如", "假设", "开玩笑", "要是", "如果", "今天好", "此刻", "暂时", "现在好", "心情", "好累", "很累"} {
		if strings.Contains(summary, word) {
			return true
		}
	}
	return false
}

// Overlay 先检查全部交集。冲突时不修改任何旧片段。替换时关闭旧记录时间轴，复制两侧业务时间余段。
func (n *StateEdge) Overlay(old []StateEdge) (closed, parts []StateEdge, err error) {
	if n.Status != "active" {
		return
	}
	// 未口述结束点的补录只延续到下一项已知变化，不能抹掉预约。
	if n.ValidUntil.IsZero() && n.CardinalityMode == "exclusive" {
		for _, o := range old {
			if o.PersonID == n.PersonID && o.SlotKey == n.SlotKey && o.Status == "active" && o.ValidFrom.After(n.ValidFrom) && beforeEnd(o.ValidFrom, n.ValidUntil) {
				if o.Access != n.Access {
					return nil, nil, ErrConflict
				}
				n.ValidUntil = o.ValidFrom
			}
		}
	}
	for _, o := range old {
		if o.Status != "active" || o.PersonID != n.PersonID || o.SlotKey != n.SlotKey || !beforeEnd(n.ValidFrom, o.ValidUntil) || !beforeEnd(o.ValidFrom, n.ValidUntil) {
			continue
		}
		if o.CardinalityMode != n.CardinalityMode {
			return nil, nil, ErrConflict
		}
		if n.CardinalityMode == "multi" {
			continue
		}
		if o.Access != n.Access {
			return nil, nil, ErrConflict
		}
		if o.Tier == "hard_constraint" && !n.ExplicitCorrection {
			var v any
			if err := json.Unmarshal([]byte(o.ValueJSON), &v); err != nil {
				return nil, nil, err
			}
			b, err := json.Marshal(v)
			if err != nil {
				return nil, nil, err
			}
			if string(b) != n.ValueJSON || o.Tier != n.Tier {
				n.Status = "disputed"
				n.DisputedWith = o.ID
				return nil, nil, nil
			}
		}
		closed = append(closed, o)
	}
	for i, o := range closed {
		closed[i].Status = "superseded"
		closed[i].SupersededAt = n.RecordedAt
		closed[i].SupersededBy = n.ID
		o.RecordedAt = n.RecordedAt
		if o.ValidFrom.Before(n.ValidFrom) {
			l := o
			l.ID = id.New("edge")
			l.ValidUntil = n.ValidFrom
			parts = append(parts, l)
		}
		if !n.ValidUntil.IsZero() && beforeEnd(n.ValidUntil, o.ValidUntil) {
			o.ID = id.New("edge")
			o.ValidFrom = n.ValidUntil
			parts = append(parts, o)
		}
	}
	return
}

func (t *Truth) Order() {
	rank := func(e StateEdge) int {
		if e.Status == "disputed" {
			return 2
		}
		if e.Tier == "hard_constraint" {
			return 0
		}
		return 1
	}
	slices.SortFunc(t.Edges, func(a, b StateEdge) int {
		if d := rank(a) - rank(b); d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
	slices.SortFunc(t.Commitments, func(a, b Commitment) int { return strings.Compare(a.ID, b.ID) })
}

func Ambiguous(s string) bool {
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	for _, w := range []string{"下次一定", "有空", "再说", "假如", "假设", "如果", "玩笑", "逗你", "或许", "要不", "可能", "？", "?", "难道", "商量", "不一定", "看情况", "到时再", "要是", "算了", "别提醒", "取消", "哈哈", "吗", "行不行", "好不好", "再定", "再看", "等有时间",
		"转账", "支付", "付款", "汇款", "下单", "购买", "代购", "订票", "发消息", "打电话", "发邮件", "答应", "承诺", "保证", "替我", "帮我", "替主人", "代主人", "帮主人", "老板", "第三方", "提醒他", "提醒她", "通知", "代替"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// ExplicitReminderAction 只接受单项自身活动。前缀不能为任意自由文本授予外部执行能力。
func ExplicitReminderAction(text string) bool {
	if strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
	}) >= 0 || len([]rune(text)) > 128 || Ambiguous(text) {
		return false
	}
	s := strings.ToLower(strings.Join(strings.Fields(text), ""))
	if len([]rune(s)) < 2 || strings.IndexFunc(s, unicode.IsLetter) < 0 || s == "提醒我" || s == "提醒" || s == "那个" || s == "到时候" {
		return false
	}
	for _, bad := range []string{"删库", "删除", "清空", "执行", "命令", "脚本", "格式化", "关机", "重启", "sudo", "powershell", "cmd.exe", "rm-", "droptable", "dropdatabase", "代发", "私信", "发送", "转发", "群发", "发给", "发给他", "联系", "告诉", "让朋友", "提醒别", "叫他", "叫她", "喊他", "喊她", "给他", "给她", "代为", "打款", "红包", "交易", "退款", "充值", "密码", "验证码", "http:", "https:", "@"} {
		if strings.Contains(s, bad) {
			return false
		}
	}
	return true
}
func (v CommitmentInput) NewCommitment() (Commitment, error) {
	v.ActionSummary = strings.TrimSpace(v.ActionSummary)
	v.DueAt = Micro(v.DueAt)
	v.RemindAt = Micro(v.RemindAt)
	validPair := v.Debtor == "agent" && v.Creditor == "user" || v.Debtor == "user" && v.Creditor == "agent"
	if !v.Final || v.ThirdParty || !validPair ||
		strings.TrimSpace(v.IdempotencyKey) == "" || len(v.IdempotencyKey) > 256 || len([]rune(v.ActionSummary)) < 2 || len(v.ActionSummary) > 1000 || Ambiguous(v.ActionSummary) || v.ActionSummary == "提醒我" || v.ActionSummary == "提醒" {
		return Commitment{}, errors.New("承诺主体、语气或动作无效")
	}
	switch v.CapabilityTag {
	case "reminder":
		if v.DueAt.IsZero() || v.RemindAt.IsZero() || v.DueAt.Before(v.RemindAt) || v.DeliveryThread == "" ||
			(v.Scope == event.ScopeRoom && v.ThreadID != v.DeliveryThread) || v.Scope == event.ScopeSystem {
			return Commitment{}, errors.New("提醒缺少时间或有效目标")
		}
	case "conversation":
		if !v.RemindAt.IsZero() || strings.Contains(v.ActionSummary, "提醒") {
			return Commitment{}, errors.New("对话承诺不能代替提醒")
		}
	default:
		return Commitment{}, errors.New("不具备承诺能力")
	}
	status := "active"
	if v.Proposed {
		status = "proposed"
	}
	return Commitment{CommitmentInput: v, ID: id.New("promise"), Status: status}, nil
}
func CanTransition(from, to string) bool {
	return from == "proposed" && (to == "active" || to == "cancelled") || from == "active" && (to == "fulfilled" || to == "cancelled" || to == "expired" || to == "superseded")
}
func UTC8() *time.Location { return time.FixedZone("UTC+8", 8*3600) }
