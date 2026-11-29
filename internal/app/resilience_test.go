package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

func TestLLMFailureDoesNotAck(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 3, 0, 0, 0, time.UTC)
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now }, Sender: sender,
		Script: func(reasoner.Request) (reasoner.Response, error) {
			return reasoner.Response{}, &reasoner.Error{Code: "timeout", Retryable: true, Cause: context.DeadlineExceeded}
		},
		AutoApproveDM: true, AutoApproveComment: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if _, err := a.Ingest(ctx, event.Event{
		ID: "fail-1", ThreadID: "room-fail", Channel: event.ChannelLive, ActorID: "u1",
		ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage, Text: "你在吗？",
		OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "room-fail"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 0 || a.Metrics.Snapshot().ActionsAcked != 0 {
		t.Fatalf("模型失败不得产生 ack：sender=%+v metrics=%+v", sender.Stats(), a.Metrics.Snapshot())
	}
}

func TestSenderFailureUnknownDoesNotAckOrBlindRetry(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 3, 10, 0, 0, time.UTC)
	sender := dryrun.New()
	sender.FailNext(errors.New("平台 500"))
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now }, Sender: sender,
		Script: llm.RuleReplier(nil, "在。"), AutoApproveDM: true, AutoApproveComment: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if _, err := a.Ingest(ctx, event.Event{
		ID: "fail-2", ThreadID: "room-fail-2", Channel: event.ChannelLive, ActorID: "u1",
		ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage, Text: "你在吗？",
		OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "room-fail-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	lister := a.Stores.Actions.(action.Lister)
	unknown, err := lister.ListActions(ctx, action.StatusUnknown, 10)
	if err != nil || len(unknown) != 1 {
		t.Fatalf("未分类发送失败应进入 unknown 人工核验：%+v %v", unknown, err)
	}
	acked, _ := lister.ListActions(ctx, action.StatusAcked, 10)
	if len(acked) != 0 {
		t.Fatalf("发送失败不得 ack：%+v", acked)
	}
}

func TestOperatorPauseStopsNewOpportunities(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 3, 20, 0, 0, time.UTC)
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Script: llm.RuleReplier(nil, "在。"), AutoApproveDM: true, AutoApproveComment: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if err := a.Operator.Pause(ctx, "owner", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ingest(ctx, event.Event{
		ID: "pause-1", ThreadID: "room-pause", Channel: event.ChannelLive, ActorID: "u1",
		ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage, Text: "你在吗？",
		OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "room-pause"); err != nil {
		t.Fatal(err)
	}
	result, err := a.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Opportunities != 0 {
		t.Fatalf("暂停时不应产生机会：%+v", result)
	}
}
