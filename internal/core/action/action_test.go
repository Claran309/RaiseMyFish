package action

import (
	"context"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

type fakeLedger struct {
	action Action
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
func (f *fakeLedger) RecordAttempt(context.Context, Attempt) error { return nil }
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
func (f *fakeLedger) Resume(context.Context, int) ([]Action, error) { return nil, nil }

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
