package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

const reminderKey = "commitment:"

func (a *App) startReminders(ctx context.Context) {
	store, ok := a.Stores.Experiences.(c.TemporalStore)
	if !ok || a.Dispatcher == nil {
		return
	}
	wake := make(chan struct{}, 1)
	signal := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	signal()
	a.background.Add(2)
	go func() {
		defer a.background.Done()
		for ctx.Err() == nil {
			if err := store.ListenReminders(ctx, signal); err != nil && ctx.Err() != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Second):
			}
		}
	}()
	go func() {
		defer a.background.Done()
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-wake:
			}
			q, cancel := context.WithTimeout(ctx, 5*time.Second)
			batch, err := store.ClaimReminders(q, 8)
			cancel()
			if err != nil {
				if a.Metrics != nil {
					a.Metrics.IncFailed()
				}
				continue
			}
			for _, v := range batch {
				q, cancel := context.WithTimeout(ctx, 12*time.Second)
				err := a.deliverReminder(q, store, v)
				cancel()
				if err != nil && a.Metrics != nil {
					a.Metrics.IncFailed()
				}
			}
			if len(batch) == 8 {
				signal()
			}
		}
	}()
}

func (a *App) deliverReminder(ctx context.Context, s c.TemporalStore, v c.Commitment) error {
	e, err := a.Stores.Events.Get(ctx, v.SourceEventID)
	if err != nil {
		return err
	}
	if e.Channel != event.ChannelQQ && e.Channel != event.ChannelLive || e.Kind != event.KindMessage || e.ActorID != v.Original.ExternalUserID || e.Channel != v.Original.Channel || e.ThreadID != v.DeliveryThread || e.Scope != v.Scope {
		return c.ErrConflict
	}
	// 过期批次可能在新租约已完成或主人取消后才运行，不能再创建动作。
	now := a.Now()
	who, found, err := s.LookupIdentity(ctx, v.Original)
	if err != nil {
		return err
	}
	if !found || !validReminder(v, who, now) {
		return c.ErrConflict
	}
	truth, err := s.TruthAt(ctx, person.Audience{Account: v.Original, PersonID: v.PersonID, ThreadID: e.ThreadID, IsPrivate: e.Scope == event.ScopeUserPrivate, AllowPrivateChannel: who.AllowPrivateChannel}, now)
	if err != nil {
		return err
	}
	current := false
	for _, item := range truth.Commitments {
		if item.ID == v.ID && item.LeaseLockedUntil.Equal(v.LeaseLockedUntil) && item.LeaseLockedUntil.After(now) {
			if item.Origin != v.Origin || item.SourceEventID != v.SourceEventID || item.IdempotencyKey != v.IdempotencyKey || item.ActionSummary != v.ActionSummary || item.DeliveryThread != v.DeliveryThread || !item.RemindAt.Equal(v.RemindAt) || !validReminder(item, who, now) {
				return c.ErrConflict
			}
			current = true
			break
		}
	}
	if !current {
		return nil
	}
	proposal := action.Proposal{IdempotencyKey: reminderKey + v.IdempotencyKey, Channel: e.Channel, ActorID: a.channelSelfID(e.Channel), ThreadID: e.ThreadID, AddresseeID: e.ActorID, ReplyToEventID: e.ID, Text: "提醒你：" + v.ActionSummary, EvidenceEventIDs: []string{e.ID}}
	act, err := a.Dispatcher.Submit(ctx, proposal)
	if act.Said() {
		if recordErr := recordActionEvent(ctx, a.Room, a.Config.Identity.SelfName, act); recordErr != nil {
			return errors.Join(err, recordErr)
		}
		return errors.Join(err, s.Transition(ctx, v.Origin, v.ID, "active", "fulfilled"))
	}
	if act.Status == action.StatusRejected || act.Status == action.StatusDead {
		return errors.Join(err, s.Transition(ctx, v.Origin, v.ID, "active", "cancelled"))
	}
	return err
}

// 每一次实际发送（含审批、恢复）都重验来源与受众。未知结果仍由 Dispatcher 只读核验。
func (g *dmSendGuard) validateReminder(ctx context.Context, act action.Action) error {
	s, ok := g.experiences.(c.TemporalStore)
	denied := &action.Error{Code: "reminder_invalid", Permanent: true}
	if !ok || g.events == nil || act.Channel != event.ChannelQQ && act.Channel != event.ChannelLive {
		return denied
	}
	e, err := g.events.Get(ctx, act.ReplyToEventID)
	if err != nil {
		return &action.Error{Code: "reminder_source", Retryable: true, Cause: err}
	}
	if e.Channel != act.Channel || e.ThreadID != act.ThreadID || e.ActorID != act.AddresseeID || e.Kind != event.KindMessage {
		return denied
	}
	private := e.Scope == event.ScopeUserPrivate
	if e.Channel == event.ChannelQQ {
		parts := strings.Split(e.ThreadID, ":")
		if !private && len(parts) == 3 && parts[0] == "qq" && parts[1] == "group" {
			parts = []string{"qq", "", "group", parts[2]}
		}
		if len(parts) != 4 || parts[0] != "qq" || parts[3] == "" || private && (parts[2] != "private" || parts[3] != e.ActorID) || !private && parts[2] != "group" || len(act.Metadata) > 0 && string(act.Metadata) != "{}" && string(act.Metadata) != "null" {
			return denied
		}
	} else if private {
		return denied
	}
	acc := person.Account{Channel: e.Channel, ExternalUserID: e.ActorID}
	who, found, err := s.LookupIdentity(ctx, acc)
	if err != nil {
		return &action.Error{Code: "reminder_lookup", Retryable: true, Cause: err}
	}
	if !found {
		return denied
	}
	now := g.now()
	truth, err := s.TruthAt(ctx, person.Audience{Account: acc, PersonID: who.PersonID, ThreadID: e.ThreadID, IsPrivate: private, AllowPrivateChannel: who.AllowPrivateChannel}, now)
	if err != nil {
		return &action.Error{Code: "reminder_read", Retryable: true, Cause: err}
	}
	for _, v := range truth.Commitments {
		if v.SourceEventID == e.ID && v.Scope == e.Scope && v.Original == acc && v.DeliveryThread == e.ThreadID && reminderKey+v.IdempotencyKey == act.IdempotencyKey && "提醒你："+v.ActionSummary == act.Text && validReminder(v, who, now) {
			return nil
		}
	}
	return denied
}

// 显式指令与工具写入使用不同的键，均以当前有效承诺为准。
func validReminder(v c.Commitment, who person.ChannelIdentity, now time.Time) bool {
	return v.Status == "active" && v.CapabilityTag == "reminder" && v.Debtor == "agent" && v.Creditor == "user" &&
		v.PersonID == who.PersonID && v.BindingVersion == who.Version && (v.Scope != event.ScopeUserPrivate || who.AllowPrivateChannel) &&
		!v.RemindAt.IsZero() && !v.RemindAt.After(now) && c.ExplicitReminderAction(v.ActionSummary)
}
