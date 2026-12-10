package app

import (
	"context"
	"testing"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
)

type reviewReceiptSender struct {
	cancel    context.CancelFunc
	visibleID string
	sends     int
}

func (s *reviewReceiptSender) Send(_ context.Context, act action.Action) (action.Receipt, error) {
	s.sends++
	if s.cancel != nil {
		s.cancel()
	}
	return action.Receipt{ActionID: act.ID, PlatformMsgID: "fixture-verified", Verified: true}, nil
}

func (s *reviewReceiptSender) Verify(_ context.Context, act action.Action) (action.Receipt, error) {
	if act.ID == s.visibleID {
		return action.Receipt{ActionID: act.ID, PlatformMsgID: "fixture-verified", Verified: true}, nil
	}
	return action.Receipt{Evidence: "not_supported"}, nil
}

func testCanceledReceipt(t *testing.T, stores Stores) {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	sender := &reviewReceiptSender{cancel: cancel}
	first := newReceiptFixtureApp(t, ctx, stores, sender, false)
	thread := "live:" + id.New("fixture_cancel")
	act, err := first.Dispatcher.Submit(ctx, action.Proposal{
		IdempotencyKey: thread, ThreadID: thread, Channel: event.ChannelLive, ActorID: "fish",
		AddresseeID: "fixture-peer", Text: "测试已确认的投递",
	})
	if err != nil || act.Status != action.StatusWaitingApproval {
		t.Fatalf("动作未进入待审批：%s %v", act.Status, err)
	}
	// 模拟审批连接在平台确认后断开，且该平台不支持事后核验。
	_, _, _ = first.Operator.Approve(request, act.ID, "fixture-owner", "测试取消")
	if request.Err() != context.Canceled || sender.sends != 1 {
		t.Fatalf("故障夹具应在一次发送时取消请求：%v sends=%d", request.Err(), sender.sends)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	receipt, found, err := stores.Actions.(action.Inspector).GetReceipt(ctx, act.ID)
	if err != nil || !found || !receipt.Verified || receipt.PlatformMsgID != "fixture-verified" {
		t.Fatalf("请求取消后应已保存验证回执：found=%v verified=%v err=%v", found, receipt.Verified, err)
	}
	for range 2 {
		next := newReceiptFixtureApp(t, ctx, stores, sender, true)
		runReceiptRecovery(t, ctx, next, thread)
		checkReviewedReceiptEvent(t, ctx, stores, act.ID, thread)
		if sender.sends != 1 {
			t.Fatalf("恢复应复用原回执：sends=%d", sender.sends)
		}
	}
}

func testResumePastUnknown(t *testing.T, stores Stores) {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	thread := "live:" + id.New("fixture_resume_page")
	unknownIDs := make([]string, 0, 100)
	var latestCreation time.Time
	for range 100 {
		source := event.Event{ID: id.New("fixture_unknown"), ThreadID: thread, Channel: event.ChannelLive}
		seedUnsentClaim(t, ctx, stores.Actions, source)
		act, err := stores.Actions.GetByKey(ctx, source.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stores.Actions.MarkFailure(ctx, act.ID, action.Failure{Code: "fixture_unknown", Unknown: true}); err != nil {
			t.Fatal(err)
		}
		unknownIDs = append(unknownIDs, act.ID)
		if act.CreatedAt.After(latestCreation) {
			latestCreation = act.CreatedAt
		}
	}
	// 等待存储时钟推进，保证目标在按时间排序时排在全部未知动作之后。
	waitFor(t, time.Second, func() bool { return time.Now().UTC().Truncate(time.Microsecond).After(latestCreation) })
	source := event.Event{ID: thread, ThreadID: thread, Channel: event.ChannelLive}
	seedUnsentClaim(t, ctx, stores.Actions, source)
	target, err := stores.Actions.GetByKey(ctx, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	sender := &reviewReceiptSender{visibleID: target.ID}
	for range 2 {
		next := newReceiptFixtureApp(t, ctx, stores, sender, true)
		runReceiptRecovery(t, ctx, next, thread)
		checkReviewedReceiptEvent(t, ctx, stores, target.ID, thread)
		if sender.sends != 0 {
			t.Fatalf("核验和补账不应调用 Send：sends=%d", sender.sends)
		}
	}
	for _, actionID := range unknownIDs {
		act, err := stores.Actions.Get(ctx, actionID)
		if err != nil || act.Status != action.StatusUnknown || act.Attempts != 1 {
			t.Fatalf("长期未知动作应保留原状态和尝试数：status=%s attempts=%d err=%v", act.Status, act.Attempts, err)
		}
	}
}

func checkReviewedReceiptEvent(t *testing.T, ctx context.Context, stores Stores, actionID, thread string) {
	t.Helper()
	act, err := stores.Actions.Get(ctx, actionID)
	items := receiptEvents(t, ctx, stores.Events, thread)
	if err != nil || !act.Said() || len(items) != 1 || items[0].DedupeKey != "action-acked:"+actionID {
		t.Fatalf("应确认目标动作且恰好落一条经历：status=%s events=%d err=%v", act.Status, len(items), err)
	}
}
