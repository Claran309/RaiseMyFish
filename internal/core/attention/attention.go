// Package attention 把场景当前态压缩为有界、可解释的回复机会。
package attention

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/scene"
)

// Status 是机会生命周期。
type Status string

// OpportunityKind 区分直接回应和可放弃的直播机会，空值兼容历史机会。
type OpportunityKind string

const (
	KindDirect   OpportunityKind = "direct"
	KindLiveJoke OpportunityKind = "live_joke"
	KindLiveRoom OpportunityKind = "live_room"

	ExpiredBeforeContext = "deadline_expired_before_context"
	StaleDMBeforeContext = "stale_dm_before_context"
	LiveStateNeedsRest   = "live_state_needs_rest"

	// DMReplyWindow 限制私信补拉触发自动回复的时间范围。
	DMReplyWindow = 5 * time.Minute
)

const (
	StatusOpen      Status = "open"
	StatusClaimed   Status = "claimed"
	StatusRetryWait Status = "retry_wait"
	StatusCompleted Status = "completed"
	StatusDead      Status = "dead"
	StatusExpired   Status = "expired"
	StatusRejected  Status = "rejected"
)

// Terminal 判断机会是否已经收口，不再自动重试。
func (s Status) Terminal() bool {
	return s == StatusCompleted || s == StatusDead || s == StatusExpired || s == StatusRejected
}

// Trigger 是本轮回复机会的真实触发消息投影。
type Trigger struct {
	EventID    string    `json:"event_id"`
	Text       string    `json:"text"`
	ActorID    string    `json:"actor_id"`
	ActorName  string    `json:"actor_name"`
	OccurredAt time.Time `json:"occurred_at"`
}

// Opportunity 是一个场景级发言机会，可关联多条事件。
type Opportunity struct {
	ID            string          `json:"id"`
	ThreadID      string          `json:"thread_id"`
	Channel       event.Channel   `json:"channel"`
	Kind          OpportunityKind `json:"kind,omitempty"`
	ObservationID string          `json:"observation_id,omitempty"`
	AddresseeID   string          `json:"addressee_id"`
	AddresseeName string          `json:"addressee_name"`
	Topic         string          `json:"topic"`
	EventIDs      []string        `json:"event_ids"`
	Salience      float64         `json:"salience"`
	Deadline      time.Time       `json:"deadline"`
	Mode          action.Mode     `json:"mode"`
	Status        Status          `json:"status"`
	Reason        string          `json:"reason"`
	MergeReason   string          `json:"merge_reason"`
	Triggers      []Trigger       `json:"triggers"`
	Attempts      int             `json:"attempts"`
	NextRetryAt   *time.Time      `json:"next_retry_at,omitempty"`
	LastError     string          `json:"last_error"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// ExpiredAt 只在录有可放弃类型的直播机会达到出队截止时间时成立。
func (o Opportunity) ExpiredAt(now time.Time) bool {
	return o.OptionalLive() && !o.Deadline.IsZero() && !now.Before(o.Deadline)
}

// OptionalLive 区分可让出发言机会的直播接梗与必须处理的点名。
func (o Opportunity) OptionalLive() bool {
	return o.Channel == event.ChannelLive && (o.Kind == KindLiveJoke || o.Kind == KindLiveRoom)
}

// StaleDMMessage 以平台原始时间判断私信是否已超过自动回复窗口。
func StaleDMMessage(channel event.Channel, occurredAt, now time.Time) bool {
	return channel == event.ChannelDM && (occurredAt.IsZero() || !occurredAt.Add(DMReplyWindow).After(now))
}

func beforeAutoReplySince(at, since time.Time) bool {
	if since.IsZero() {
		return false
	}
	return at.IsZero() || at.Before(since)
}

// StaleDMAt 阻止已排队或恢复的旧私信机会继续生成回复。
func (o Opportunity) StaleDMAt(now time.Time) bool {
	if o.Channel != event.ChannelDM || len(o.Triggers) == 0 {
		return false
	}
	for _, trigger := range o.Triggers {
		if !StaleDMMessage(o.Channel, trigger.OccurredAt, now) {
			return false
		}
	}
	return true
}

// Request 是一次注意力 tick 的输入。
type Request struct {
	Scene                  scene.Scene
	Visuals                []perception.Observation
	SelfID                 string
	SelfNames              []string
	OwnerIDs               []string
	Now                    time.Time
	Max                    int
	Overloaded             bool
	ExistingEventIDs       map[string]struct{}
	LastOpportunityAt      map[string]time.Time
	FastDeadline           time.Duration
	DeepDeadline           time.Duration
	LiveDirectOnly         bool
	LiveRoomProactive      bool
	LiveOptionalPaused     bool
	AutoReplySince         time.Time
	ProactiveSince         time.Time
	RecentRoomTopics       map[string]struct{}
	RecentRoomObservations map[string]struct{}
}

// SkipReason 记录注意力评估阶段跳过、延后或丢弃候选的结构化原因码（不含正文）。
type SkipReason struct {
	Reason   string `json:"reason"`
	EventID  string `json:"event_id,omitempty"`
	ThreadID string `json:"thread_id,omitempty"`
}

// Result 是注意力 tick 的输出与可观测数据。
type Result struct {
	Opportunities []Opportunity
	Examined      int
	Merged        int
	Deferred      int
	Dropped       int
	Skips         []SkipReason
}

// ReplyWatermark 公屏与 QQ 限五分钟，评论允许较慢的轮询。启动和手动开启水位始终取更晚者。
func ReplyWatermark(ch event.Channel, now, since time.Time) time.Time {
	var age time.Duration
	switch ch {
	case event.ChannelQQ, event.ChannelLive:
		age = 5 * time.Minute
	case event.ChannelComment:
		age = 30 * time.Minute
	default:
		return since
	}
	if cutoff := now.Add(-age); cutoff.After(since) {
		return cutoff
	}
	return since
}

// Evaluate 是纯函数；不写 SQL、不调用 LLM、不阻塞场景 actor。
func Evaluate(req Request) Result {
	if req.Max <= 0 {
		req.Max = 8
	}
	if req.FastDeadline <= 0 {
		req.FastDeadline = 2 * time.Second
	}
	if req.DeepDeadline <= 0 {
		req.DeepDeadline = 30 * time.Second
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	req.AutoReplySince = ReplyWatermark(req.Scene.Channel, now, req.AutoReplySince)
	candidates := make([]candidate, 0, 16)
	directOnly := req.LiveDirectOnly && req.Scene.Channel == event.ChannelLive
	examined, merged, dropped := 0, 0, 0
	var skips []SkipReason
	addSkip := func(reason, eventID string) {
		skips = append(skips, SkipReason{Reason: reason, EventID: eventID, ThreadID: req.Scene.ThreadID})
	}
	dmHistoryIDs := map[string]struct{}{}
	dmOfflineResumedIDs := map[string]struct{}{}
	commentHistoryIDs := map[string]struct{}{}
	if req.Scene.Channel == event.ChannelDM {
		for _, recent := range req.Scene.Recent {
			if recent.Kind == event.KindMessage {
				if !event.HasTag(recent.Tags, event.TagDMReplyEligible) || event.HasTag(recent.Tags, event.TagDMHistoryOnly) {
					dmHistoryIDs[recent.ID] = struct{}{}
				} else if event.HasTag(recent.Tags, event.TagDMOfflineResumed) {
					dmOfflineResumedIDs[recent.ID] = struct{}{}
				}
			}
		}
	} else if req.Scene.Channel == event.ChannelComment {
		for _, recent := range req.Scene.Recent {
			if recent.Kind == event.KindMessage && event.HasTag(recent.Tags, event.TagCommentHistoryOnly) {
				commentHistoryIDs[recent.ID] = struct{}{}
			}
		}
	}
	isStaleDM := func(eventID string, at time.Time) bool {
		if _, resumed := dmOfflineResumedIDs[eventID]; resumed {
			return false
		}
		return StaleDMMessage(req.Scene.Channel, at, now)
	}
	for _, mention := range scene.OpenMentionsFor(req.Scene) {
		examined++
		if req.ExistingEventIDs != nil {
			if _, ok := req.ExistingEventIDs[mention.EventID]; ok {
				continue
			}
		}
		if req.SelfID != "" && mention.ActorID == req.SelfID {
			continue
		}
		if beforeAutoReplySince(mention.At, req.AutoReplySince) {
			addSkip("before_auto_reply_since", mention.EventID)
			continue
		}
		if isStaleDM(mention.EventID, mention.At) {
			addSkip("stale_dm", mention.EventID)
			continue
		}
		if _, blocked := dmHistoryIDs[mention.EventID]; blocked {
			continue
		}
		if _, blocked := commentHistoryIDs[mention.EventID]; blocked {
			continue
		}
		mode := modeFor(req.Scene.Channel)
		deadline := now.Add(req.FastDeadline)
		if mode == action.ModeDeep {
			deadline = now.Add(req.DeepDeadline)
		}
		candidates = append(candidates, candidate{
			actorID: mention.ActorID, actorName: mention.ActorName, addresseeID: mention.ActorID,
			topic: topicOf(mention.Text), eventID: mention.EventID, text: mention.Text,
			score: 1, reason: "直接点名或回复主体", mode: mentionMode(mode, mention.Text),
			deadline: deadline, mustReply: true, trigger: Trigger{
				EventID: mention.EventID, Text: mention.Text, ActorID: mention.ActorID,
				ActorName: mention.ActorName, OccurredAt: mention.At,
			},
		})
	}
	for _, q := range scene.OpenQuestionsFor(req.Scene) {
		examined++
		if req.SelfID != "" && q.ActorID == req.SelfID {
			continue
		}
		if beforeAutoReplySince(q.AskedAt, req.AutoReplySince) {
			continue
		}
		if (directOnly && (req.SelfID == "" || q.AddresseeID != req.SelfID)) ||
			isStaleDM(q.EventID, q.AskedAt) {
			continue
		}
		if _, blocked := dmHistoryIDs[q.EventID]; blocked {
			continue
		}
		if _, blocked := commentHistoryIDs[q.EventID]; blocked {
			continue
		}
		if req.ExistingEventIDs != nil {
			if _, ok := req.ExistingEventIDs[q.EventID]; ok {
				continue
			}
		}
		score, reason := scoreQuestion(req, q)
		if score < 0.25 {
			dropped++
			addSkip("qq_group_unaddressed_question", q.EventID)
			continue
		}
		mode := action.ModeFast
		if req.Scene.Channel == event.ChannelDM || req.Scene.Channel == event.ChannelComment || req.Scene.Channel == event.ChannelQQ {
			mode = action.ModeDeep
		}
		deadline := now.Add(req.FastDeadline)
		if mode == action.ModeDeep {
			deadline = now.Add(req.DeepDeadline)
		}
		kind := OpportunityKind("")
		if req.SelfID != "" && q.AddresseeID == req.SelfID {
			kind = KindDirect
		}
		if req.Scene.Channel == event.ChannelLive && kind != KindDirect {
			if liveOptionalExpired(req, q.AskedAt, now) {
				dropped++
				addSkip("live_optional_expired", q.EventID)
				continue
			}
			kind = KindLiveJoke
		}
		candidates = append(candidates, candidate{
			actorID: q.ActorID, actorName: q.ActorName, addresseeID: q.ActorID,
			topic: topicOf(q.Text), eventID: q.EventID, text: q.Text,
			score: score, reason: reason, mode: mode, kind: kind, deadline: deadline, trigger: Trigger{
				EventID: q.EventID, Text: q.Text, ActorID: q.ActorID, ActorName: q.ActorName,
				OccurredAt: q.AskedAt,
			},
		})
	}
	if len(candidates) == 0 {
		hasDirect := false
		for _, recent := range req.Scene.Recent {
			if (req.SelfID != "" && recent.ActorID == req.SelfID) || recent.Kind != event.KindMessage || recent.Salience <= 0 {
				continue
			}
			if directOnly && (req.SelfID == "" || recent.AddresseeID != req.SelfID) {
				continue
			}
			examined++
			if beforeAutoReplySince(recent.At, req.AutoReplySince) {
				continue
			}
			if req.Scene.Channel == event.ChannelDM {
				if !event.HasTag(recent.Tags, event.TagDMReplyEligible) || event.HasTag(recent.Tags, event.TagDMHistoryOnly) {
					continue
				}
			} else if req.Scene.Channel == event.ChannelComment {
				if event.HasTag(recent.Tags, event.TagCommentHistoryOnly) {
					continue
				}
			}
			if isStaleDM(recent.ID, recent.At) {
				continue
			}
			if req.ExistingEventIDs != nil {
				if _, ok := req.ExistingEventIDs[recent.ID]; ok {
					continue
				}
			}
			// 防止低分群聊问句从高显著性回退路径重新入选。
			if unaddressedGroup(req, recent.AddresseeID, recent.Text) {
				continue
			}
			score := recent.Salience
			if req.Scene.Channel == event.ChannelDM {
				score = 0.9
			}
			if score < 0.6 {
				continue
			}
			var kind OpportunityKind
			if req.SelfID != "" && recent.AddresseeID == req.SelfID {
				// 点名可能已滑出 Mention 窗口，近期原文仍保留适配器的直接指向。
				kind, hasDirect = KindDirect, true
			} else if req.Scene.Channel == event.ChannelLive {
				if liveOptionalExpired(req, recent.At, now) {
					dropped++
					addSkip("live_optional_expired", recent.ID)
					continue
				}
				kind = KindLiveJoke
			}
			candidates = append(candidates, candidate{
				actorID: recent.ActorID, actorName: recent.ActorName, addresseeID: recent.ActorID,
				topic: topicOf(recent.Text), eventID: recent.ID, text: recent.Text,
				score: score, reason: "高显著事件", mode: modeFor(req.Scene.Channel), kind: kind,
				deadline: now.Add(req.FastDeadline), trigger: Trigger{
					EventID: recent.ID, Text: recent.Text, ActorID: recent.ActorID,
					ActorName: recent.ActorName, OccurredAt: recent.At,
				},
			})
		}
		if req.LiveRoomProactive && !req.LiveOptionalPaused && !hasDirect && !req.Overloaded {
			if op, ok := roomOpportunity(req, now); ok {
				return Result{Opportunities: []Opportunity{op}, Examined: examined}
			}
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].eventID < candidates[j].eventID
	})
	grouped := map[string]*candidate{}
	order := make([]string, 0, len(candidates))
	for _, c := range candidates {
		key := c.actorID
		if key == "" {
			key = "room"
		}
		if existing, ok := grouped[key]; ok {
			existing.eventIDs = appendUnique(existing.eventIDs, c.eventID)
			existing.triggers = append(existing.triggers, c.trigger)
			existing.mustReply = existing.mustReply || c.mustReply
			if c.kind == KindDirect {
				existing.kind = KindDirect
			}
			if c.score > existing.score {
				existing.score = c.score
				existing.reason = c.reason
			}
			if c.mode == action.ModeDeep {
				existing.mode = action.ModeDeep
				existing.deadline = c.deadline
			}
			existing.text = existing.text + "；" + c.text
			merged++
			continue
		}
		c.eventIDs = []string{c.eventID}
		c.triggers = []Trigger{c.trigger}
		grouped[key] = &c
		order = append(order, key)
	}
	sort.SliceStable(order, func(i, j int) bool {
		return grouped[order[i]].score > grouped[order[j]].score
	})
	res := Result{Examined: examined, Merged: merged, Dropped: dropped, Skips: skips}
	for _, key := range order {
		c := grouped[key]
		if len(res.Opportunities) >= req.Max {
			res.Deferred++
			res.Skips = append(res.Skips, SkipReason{Reason: "max_opportunities_reached", EventID: c.eventID, ThreadID: req.Scene.ThreadID})
			continue
		}
		if req.Overloaded && c.score < 0.8 && !c.mustReply {
			res.Dropped++
			res.Skips = append(res.Skips, SkipReason{Reason: "overloaded_low_salience", EventID: c.eventID, ThreadID: req.Scene.ThreadID})
			continue
		}
		if last, ok := req.LastOpportunityAt[c.actorID]; ok && c.actorID != "" {
			if now.Sub(last) < 8*time.Second {
				res.Deferred++
				res.Skips = append(res.Skips, SkipReason{Reason: "actor_cooldown", EventID: c.eventID, ThreadID: req.Scene.ThreadID})
				continue
			}
		}
		op := Opportunity{
			ID:       fmt.Sprintf("opp-%s-%d-%d", req.Scene.ThreadID, now.UnixNano(), len(res.Opportunities)),
			ThreadID: req.Scene.ThreadID, Channel: req.Scene.Channel,
			AddresseeID: c.addresseeID, AddresseeName: c.actorName, Topic: c.topic,
			EventIDs: c.eventIDs, Salience: c.score, Deadline: c.deadline,
			Mode: c.mode, Status: StatusOpen, Reason: c.reason,
			MergeReason: mergeReason(c), Triggers: c.triggers,
			CreatedAt: now, UpdatedAt: now,
			Kind: c.kind,
		}
		if c.mustReply {
			op.Kind = KindDirect
		}
		res.Opportunities = append(res.Opportunities, op)
	}
	return res
}

type candidate struct {
	kind        OpportunityKind
	actorID     string
	actorName   string
	addresseeID string
	topic       string
	eventID     string
	eventIDs    []string
	text        string
	score       float64
	reason      string
	triggers    []Trigger
	trigger     Trigger
	mode        action.Mode
	deadline    time.Time
	mustReply   bool
}

func liveOptionalExpired(req Request, at, now time.Time) bool {
	return req.LiveOptionalPaused || at.Before(now.Add(-LiveEvidenceWindow))
}

func mentionMode(fallback action.Mode, text string) action.Mode {
	if requiresDeep(text) {
		return action.ModeDeep
	}
	return fallback
}

func requiresDeep(text string) bool {
	text = strings.TrimSpace(strings.ToLower(text))
	if strings.ContainsAny(text, "?？") {
		return true
	}
	for _, marker := range []string{
		"查", "看看", "看下", "看看直播", "听听", "刚才", "为什么", "怎么", "档案",
		"记得", "以前", "说过", "做过", "核实", "证据", "直播在", "在线", "没上线",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func mergeReason(c *candidate) string {
	switch {
	case len(c.eventIDs) > 1 && c.mustReply:
		return "同一用户直接点名/提问的多条消息合并"
	case len(c.eventIDs) > 1:
		return "同一用户高显著消息合并"
	case c.mustReply:
		return "直接点名或回复主体"
	default:
		return ""
	}
}

func unaddressedGroup(req Request, to, text string) bool {
	if req.Scene.Kind == scene.KindDM || (req.Scene.Channel != event.ChannelQQ && !strings.HasPrefix(req.Scene.ThreadID, "qq:group:")) || req.SelfID != "" && to == req.SelfID {
		return false
	}
	for _, n := range req.SelfNames {
		if name := strings.TrimSpace(n); name != "" && strings.Contains(text, name) {
			return false
		}
	}
	return true
}

func scoreQuestion(req Request, q scene.OpenQuestion) (float64, string) {
	if unaddressedGroup(req, q.AddresseeID, q.Text) {
		return 0.15, "QQ公开群非点名普通问句"
	}
	score := 0.5
	reason := "场景问题"
	direct := req.SelfID != "" && q.AddresseeID == req.SelfID
	if direct {
		score = 0.98
		reason = "直接点名主体"
	}
	for _, owner := range req.OwnerIDs {
		if q.ActorID == owner && (req.Scene.Channel != event.ChannelQQ || req.Scene.Kind == scene.KindDM || direct) {
			score = 1
			reason = "主人指令"
		}
	}
	if score < 0.9 {
		for _, name := range req.SelfNames {
			if name != "" && strings.Contains(q.Text, name) {
				score = 0.82
				reason = "问题提及主体"
				break
			}
		}
	}
	if req.Scene.Channel == event.ChannelDM {
		score += 0.1
		if score > 0.99 {
			score = 0.99
		}
		reason = "私信问题"
	}
	return score, reason
}

func modeFor(ch event.Channel) action.Mode {
	if ch == event.ChannelDM || ch == event.ChannelComment || ch == event.ChannelQQ {
		return action.ModeDeep
	}
	return action.ModeFast
}

func topicOf(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "general"
	}
	for _, keyword := range []string{"称呼", "名字", "年龄", "直播", "游戏", "吃", "猫", "狗", "工作", "学习"} {
		if strings.Contains(text, keyword) {
			return keyword
		}
	}
	return "general"
}

func appendUnique(values []string, target string) []string {
	for _, v := range values {
		if v == target {
			return values
		}
	}
	return append(values, target)
}

// Store 持久化机会，保证重启后不重复生成。
type Store interface {
	SaveOpportunity(context.Context, Opportunity) error
	AddEvent(context.Context, string, string) error
	OpenOpportunities(context.Context, string, int) ([]Opportunity, error)
	MarkOpportunity(context.Context, string, Status, ...string) error
	ClaimOpportunity(context.Context, string, time.Time) (Opportunity, bool, error)
	RetryOpportunity(context.Context, string, string, time.Time) (Opportunity, error)
	DueRetries(context.Context, time.Time, int) ([]Opportunity, error)
	RecoverPending(context.Context, time.Time, int) (int, error)
	GetOpportunity(context.Context, string) (Opportunity, error)
	ListOpportunities(context.Context, Status, int) ([]Opportunity, error)
	EventIDs(context.Context, string) (map[string]struct{}, error)
}

// ErrNotFound 表示机会不存在。
var ErrNotFound = errors.New("回复机会不存在")
