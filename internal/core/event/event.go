// Package event 定义事件事实层、作用域与事件日志端口。
package event

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/id"
)

// Channel 是事件来源或表达通道。
type Channel string

const (
	ChannelLive     Channel = "live"
	ChannelComment  Channel = "comment"
	ChannelDM       Channel = "dm"
	ChannelQQ       Channel = "qq"
	ChannelOperator Channel = "operator"
	ChannelSystem   Channel = "system"
)

// Valid 判断通道是否属于已定义集合。
func (c Channel) Valid() bool {
	switch c {
	case ChannelLive, ChannelComment, ChannelDM, ChannelQQ, ChannelOperator, ChannelSystem:
		return true
	default:
		return false
	}
}

// Kind 是事件语义类别，平台差异由适配器折叠成稳定类别。
type Kind string

const (
	KindMessage      Kind = "message"
	KindMemberJoin   Kind = "member_join"
	KindStreamStart  Kind = "stream_start"
	KindStreamEnd    Kind = "stream_end"
	KindActionSent   Kind = "action_sent"
	KindReceipt      Kind = "receipt"
	KindPresence     Kind = "presence"
	KindOperatorNote Kind = "operator_note"
	KindToolEvidence Kind = "tool_evidence"
	KindPerception   Kind = "perception"
	KindSystem       Kind = "system"
)

// Scope 是查询层强制的可见范围。
type Scope string

const (
	ScopePublic      Scope = "public"
	ScopeRoom        Scope = "room"
	ScopeUserPrivate Scope = "user_private"
	ScopeSystem      Scope = "system"
)

// Valid 判断可见范围是否合法。
func (s Scope) Valid() bool {
	switch s {
	case ScopePublic, ScopeRoom, ScopeUserPrivate, ScopeSystem:
		return true
	default:
		return false
	}
}

// Audience 描述一次读取的受众边界；repository 必须使用它过滤查询。
type Audience struct {
	Channel         Channel
	ThreadID        string
	ActorID         string
	Private         bool
	PrivateVerified bool // 仅仓储复核身份后允许跨场景匹配参与者
}

func (a Audience) VerifiedDM() bool {
	return a.Private && a.PrivateVerified && a.ActorID != "" && (a.Channel == ChannelDM || a.Channel == ChannelQQ && !strings.Contains(strings.ToLower(a.ThreadID), ":group:"))
}

// Visible 是隐私规则的纯函数版本；真正的强制过滤仍必须发生在 SQL/repository。
func Visible(scope Scope, ownerID string, audience Audience) bool {
	switch scope {
	case ScopePublic:
		return true
	case ScopeRoom:
		if audience.Private {
			return audience.VerifiedDM() && ownerID == audience.ActorID
		}
		return audience.ThreadID != ""
	case ScopeUserPrivate:
		return audience.Private && (audience.Channel == "" || audience.Channel == ChannelDM || audience.Channel == ChannelQQ && !strings.Contains(strings.ToLower(audience.ThreadID), ":group:")) && ownerID != "" && ownerID == audience.ActorID
	case ScopeSystem:
		return audience.Channel == ChannelOperator || audience.Channel == ChannelSystem
	default:
		return false
	}
}

// Event 是不可变的输入/动作事实。Text 与 Payload 可能含隐私内容，禁止直接写日志。
type Event struct {
	Domain        Domain          `json:"domain,omitempty"`
	Severity      int             `json:"severity,omitempty"`
	CoalesceKey   string          `json:"coalesce_key,omitempty"`
	WindowSeconds int             `json:"window_seconds,omitempty"`
	AfterSeconds  int             `json:"after_seconds,omitempty"`
	Delta         int64           `json:"delta,omitempty"`
	RawPayload    json.RawMessage `json:"-"`
	PublicSummary string          `json:"public_summary,omitempty"`
	ID            string          `json:"id"`
	Seq           int64           `json:"seq"`
	DedupeKey     string          `json:"dedupe_key"`
	Source        string          `json:"source"`
	Channel       Channel         `json:"channel"`
	ThreadID      string          `json:"thread_id"`
	ActorID       string          `json:"actor_id"`
	ActorName     string          `json:"actor_name"`
	AddresseeID   string          `json:"addressee_id"`
	ReplyTo       string          `json:"reply_to"`
	Kind          Kind            `json:"kind"`
	Text          string          `json:"text"`
	Scope         Scope           `json:"scope"`
	Salience      float64         `json:"salience"`
	Tags          []string        `json:"tags,omitempty"`
	Payload       json.RawMessage `json:"payload,omitempty"`
	OccurredAt    time.Time       `json:"occurred_at"`
	ReceivedAt    time.Time       `json:"received_at"`
}

// Private 是 Scope 的派生判断。
func (e Event) Private() bool { return e.Scope == ScopeUserPrivate }

// Ref 是场景与上下文使用的轻量事件引用，仍保留原文以支持事实帧。
type Ref struct {
	ID          string    `json:"id"`
	Seq         int64     `json:"seq"`
	Channel     Channel   `json:"channel"`
	ThreadID    string    `json:"thread_id"`
	ActorID     string    `json:"actor_id"`
	ActorName   string    `json:"actor_name"`
	AddresseeID string    `json:"addressee_id"`
	Kind        Kind      `json:"kind"`
	Text        string    `json:"text"`
	Scope       Scope     `json:"scope"`
	At          time.Time `json:"at"`
}

// RefOf 把完整事件压缩成场景引用。
func RefOf(e Event) Ref {
	e, err := e.project()
	if err != nil {
		return Ref{}
	}
	return Ref{
		ID:          e.ID,
		Seq:         e.Seq,
		Channel:     e.Channel,
		ThreadID:    e.ThreadID,
		ActorID:     e.ActorID,
		ActorName:   e.ActorName,
		AddresseeID: e.AddresseeID,
		Kind:        e.Kind,
		Text:        e.Text,
		Scope:       e.Scope,
		At:          e.OccurredAt,
	}
}

// Normalize 补齐可选字段并校验不可省略字段；不修改调用方切片。
func (e Event) Normalize(now time.Time) (Event, error) {
	e.ID = strings.TrimSpace(e.ID)
	if e.ID == "" {
		e.ID = id.New("evt")
	}
	e.Source = strings.TrimSpace(e.Source)
	e.ThreadID = strings.TrimSpace(e.ThreadID)
	e.ActorID = strings.TrimSpace(e.ActorID)
	e.ActorName = strings.TrimSpace(e.ActorName)
	e.AddresseeID = strings.TrimSpace(e.AddresseeID)
	e.ReplyTo = strings.TrimSpace(e.ReplyTo)
	e.DedupeKey = strings.TrimSpace(e.DedupeKey)
	if e.DedupeKey == "" {
		e.DedupeKey = e.ID
	}
	if !e.Channel.Valid() {
		return Event{}, fmt.Errorf("事件通道无效：%q", e.Channel)
	}
	if e.ThreadID == "" {
		return Event{}, errors.New("事件线程不能为空")
	}
	if e.Kind == "" {
		e.Kind = KindMessage
	}
	if e.Scope == "" {
		e.Scope = ScopePublic
	}
	if !e.Scope.Valid() {
		return Event{}, fmt.Errorf("事件作用域无效：%q", e.Scope)
	}
	if e.Salience < 0 {
		e.Salience = 0
	}
	if e.Salience > 1 {
		e.Salience = 1
	}
	if e.OccurredAt.IsZero() && e.Channel != ChannelDM {
		e.OccurredAt = now
	}
	if e.ReceivedAt.IsZero() {
		e.ReceivedAt = now
	}
	if len(e.Tags) > 0 {
		tags := make([]string, 0, len(e.Tags))
		seen := map[string]struct{}{}
		for _, tag := range e.Tags {
			tag = strings.TrimSpace(tag)
			if tag == "" {
				continue
			}
			if _, ok := seen[tag]; ok {
				continue
			}
			seen[tag] = struct{}{}
			tags = append(tags, tag)
		}
		e.Tags = tags
	}
	return e.project()
}

// AppendResult 表示一次幂等写入；Inserted=false 表示 dedupe_key 已存在。
type AppendResult struct {
	Event    Event
	Inserted bool
}

// Query 是事件日志的受控查询；所有字段均为可选过滤条件。
type Query struct {
	// HistoryAudience 非空时只读该会话可见的对话事实。
	HistoryAudience *Audience
	ThreadIDs       []string
	Channels        []Channel
	Kinds           []Kind
	ActorIDs        []string
	AfterSeq        int64
	ThroughSeq      int64
	Since           *time.Time
	Until           *time.Time
	Limit           int
}

// Log 是事件事实层端口；实现必须保证 dedupe_key 唯一与全局 seq 单调。
type Log interface {
	Append(context.Context, Event) (AppendResult, error)
	Get(context.Context, string) (Event, error)
	List(context.Context, Query) ([]Event, error)
	LastSeq(context.Context) (int64, error)
	ThreadIDs(context.Context, int) ([]string, error)
}

// Ingestor 是通道适配器可依赖的最小写入端口。
type Ingestor interface {
	Ingest(context.Context, Event) (AppendResult, error)
}

// ErrNotFound 表示事件不存在。
var ErrNotFound = errors.New("事件不存在")
