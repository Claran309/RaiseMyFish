package app

import (
	"RaiseMyFish/internal/llmmeta"
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/attention"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
	tr "RaiseMyFish/internal/runtime/toolruntime"
)

type writableMemory interface {
	tr.TemporalRuntime
	memory.CoreMemoryStore
}

type runtimeWriter struct {
	embedder      memory.Embedder
	store         writableMemory
	events        event.Log
	opportunities attention.Store
	self          string
	now           func() time.Time
}

func newRuntimeWriter(s Stores, self string, now func() time.Time) tr.LocalWriter {
	v, ok := s.Experiences.(writableMemory)
	if !ok || s.Events == nil || s.Attention == nil {
		return nil
	}
	if now == nil {
		now = time.Now
	}
	return &runtimeWriter{store: v, events: s.Events, opportunities: s.Attention, self: self, now: now}
}

// 只信任适配器持久化的本人入站文本，工具、动作和系统事件不得成为来源。
func privateInbound(e event.Event) bool {
	if e.Kind != event.KindMessage || !e.Private() || e.ID == "" || e.ActorID == "" || e.ThreadID == "" || strings.TrimSpace(e.Text) == "" || e.Domain != "" && e.Domain != event.Conversation || strings.Contains(strings.ToLower(e.ThreadID), ":group:") {
		return false
	}
	return e.Channel == event.ChannelQQ && e.Source == "onebot" && strings.HasSuffix(e.ThreadID, ":private:"+e.ActorID) || e.Channel == event.ChannelDM && e.Source == "bilibili-dm"
}

func verifiedWriter(ctx context.Context, s c.IdentityReader, e event.Event) (person.Audience, person.ChannelIdentity, error) {
	return writerAudience(ctx, s, e, false)
}

func memoryWriter(ctx context.Context, s c.IdentityReader, e event.Event) (person.Audience, person.ChannelIdentity, error) {
	m, ok := s.(interface{ SharedAll() bool })
	return writerAudience(ctx, s, e, ok && m.SharedAll() && e.Channel == event.ChannelQQ)
}

func writerAudience(ctx context.Context, s c.IdentityReader, e event.Event, shared bool) (person.Audience, person.ChannelIdentity, error) {
	a := person.Account{Channel: e.Channel, ExternalUserID: e.ActorID}
	v, ok, err := s.LookupIdentity(ctx, a)
	if err != nil {
		return person.Audience{}, v, err
	}
	u := person.Audience{Account: a, ThreadID: e.ThreadID, IsPrivate: true, AllowPrivateChannel: v.AllowPrivateChannel, PersonID: v.PersonID}
	if !ok || !privateInbound(e) || !u.PrivateSession() || !v.AllowPrivateChannel && (!shared || v.PersonID == person.OwnerID) || v.PersonID == "" {
		return person.Audience{}, v, tr.RejectWrite("write_not_authorized")
	}
	return u, v, nil
}

func (w *runtimeWriter) source(ctx context.Context, s tr.WriteSubject) (event.Event, error) {
	a := s.Audience
	op, err := w.opportunities.GetOpportunity(ctx, s.OpportunityID)
	if err != nil {
		return event.Event{}, err
	}
	if !a.Private || op.Status != attention.StatusClaimed || op.Channel != a.Channel || op.ThreadID != a.ThreadID || op.AddresseeID != a.ActorID || a.ActorID == w.self || len(s.EventIDs) == 0 || len(op.EventIDs) != len(s.EventIDs) {
		return event.Event{}, tr.RejectWrite("write_not_authorized")
	}
	var last event.Event
	for _, id := range op.EventIDs {
		if !slices.Contains(s.EventIDs, id) {
			return event.Event{}, tr.RejectWrite("write_not_authorized")
		}
		e, err := w.events.Get(ctx, id)
		if err != nil {
			return event.Event{}, err
		}
		if !privateInbound(e) || e.ActorID != a.ActorID || e.ThreadID != a.ThreadID || e.Channel != a.Channel {
			return event.Event{}, tr.RejectWrite("write_not_authorized")
		}
		if e.Seq > last.Seq {
			last = e
		}
	}
	return last, nil
}

func writeKey(parts ...string) string {
	return fmt.Sprintf("receipt_%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

func (w *runtimeWriter) UpsertMemory(ctx context.Context, s tr.WriteSubject, in tr.MemoryInput) (string, error) {
	if in.Origin != "user" {
		return "", tr.RejectWrite("write_not_authorized")
	}
	e, err := w.source(ctx, s)
	if err != nil {
		return "", err
	}
	u, _, err := memoryWriter(ctx, w.store, e)
	if err != nil {
		return "", err
	}
	input := memory.CoreMemoryInput{SourceEventID: e.ID, WriteKey: writeKey("memory", s.OpportunityID, u.PersonID, in.CanonicalKey, in.Content), CanonicalKey: in.CanonicalKey, Summary: in.Content, Origin: "user_told"}
	if in.SharedCrossChannel {
		// 不能仅凭模型参数扩大可见范围。共享正文须逐字来自主人本轮明确授权的约定。
		if u.PersonID != person.OwnerID || !explicitSharing(e.Text, in.Content) {
			return "", tr.RejectWrite("shared_cross_channel_not_allowed")
		}
		input.Scope = event.ScopePublic
		input.SharedCrossChannel = true
		input.Origin = "owner_shared"
		input.WriteKey = writeKey("shared", input.WriteKey)
	}
	input.Embedding = indexVector(ctx, w.embedder, in.Content)
	v, err := w.store.UpsertCoreMemory(ctx, u, input)
	if err != nil {
		return "", err
	}
	if v.Status != "committed" {
		return "", c.ErrConflict
	}
	return v.ReceiptID, nil
}

func (w *runtimeWriter) UpsertCommitment(ctx context.Context, s tr.WriteSubject, in tr.CommitmentInput) (string, error) {
	if in.SharedCrossChannel {
		return "", tr.RejectWrite("shared_cross_channel_not_allowed")
	}
	e, err := w.source(ctx, s)
	if err != nil {
		return "", err
	}
	u, v, err := verifiedWriter(ctx, w.store, e)
	if err != nil {
		return "", err
	}
	src := c.ExperienceEvent{ID: e.ID, SourceEventID: e.ID, SourceSeq: e.Seq, OccurredAt: e.OccurredAt, Original: u.Account, PersonID: u.PersonID, BindingVersion: v.Version, Access: person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: u.PersonID}, Status: c.Active, Body: e.Text, ClaimVeracity: c.UnverifiedClaim, EventAuthenticity: c.RecordedInbound, SourceType: c.UserClaim}
	// 仅纠正模型额外重复添加收件人称呼的情形，动作必须逐字来自本人请求。
	if name := strings.TrimSpace(e.ActorName); in.Kind == "reminder" && name != "" && !strings.Contains(e.Text, name) {
		if rest, ok := strings.CutPrefix(in.ActionSummary, name+name); ok {
			rest = strings.TrimLeft(rest, " ，,：:")
			if rest != "" && strings.HasSuffix(strings.TrimSpace(e.Text), rest) {
				in.ActionSummary = rest
			}
		}
	}
	q := c.CommitmentInput{Origin: c.OriginOf(src), Final: true, Debtor: "agent", Creditor: "user", ActionSummary: in.ActionSummary, CapabilityTag: in.Kind, DueAt: in.DueAt, IdempotencyKey: writeKey("commitment", s.OpportunityID, in.ActionSummary, in.Kind, in.DueAt.UTC().String())}
	if in.Kind == "reminder" {
		switch {
		case e.Channel != event.ChannelQQ:
			return "", tr.RejectWrite("unsupported_reminder_channel")
		case !in.DueAt.After(w.now()):
			return "", tr.RejectWrite("due_at_in_past")
		case !c.ExplicitReminderAction(in.ActionSummary):
			return "", tr.RejectWrite("invalid_reminder_action")
		case !hasReminderIntent(e.Text):
			return "", tr.RejectWrite("missing_reminder_intent")
		}
		q.RemindAt = in.DueAt
		q.DeliveryThread = e.ThreadID
		if strings.HasPrefix(e.Text, "提醒我 ") {
			q.IdempotencyKey = "remind:" + e.ID
		}
	}
	if _, err := q.NewCommitment(); err != nil {
		return "", tr.RejectWrite("invalid_commitment")
	}
	if err := w.store.RecordExperience(ctx, src); err != nil {
		return "", err
	}
	out, err := w.store.PutCommitment(ctx, q)
	if err != nil {
		return "", err
	}
	if out.Status != "active" {
		return "", c.ErrConflict
	}
	return out.ID, nil
}

// 以真实入站文本为准，明确否定优先于模型提取出的提醒动作。
func hasReminderIntent(text string) bool {
	text = strings.Join(strings.Fields(text), "")
	if strings.Contains(text, "取消") {
		return false
	}
	requested := false
	for _, verb := range []string{"提醒", "叫", "喊"} {
		requested = requested || strings.Contains(text, verb+"我")
		for _, neg := range []string{"别", "不要", "不用", "不必", "无需", "不需要", "不想", "不准", "禁止"} {
			for _, link := range []string{"", "再", "来", "再来", "你", "你再", "你来", "你再来"} {
				if strings.Contains(text, neg+link+verb) {
					return false
				}
			}
		}
	}
	return requested
}

func explicitSharing(text, content string) bool {
	text = strings.TrimSpace(text)
	for _, prefix := range []string{"跨渠道共享通用约定", "跨渠道共享约定", "跨渠道共享这个约定", "跨渠道共享这条约定", "跨渠道共享以下约定", "跨渠道共享通用规则"} {
		body, ok := strings.CutPrefix(strings.TrimPrefix(text, "请"), prefix)
		if ok && strings.Trim(strings.TrimSpace(body), "：: ，,。") == strings.Trim(content, " 。") && strings.TrimSpace(content) != "" {
			return true
		}
	}
	return false
}

func (w *runtimeWriter) SetEmbedder(e memory.Embedder) { w.embedder = e }

// 在线写入只花短预算。空向量由后台任务重试，不能影响正文提交。
func indexVector(ctx context.Context, e memory.Embedder, text string) []float32 {
	if e == nil {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancel()
	vectors, err := e.Embed(llmmeta.WithCall(call, llmmeta.Call{Purpose: llmmeta.PurposeEmbedIndex}), []string{text})
	if err != nil || len(vectors) != 1 || len(vectors[0]) != c.ExperienceEmbeddingDim || c.ValidateEmbedding(vectors[0]) != nil {
		return nil
	}
	v := slices.Clone(vectors[0])
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	norm := math.Sqrt(sum)
	for i, x := range v {
		v[i] = float32(float64(x) / norm)
	}
	return v
}
