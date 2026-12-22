package shadowcog

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"RaiseMyFish/internal/core/action"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/jobs"
)

// Replay 只重放闭区间，不改变消费进度。与实时消费互斥。
func (w *Consumer) Replay(ctx context.Context, from, to int64) error {
	if from < 1 || from > to {
		return errors.New("回放范围无效")
	}
	select {
	case w.gate <- struct{}{}:
		defer func() { <-w.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	for after := from - 1; after < to; {
		rows, err := w.page(ctx, after, to)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err = w.consume(ctx, r); err != nil {
				return err
			}
			after = r.Seq
		}
		if len(rows) < w.batch {
			break
		}
	}
	return nil
}

func (w *Consumer) consume(ctx context.Context, r Row) error {
	if r.Tombstone || r.Projected || r.Pending || r.Dead {
		return nil
	}
	if err := w.project(ctx, r); err != nil {
		return write(ctx, w.tx, func(q context.Context) error { return w.store.Schedule(q, r) })
	}
	return nil
}

func (w *Consumer) project(ctx context.Context, r Row) error {
	e, err := bounded(ctx, w.query, func(q context.Context) (event.Event, error) { return w.store.Source(q, r.ID) })
	if err != nil {
		return err
	}
	if e.ID != r.ID || e.Seq != r.Seq {
		return errors.New("来源不匹配")
	}
	// 非 conversation 域事件（system/account/environment）由 SelfExperienceIngestor 独占并经 Write Filter 处理，
	// 既有影子消费者绝不绕过 Write Filter 抢写 cog_experience。
	if e.Domain != "" && e.Domain != event.Conversation {
		return nil
	}
	covered, err := bounded(ctx, w.query, func(q context.Context) (bool, error) { return w.store.Covered(q, e) })
	if err != nil || covered {
		return err
	}
	account := p.Account{Channel: e.Channel, ExternalUserID: e.ActorID}
	if e.Private() && (e.Kind == event.KindActionSent || e.Kind == event.KindReceipt) {
		account.ExternalUserID = e.AddresseeID
	}
	if account.ExternalUserID == "" {
		// 无法判定私有归属时只允许主人读取。
		account.ExternalUserID = "system:anonymous"
		if e.Private() {
			e.Scope = event.ScopeSystem
		}
	}
	who, err := bounded(ctx, w.tx, func(q context.Context) (p.ChannelIdentity, error) { return w.store.ResolveOrCreate(q, account) })
	if err != nil {
		return err
	}
	x := c.ExperienceEvent{ID: e.ID, SourceEventID: e.ID, SourceSeq: e.Seq, OccurredAt: e.OccurredAt, Original: account, BindingVersion: who.Version, PersonID: who.PersonID,
		Access: p.Access{Scope: e.Scope}, Status: c.Active, Body: e.Text, ClaimVeracity: c.UnverifiedClaim, EventAuthenticity: c.SystemObserved, SourceType: c.SystemObs}
	if x.Body == "" {
		x.Body = "[" + string(e.Kind) + "]"
	}
	switch e.Scope {
	case event.ScopeRoom:
		x.ThreadID = e.ThreadID
		x.Channel = e.Channel
	case event.ScopeUserPrivate:
		x.OwnerPersonID = who.PersonID
	case event.ScopeSystem:
		x.OwnerPersonID = p.OwnerID
	}
	switch e.Kind {
	case event.KindMessage:
		x.EventAuthenticity, x.SourceType = c.RecordedInbound, c.UserClaim
	case event.KindOperatorNote:
		if e.Channel == event.ChannelSystem && len(e.Payload) > 0 {
			var correction struct {
				ID string `json:"supersedes_id"`
			}
			if err = json.Unmarshal(e.Payload, &correction); err != nil {
				return err
			}
			x.SupersedesID = correction.ID
		}
	case event.KindActionSent, event.KindReceipt:
		x.EventAuthenticity = c.ActionUnverified
		var ref struct {
			ID string `json:"action_id"`
		}
		if e.Scope == (action.Action{Proposal: action.Proposal{Channel: e.Channel, ThreadID: e.ThreadID}}).EventScope() && e.Source == "action_ledger" && json.Unmarshal(e.Payload, &ref) == nil && ref.ID != "" && e.DedupeKey == action.AckedEventKey(ref.ID) {
			ok, verifyErr := bounded(ctx, w.query, func(q context.Context) (bool, error) { return w.store.Verified(q, e, ref.ID) })
			if verifyErr != nil {
				return verifyErr
			}
			if ok {
				x.EventAuthenticity, x.SourceType, x.ReceiptID = c.ActionVerified, c.VerifiedReceipt, ref.ID
			}
		}
	}
	if err = write(ctx, w.tx, func(q context.Context) error { return w.store.RecordExperience(q, x) }); err != nil {
		done, checkErr := bounded(ctx, w.query, func(q context.Context) (bool, error) { return w.store.Covered(q, e) })
		if checkErr != nil {
			return checkErr
		}
		if !done {
			return err
		}
	}
	if e.Kind == event.KindMessage {
		audience := p.Audience{Account: who.Account, PersonID: who.PersonID, ThreadID: e.ThreadID, IsPrivate: e.Private(), AllowPrivateChannel: who.AllowPrivateChannel}
		w.sample(ctx, audience, e.ReplyTo != "")
	}
	return nil
}

func (w *Consumer) compensate(ctx context.Context) error {
	queue := w.store.Queue()
	claimed, err := bounded(ctx, w.tx, func(q context.Context) ([]jobs.Job, error) { return queue.Claim(q, "shadow", 1, time.Now().UTC()) })
	if err != nil || len(claimed) == 0 {
		return err
	}
	j := claimed[0]
	var payload struct {
		ID  string `json:"source_event_id"`
		Seq int64  `json:"source_seq"`
	}
	err = json.Unmarshal(j.Payload, &payload)
	if err == nil {
		err = w.project(ctx, Row{ID: payload.ID, Seq: payload.Seq})
	}
	return write(ctx, w.tx, func(q context.Context) error {
		if err == nil {
			return queue.Complete(q, j.ID, j.Generation)
		}
		if j.Attempts >= 3 {
			return queue.Dead(q, j, "projection_failed")
		}
		delay := 200 * time.Millisecond << max(0, j.Attempts-1)
		return queue.Retry(q, j.ID, j.Generation, "projection_failed", time.Now().UTC().Add(delay))
	})
}

func (w *Consumer) Retry(ctx context.Context, seq int64, reason string) error {
	if w == nil || seq < 1 || reason != "repair_confirmed" {
		return errors.New("无效重试")
	}
	select {
	case w.gate <- struct{}{}:
		defer func() { <-w.gate }()
	default:
		return errors.New("影子消费者忙")
	}
	return write(ctx, w.tx, func(q context.Context) error { return w.store.RetryDead(q, seq, reason) })
}
