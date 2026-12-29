// Package scene 定义房间/线程场景当前态与纯 apply 规则。
package scene

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/social"
)

// Kind 是线程类型。
type Kind string

const (
	KindRoom   Kind = "room"
	KindThread Kind = "thread"
	KindDM     Kind = "dm"
	KindQQ     Kind = "qq"
)

// Thread 是事件归属的场景容器。
type Thread struct {
	ID        string        `json:"id"`
	Kind      Kind          `json:"kind"`
	Channel   event.Channel `json:"channel"`
	RoomID    string        `json:"room_id"`
	PeerID    string        `json:"peer_id"`
	Title     string        `json:"title"`
	Private   bool          `json:"private"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

// Participant 是场景中出现过的人。
type Participant struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	FirstSeenAt  time.Time `json:"first_seen_at"`
	LastSeenAt   time.Time `json:"last_seen_at"`
	MessageCount int       `json:"message_count"`
}

// RecentEvent 是场景短期窗口内的原始事件引用。
type RecentEvent struct {
	event.Ref
	Salience float64  `json:"salience"`
	Tags     []string `json:"tags,omitempty"`
}

// Topic 是场景聚合话题；没有可靠信号时不强行编造。
type Topic struct {
	Name           string    `json:"name"`
	Keywords       []string  `json:"keywords"`
	ParticipantIDs []string  `json:"participant_ids"`
	Heat           float64   `json:"heat"`
	LastAt         time.Time `json:"last_at"`
	SourceEventIDs []string  `json:"source_event_ids"`
}

// QuestionStatus 是未回答问题状态。
type QuestionStatus string

const (
	QuestionOpen     QuestionStatus = "open"
	QuestionAnswered QuestionStatus = "answered"
	QuestionDropped  QuestionStatus = "dropped"
)

// OpenQuestion 是场景中尚未回答的问题。
type OpenQuestion struct {
	ID          string         `json:"id"`
	ActorID     string         `json:"actor_id"`
	ActorName   string         `json:"actor_name"`
	AddresseeID string         `json:"addressee_id"`
	EventID     string         `json:"event_id"`
	Text        string         `json:"text"`
	AskedAt     time.Time      `json:"asked_at"`
	Status      QuestionStatus `json:"status"`
}

// SelfAction 是场景中已经发生或已确认说出的主体动作。
type SelfAction struct {
	ActionID    string    `json:"action_id"`
	EventID     string    `json:"event_id"`
	AddresseeID string    `json:"addressee_id"`
	ReplyTo     string    `json:"reply_to"`
	Text        string    `json:"text"`
	At          time.Time `json:"at"`
	Verified    bool      `json:"verified"`
}

// Scene 是一个线程的当前态快照；调用方应把它视为不可变。
type Scene struct {
	ThreadID      string               `json:"thread_id"`
	Kind          Kind                 `json:"kind"`
	Channel       event.Channel        `json:"channel"`
	RoomID        string               `json:"room_id"`
	PeerID        string               `json:"peer_id"`
	Version       int64                `json:"version"`
	LastSeq       int64                `json:"last_seq"`
	AsOf          time.Time            `json:"as_of"`
	Participants  []Participant        `json:"participants"`
	Aliases       []self.AliasBinding  `json:"aliases"`
	Boundaries    []self.Boundary      `json:"boundaries"`
	Commitments   []self.Commitment    `json:"commitments"`
	Recent        []RecentEvent        `json:"recent_events"`
	Topics        []Topic              `json:"topics"`
	OpenQuestions []OpenQuestion       `json:"open_questions"`
	Mentions      []Mention            `json:"mentions"`
	RecentActions []SelfAction         `json:"recent_actions"`
	Social        []social.Observation `json:"social_observations"`
}

// New 创建空场景。
func New(t Thread) Scene {
	return Scene{
		ThreadID: t.ID, Kind: t.Kind, Channel: t.Channel, RoomID: t.RoomID, PeerID: t.PeerID,
		Version: 1, AsOf: t.CreatedAt,
	}
}

// Clone 深拷贝场景中的可变切片，避免读快照与 apply 相互影响。
func Clone(s Scene) Scene {
	s.Participants = append([]Participant(nil), s.Participants...)
	s.Aliases = append([]self.AliasBinding(nil), s.Aliases...)
	s.Boundaries = append([]self.Boundary(nil), s.Boundaries...)
	s.Commitments = append([]self.Commitment(nil), s.Commitments...)
	s.Recent = append([]RecentEvent(nil), s.Recent...)
	for i := range s.Recent {
		s.Recent[i].Tags = append([]string(nil), s.Recent[i].Tags...)
	}
	s.Topics = append([]Topic(nil), s.Topics...)
	for i := range s.Topics {
		s.Topics[i].Keywords = append([]string(nil), s.Topics[i].Keywords...)
		s.Topics[i].ParticipantIDs = append([]string(nil), s.Topics[i].ParticipantIDs...)
		s.Topics[i].SourceEventIDs = append([]string(nil), s.Topics[i].SourceEventIDs...)
	}
	s.OpenQuestions = append([]OpenQuestion(nil), s.OpenQuestions...)
	s.Mentions = append([]Mention(nil), s.Mentions...)
	s.RecentActions = append([]SelfAction(nil), s.RecentActions...)
	s.Social = append([]social.Observation(nil), s.Social...)
	for i := range s.Social {
		s.Social[i].SourceEventIDs = append([]string(nil), s.Social[i].SourceEventIDs...)
	}
	return s
}

// Apply 把一条事件并入场景；纯函数，不写 SQL、不调用 LLM。
func Apply(s Scene, e event.Event, selfID string) Scene {
	s = Clone(s)
	if e.Seq > s.LastSeq {
		s.LastSeq = e.Seq
	}
	if e.OccurredAt.After(s.AsOf) || s.AsOf.IsZero() {
		s.AsOf = e.OccurredAt
	}
	s.Version++

	s = applyParticipant(s, e)
	s = applyRecent(s, e)
	s = applyTopics(s, e)
	s = applyAlias(s, e)
	s = applyBoundary(s, e)
	s = applyCommitment(s, e, selfID)
	s = applyQuestion(s, e, selfID)
	s = applyMention(s, e, selfID)
	s = applySelfAction(s, e, selfID)
	s = applySocial(s, e, selfID)
	return s
}

func applyParticipant(s Scene, e event.Event) Scene {
	if e.ActorID == "" || e.Kind != event.KindMessage {
		return s
	}
	for i := range s.Participants {
		if s.Participants[i].ID == e.ActorID {
			if e.ActorName != "" {
				s.Participants[i].Name = e.ActorName
			}
			s.Participants[i].LastSeenAt = e.OccurredAt
			s.Participants[i].MessageCount++
			return s
		}
	}
	s.Participants = append(s.Participants, Participant{
		ID: e.ActorID, Name: e.ActorName, FirstSeenAt: e.OccurredAt,
		LastSeenAt: e.OccurredAt, MessageCount: 1,
	})
	sort.Slice(s.Participants, func(i, j int) bool { return s.Participants[i].ID < s.Participants[j].ID })
	return s
}

const recentLimit = 400

func applyRecent(s Scene, e event.Event) Scene {
	s.Recent = append(s.Recent, RecentEvent{
		Ref: event.RefOf(e), Salience: e.Salience, Tags: append([]string(nil), e.Tags...),
	})
	if len(s.Recent) > recentLimit {
		s.Recent = append([]RecentEvent(nil), s.Recent[len(s.Recent)-recentLimit:]...)
	}
	return s
}

func applyTopics(s Scene, e event.Event) Scene {
	tags := append([]string(nil), e.Tags...)
	for _, topic := range topicsFromText(e.Text) {
		tags = appendUnique(tags, topic)
	}
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if memory.SystemTopicTag(tag) {
			continue
		}
		found := false
		for i := range s.Topics {
			if s.Topics[i].Name != tag {
				continue
			}
			s.Topics[i].Heat = minFloat(1, s.Topics[i].Heat+0.08)
			s.Topics[i].LastAt = e.OccurredAt
			s.Topics[i].SourceEventIDs = appendLimited(s.Topics[i].SourceEventIDs, e.ID, 20)
			s.Topics[i].ParticipantIDs = appendUnique(s.Topics[i].ParticipantIDs, e.ActorID)
			found = true
			break
		}
		if !found {
			s.Topics = append(s.Topics, Topic{
				Name: tag, Keywords: []string{tag}, ParticipantIDs: nonEmpty(e.ActorID),
				Heat: 0.2, LastAt: e.OccurredAt, SourceEventIDs: []string{e.ID},
			})
		}
	}
	sort.Slice(s.Topics, func(i, j int) bool {
		if s.Topics[i].Heat != s.Topics[j].Heat {
			return s.Topics[i].Heat > s.Topics[j].Heat
		}
		return s.Topics[i].Name < s.Topics[j].Name
	})
	if len(s.Topics) > 12 {
		s.Topics = s.Topics[:12]
	}
	return s
}

func applyAlias(s Scene, e event.Event) Scene {
	if e.Kind != event.KindMessage || e.ActorID == "" {
		return s
	}
	alias, revoke, ok := detectAliasRequest(e.Text)
	if !ok {
		return s
	}
	now := e.OccurredAt
	if revoke {
		for i := range s.Aliases {
			a := &s.Aliases[i]
			if (a.ThreadID == e.ThreadID || a.ThreadID == "") && a.OwnerID == e.ActorID && a.Status == self.AliasActive &&
				(alias == "" || strings.EqualFold(a.Alias, alias)) {
				a.Status = self.AliasRevoked
				r := now
				a.RevokedAt = &r
				a.SupersededBy = e.ID
			}
		}
		return s
	}
	for i := range s.Aliases {
		a := &s.Aliases[i]
		if (a.ThreadID == e.ThreadID || a.ThreadID == "") && a.OwnerID == e.ActorID && a.Status == self.AliasActive {
			a.Status = self.AliasRevoked
			r := now
			a.RevokedAt = &r
			a.SupersededBy = e.ID
		}
	}
	s.Aliases = append(s.Aliases, self.AliasBinding{
		ID: "alias-" + e.ID, ThreadID: e.ThreadID, OwnerID: e.ActorID, Alias: alias,
		Scope: "room", Source: "message", SourceEventID: e.ID, Status: self.AliasActive,
		EffectiveAt: now,
	})
	return s
}

func applyBoundary(s Scene, e event.Event) Scene {
	if e.Kind != event.KindMessage || e.ActorID == "" {
		return s
	}
	text, kind, ok := detectBoundary(e.Text)
	if !ok {
		return s
	}
	id := "boundary-" + e.ID
	for i := range s.Boundaries {
		if s.Boundaries[i].ID == id {
			return s
		}
	}
	s.Boundaries = append(s.Boundaries, self.Boundary{
		ID: id, ThreadID: e.ThreadID, OwnerID: e.ActorID, Kind: kind, Text: text,
		SourceEventID: e.ID, Status: self.BoundaryActive, EffectiveAt: e.OccurredAt,
	})
	return s
}

func applyCommitment(s Scene, e event.Event, selfID string) Scene {
	if e.ActorID != selfID || e.Kind != event.KindActionSent || strings.TrimSpace(e.Text) == "" {
		return s
	}
	if !containsAny(e.Text, "答应", "保证", "我会记得", "我明天", "我下次") {
		return s
	}
	id := "commit-" + e.ID
	for i := range s.Commitments {
		if s.Commitments[i].ID == id {
			return s
		}
	}
	s.Commitments = append(s.Commitments, self.Commitment{
		ID: id, ThreadID: e.ThreadID, OwnerID: selfID, RecipientID: e.AddresseeID,
		Text: truncate(e.Text, 160), DueAt: parseDue(e.Text, e.OccurredAt),
		Status: self.CommitmentOpen, SourceEventID: e.ID,
		CreatedAt: e.OccurredAt, UpdatedAt: e.OccurredAt,
	})
	return s
}

func applyQuestion(s Scene, e event.Event, selfID string) Scene {
	if e.Kind != event.KindMessage || e.ActorID == "" || e.ActorID == selfID {
		return s
	}
	if e.Channel == event.ChannelDM {
		if ok, _ := event.CheckDMReplyEligibility(e, time.Time{}, 0); !ok {
			return s
		}
	}
	if !isQuestion(e.Text) {
		return s
	}
	id := "question-" + e.ID
	for i := range s.OpenQuestions {
		if s.OpenQuestions[i].ID == id {
			return s
		}
	}
	s.OpenQuestions = append(s.OpenQuestions, OpenQuestion{
		ID: id, ActorID: e.ActorID, ActorName: e.ActorName, AddresseeID: e.AddresseeID,
		EventID: e.ID, Text: truncate(e.Text, 160), AskedAt: e.OccurredAt,
		Status: QuestionOpen,
	})
	if len(s.OpenQuestions) > 40 {
		s.OpenQuestions = append([]OpenQuestion(nil), s.OpenQuestions[len(s.OpenQuestions)-40:]...)
	}
	return s
}

func applySelfAction(s Scene, e event.Event, selfID string) Scene {
	if e.ActorID != selfID || (e.Kind != event.KindActionSent && e.Kind != event.KindReceipt) {
		return s
	}
	action := SelfAction{
		ActionID: actionIDFromPayload(e.Payload), EventID: e.ID, AddresseeID: e.AddresseeID,
		ReplyTo: e.ReplyTo, Text: truncate(e.Text, 160), At: e.OccurredAt,
		Verified: e.Kind == event.KindReceipt || (e.Kind == event.KindActionSent && e.Source == "action_ledger"),
	}
	s.RecentActions = append(s.RecentActions, action)
	if len(s.RecentActions) > 20 {
		s.RecentActions = append([]SelfAction(nil), s.RecentActions[len(s.RecentActions)-20:]...)
	}
	for i := range s.OpenQuestions {
		q := &s.OpenQuestions[i]
		if q.Status != QuestionOpen {
			continue
		}
		if q.EventID == e.ReplyTo || (e.AddresseeID != "" && q.ActorID == e.AddresseeID && !q.AskedAt.After(e.OccurredAt)) {
			q.Status = QuestionAnswered
		}
	}
	for i := range s.Mentions {
		m := &s.Mentions[i]
		if m.Status != MentionOpen {
			continue
		}
		if m.EventID == e.ReplyTo || (e.AddresseeID != "" && m.ActorID == e.AddresseeID && !m.At.After(e.OccurredAt)) {
			m.Status = MentionAnswered
			m.AnsweredAt = &e.OccurredAt
		}
	}
	return s
}

func applySocial(s Scene, e event.Event, selfID string) Scene {
	if e.Kind != event.KindMessage || e.ActorID == "" || e.ActorID == selfID {
		return s
	}
	if entityID, entityName, suggestion, ok := detectAliasSuggestion(s, e); ok {
		s.Social = social.Merge(s.Social, social.Observation{
			ID: "social-" + e.ID, ThreadID: e.ThreadID, Topic: "称呼",
			EntityID: entityID, EntityName: entityName, Stance: "suggestion",
			Summary: suggestion, Confidence: 0.25, SampleCount: 1,
			WindowStart: e.OccurredAt, WindowEnd: e.OccurredAt,
			SourceEventIDs: []string{e.ID},
		}, 30*time.Minute)
		return s
	}
	entityID, entityName, stance, summary, ok := detectSocial(s, e)
	if !ok {
		return s
	}
	s.Social = social.Merge(s.Social, social.Observation{
		ID: "social-" + e.ID, ThreadID: e.ThreadID, Topic: "评价", EntityID: entityID,
		EntityName: entityName, Stance: stance, Summary: summary, Confidence: 0.3,
		SampleCount: 1, WindowStart: e.OccurredAt, WindowEnd: e.OccurredAt,
		SourceEventIDs: []string{e.ID},
	}, 30*time.Minute)
	return s
}

// OpenQuestionsFor 返回对当前主体可见的未回答问题。
func OpenQuestionsFor(s Scene) []OpenQuestion {
	out := make([]OpenQuestion, 0, len(s.OpenQuestions))
	for _, q := range s.OpenQuestions {
		if q.Status == QuestionOpen {
			out = append(out, q)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AskedAt.Equal(out[j].AskedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].AskedAt.Before(out[j].AskedAt)
	})
	return out
}

// ErrNotFound 表示场景不存在。
var ErrNotFound = errors.New("场景不存在")

// ErrVersionConflict 表示乐观版本冲突，调用方应重新加载或重建。
var ErrVersionConflict = errors.New("场景版本冲突")

// Store 保存场景快照与线程注册。
type Store interface {
	Load(context.Context, string) (Scene, error)
	Save(context.Context, Scene, int64) error
	EnsureThread(context.Context, Thread) error
	ListThreads(context.Context, int) ([]Thread, error)
}
