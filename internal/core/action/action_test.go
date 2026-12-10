package action

import (
	"context"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

type fakeLedger struct {
	action     Action
	attemptErr error
}

func (f *fakeLedger) Propose(_ context.Context, p Proposal) (Action, bool, error) {
	if f.action.ID == "" {
		f.action = Action{Proposal: p, Status: StatusProposed}
		return f.action, true, nil
	}
	return f.action, false, nil
}
func (f *fakeLedger) Get(context.Context, string) (Action, error)      { return f.action, nil }
func (f *fakeLedger) GetByKey(context.Context, string) (Action, error) { return f.action, nil }
func (f *fakeLedger) Authorize(_ context.Context, _ string, d Decision) (Action, error) {
	switch {
	case !d.Allowed:
		f.action.Status = StatusRejected
	case d.RequiresApproval:
		f.action.Status = StatusWaitingApproval
	default:
		f.action.Status = StatusCommitted
	}
	return f.action, nil
}
func (f *fakeLedger) ClaimSend(_ context.Context, _ string) (Action, bool, error) {
	if f.action.Status != StatusCommitted {
		return f.action, false, nil
	}
	f.action.Status = StatusSending
	f.action.Attempts++
	return f.action, true, nil
}
func (f *fakeLedger) RecordAttempt(context.Context, Attempt) error { return f.attemptErr }
func (f *fakeLedger) RecordReceipt(_ context.Context, r Receipt) (Action, error) {
	f.action.Status = StatusAcked
	f.action.AckedAt = &r.ReceivedAt
	return f.action, nil
}
func (f *fakeLedger) MarkFailure(_ context.Context, _ string, failure Failure) (Action, error) {
	f.action.FailureCode = failure.Code
	f.action.LastError = failure.Code
	f.action.NextRetryAt = nil
	switch {
	case failure.Unknown:
		f.action.Status = StatusUnknown
	case failure.Retryable:
		f.action.Status = StatusRetryWait
		next := failure.RetryAt
		f.action.NextRetryAt = &next
	default:
		f.action.Status = StatusDead
	}
	return f.action, nil
}
func (f *fakeLedger) ClaimRetry(_ context.Context, _ string, _ time.Time) (Action, bool, error) {
	if f.action.Status != StatusRetryWait {
		return f.action, false, nil
	}
	f.action.Status = StatusCommitted
	return f.action, true, nil
}
func (f *fakeLedger) Resume(context.Context, ResumeCursor, int) ([]Action, error) {
	return nil, nil
}
func (f *fakeLedger) ListUnsettledAcks(context.Context, int) ([]Action, error) { return nil, nil }

type fakeSender struct {
	receipt Receipt
	err     error
	count   int
}

func (f *fakeSender) Send(context.Context, Action) (Receipt, error) {
	f.count++
	return f.receipt, f.err
}
func (f *fakeSender) Verify(context.Context, Action) (Receipt, error) { return f.receipt, f.err }

type allow struct{}

func TestAttemptWriteFailurePreservesVerifiedReceipt(t *testing.T) {
	ctx := context.Background()
	writeErr := errors.New("attempt write failed")
	ledger := &fakeLedger{attemptErr: writeErr}
	sender := &fakeSender{receipt: Receipt{Verified: true, PlatformMsgID: "fixture"}}
	d, err := NewDispatcher(ledger, sender, allow{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := Proposal{ID: "fixture-action", IdempotencyKey: "fixture-key", ThreadID: "live:fixture",
		Channel: event.ChannelLive, ActorID: "fish", Text: "测试"}
	act, err := d.Submit(ctx, p)
	if !act.Said() || !errors.Is(err, writeErr) {
		t.Fatalf("应保留确认状态并返回尝试写入失败：status=%s err=%v", act.Status, err)
	}
	act, err = d.Submit(ctx, p)
	if err != nil || !act.Said() || sender.count != 1 {
		t.Fatalf("重复提交应复用已确认动作：status=%s sends=%d err=%v", act.Status, sender.count, err)
	}
}

type attemptTimeoutLedger struct {
	*fakeLedger
	attemptCtx context.Context
	receiptCtx context.Context
}

func (l *attemptTimeoutLedger) RecordAttempt(ctx context.Context, _ Attempt) error {
	l.attemptCtx = ctx
	return context.DeadlineExceeded
}

func (l *attemptTimeoutLedger) RecordReceipt(ctx context.Context, r Receipt) (Action, error) {
	l.receiptCtx = ctx
	if err := ctx.Err(); err != nil {
		return Action{}, err
	}
	return l.fakeLedger.RecordReceipt(ctx, r)
}

func TestAttemptTimeoutLeavesIndependentReceiptDeadline(t *testing.T) {
	ledger := &attemptTimeoutLedger{fakeLedger: &fakeLedger{}}
	sender := &fakeSender{receipt: Receipt{Verified: true}}
	d, err := NewDispatcher(ledger, sender, allow{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	act, err := d.Submit(context.Background(), Proposal{IdempotencyKey: "fixture-timeout", ThreadID: "live:fixture",
		Channel: event.ChannelLive, ActorID: "fish", Text: "测试"})
	if !act.Said() || !errors.Is(err, context.DeadlineExceeded) || sender.count != 1 {
		t.Fatalf("尝试超时后仍应保存回执：status=%s sends=%d err=%v", act.Status, sender.count, err)
	}
	_, attemptBounded := ledger.attemptCtx.Deadline()
	_, receiptBounded := ledger.receiptCtx.Deadline()
	if !attemptBounded || !receiptBounded || ledger.attemptCtx == ledger.receiptCtx {
		t.Fatal("尝试与回执必须各有独立的有界上下文")
	}
}

func TestAckedEventScopesAndUnconfirmedActions(t *testing.T) {
	receiptAt := time.Date(2026, 1, 1, 12, 30, 0, 0, time.FixedZone("fixture", 8*60*60))
	act := Action{Proposal: Proposal{ID: "fixture-action", ThreadID: "fixture-thread", ActorID: "fixture-self",
		AddresseeID: "fixture-peer", ReplyToEventID: "fixture-event", Text: "测试"}, AckedAt: &receiptAt}
	for ch, scope := range map[event.Channel]event.Scope{
		event.ChannelLive: event.ScopeRoom, event.ChannelComment: event.ScopeRoom,
		event.ChannelDM: event.ScopeUserPrivate, event.ChannelQQ: event.ScopeUserPrivate,
	} {
		act.Channel = ch
		act.Status = StatusAcked
		got, ok := act.AckedEvent("鱼")
		if !ok || got.Scope != scope || got.Channel != ch || got.ActorID != act.ActorID ||
			got.AddresseeID != act.AddresseeID || got.ReplyTo != act.ReplyToEventID ||
			got.OccurredAt != receiptAt.UTC() || got.DedupeKey != "action-acked:fixture-action" {
			t.Fatalf("确认事件映射不符合契约：channel=%s event=%+v", ch, got)
		}
		for _, status := range []Status{StatusProposed, StatusWaitingApproval, StatusSending, StatusUnknown, StatusDead, StatusRejected} {
			act.Status = status
			if _, ok := act.AckedEvent("鱼"); ok {
				t.Fatalf("未确认状态不应生成经历事件：status=%s", status)
			}
		}
	}
	act.Status, act.AckedAt = StatusAcked, nil
	if _, ok := act.AckedEvent("鱼"); ok {
		t.Fatal("缺少确认时间的动作不应生成经历事件")
	}
}

func (allow) Authorize(context.Context, Action) (Decision, error) {
	return Decision{Allowed: true, Code: "allowed"}, nil
}

func TestDispatcherOnlyAcksVerifiedReceipt(t *testing.T) {
	ledger := &fakeLedger{}
	sender := &fakeSender{receipt: Receipt{Verified: true, PlatformMsgID: "m1"}}
	d, err := NewDispatcher(ledger, sender, allow{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.Submit(context.Background(), Proposal{
		IdempotencyKey: "k1", ThreadID: "room", Channel: event.ChannelLive,
		ActorID: "fish", Text: "在",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Said() || sender.count != 1 {
		t.Fatalf("verified receipt 应记为 acked，得到 %+v count=%d", got, sender.count)
	}

	ledger2 := &fakeLedger{}
	sender2 := &fakeSender{receipt: Receipt{Verified: false}}
	d2, _ := NewDispatcher(ledger2, sender2, allow{}, nil)
	got, err = d2.Submit(context.Background(), Proposal{
		IdempotencyKey: "k2", ThreadID: "room", Channel: event.ChannelLive,
		ActorID: "fish", Text: "在",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Said() || got.Status != StatusUnknown {
		t.Fatalf("未验证回执不得记为说过：%+v", got)
	}
}

func TestDispatcherSenderFailure(t *testing.T) {
	ledger := &fakeLedger{}
	sender := &fakeSender{err: errors.New("网络失败")}
	d, _ := NewDispatcher(ledger, sender, allow{}, nil)
	got, err := d.Submit(context.Background(), Proposal{
		IdempotencyKey: "k3", ThreadID: "room", Channel: event.ChannelLive,
		ActorID: "fish", Text: "在",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusUnknown || got.Said() {
		t.Fatalf("发送失败不得记为说过：%+v", got)
	}
}
