package app

import (
	"context"
	"crypto/sha256"
	"fmt"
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
	return &runtimeWriter{v, s.Events, s.Attention, self, now}
}

// 只信任适配器持久化的本人入站文本，工具、动作和系统事件不得成为来源。
func privateInbound(e event.Event) bool {
	if e.Kind != event.KindMessage || !e.Private() || e.ID == "" || e.ActorID == "" || e.ThreadID == "" || strings.TrimSpace(e.Text) == "" || e.Domain != "" && e.Domain != event.Conversation || strings.Contains(strings.ToLower(e.ThreadID), ":group:") {
		return false
	}
	return e.Channel == event.ChannelQQ && e.Source == "onebot" && strings.HasSuffix(e.ThreadID, ":private:"+e.ActorID) || e.Channel == event.ChannelDM && e.Source == "bilibili-dm"
}

func verifiedWriter(ctx context.Context, s c.IdentityReader, e event.Event) (person.Audience, person.ChannelIdentity, error) {
	a := person.Account{Channel: e.Channel, ExternalUserID: e.ActorID}
	v, ok, err := s.LookupIdentity(ctx, a)
	if err != nil {
		return person.Audience{}, v, err
	}
	u := person.Audience{Account: a, ThreadID: e.ThreadID, IsPrivate: true, AllowPrivateChannel: v.AllowPrivateChannel, PersonID: v.PersonID}
	if !ok || !privateInbound(e) || !u.PrivateSession() || !v.AllowPrivateChannel || v.PersonID == "" {
		return person.Audience{}, v, c.ErrConflict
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
		return event.Event{}, c.ErrConflict
	}
	var last event.Event
	for _, id := range op.EventIDs {
		if !slices.Contains(s.EventIDs, id) {
			return event.Event{}, c.ErrConflict
		}
		e, err := w.events.Get(ctx, id)
		if err != nil {
			return event.Event{}, err
		}
		if !privateInbound(e) || e.ActorID != a.ActorID || e.ThreadID != a.ThreadID || e.Channel != a.Channel {
			return event.Event{}, c.ErrConflict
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
	if in.SharedCrossChannel || in.Origin != "user" {
		return "", c.ErrConflict
	}
	e, err := w.source(ctx, s)
	if err != nil {
		return "", err
	}
	u, _, err := verifiedWriter(ctx, w.store, e)
	if err != nil {
		return "", err
	}
	v, err := w.store.UpsertCoreMemory(ctx, u, memory.CoreMemoryInput{SourceEventID: e.ID, WriteKey: writeKey("memory", s.OpportunityID, u.PersonID, in.CanonicalKey, in.Content), CanonicalKey: in.CanonicalKey, Summary: in.Content, Origin: "user_told"})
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
		return "", c.ErrConflict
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
	q := c.CommitmentInput{Origin: c.OriginOf(src), Final: true, Debtor: "agent", Creditor: "user", ActionSummary: in.ActionSummary, CapabilityTag: in.Kind, DueAt: in.DueAt, IdempotencyKey: writeKey("commitment", s.OpportunityID, in.ActionSummary, in.Kind, in.DueAt.UTC().String())}
	if in.Kind == "reminder" {
		if e.Channel != event.ChannelQQ || !in.DueAt.After(w.now()) || !strings.Contains(e.Text, "提醒") || !c.ExplicitReminderAction(in.ActionSummary) {
			return "", c.ErrConflict
		}
		q.RemindAt = in.DueAt
		q.DeliveryThread = e.ThreadID
		if strings.HasPrefix(e.Text, "提醒我 ") {
			q.IdempotencyKey = "remind:" + e.ID
		}
	}
	if _, err := q.NewCommitment(); err != nil {
		return "", err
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
