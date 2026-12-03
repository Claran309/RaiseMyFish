package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

type inboundTestChannel struct {
	fakeChannel
	incoming event.Event
	accepted chan error
}

func TestOfflineInboundClaimWaitsForPreviousInstance(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	store := inmem.New().Continuity
	key := "recover-claim"
	record := channel.InboundReplyRecord{
		EventID: key, AccountID: "1001", Channel: event.ChannelDM,
		TargetKey: "3001", PlatformMsgID: "9001", Status: channel.InboundPendingReply,
	}
	if _, _, err := store.UpsertInboundReply(ctx, record); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.ClaimInboundReply(ctx, key, "previous", time.Minute, now); !ok || err != nil {
		t.Fatalf("模拟上一个实例持有回复租约：%v %v", ok, err)
	}
	next := &App{Stores: Stores{Continuity: store}, instanceID: "next"}
	var busy *channel.InboundClaimBusy
	if ok, err := next.claimInboundForWorker(ctx, key, now); ok || !errors.As(err, &busy) || !busy.RetryAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("应等到租约过期：%v %v", ok, err)
	}
	if ok, err := next.claimInboundForWorker(ctx, key, now.Add(time.Minute)); !ok || err != nil {
		t.Fatalf("到期后应可接手同一回复：%v %v", ok, err)
	}
}

func (c *inboundTestChannel) Start(ctx context.Context, sink event.Ingestor) error {
	_, err := sink.Ingest(ctx, c.incoming)
	c.accepted <- err
	<-ctx.Done()
	return nil
}

func platformDMForRecovery(now time.Time, id, peer, mode string) event.Event {
	at := now.Add(-time.Hour)
	post := "true"
	if mode == event.DMCollectModeBackfill {
		post = "false"
	}
	key := "dm:1001:" + peer + ":" + id
	return event.AttachDMProvenance(event.Event{
		ID: key, DedupeKey: key, Source: "bilibili-dm",
		Channel: event.ChannelDM, ThreadID: "dm:1001:" + peer, Kind: event.KindMessage,
		ActorID: peer, ActorName: "观众", Scope: event.ScopeUserPrivate, Text: "鱼，你在吗？",
		OccurredAt: at, ReceivedAt: now,
	}, event.DMProvenance{
		RecvActor: "1001", PeerID: peer, MsgKey: id, MsgSeqno: "21", CollectMode: mode,
		CollectSource: event.DMCollectSourceSessionMsgs, PostBaseline: post,
		ReadStatus: event.DMReadStatusRead, AlreadyRead: "true", TimeTrust: event.DMTimeTrustPlatform,
		PlatformAt: at.Format(time.RFC3339), RemoteReplied: "false", OfflineResumed: post,
		CursorSnapshot: "watermark=20->21",
	})
}

func TestSupervisorPersistsOfflineDMAndRepairsMissedLedger(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	missed := platformDMForRecovery(now.Add(-time.Hour), "missed", "3001", event.DMCollectModePoll)
	history := platformDMForRecovery(now.Add(-time.Hour), "history", "3002", event.DMCollectModeBackfill)
	newDM := platformDMForRecovery(now, "from-supervisor", "3003", event.DMCollectModePoll)
	ch := &inboundTestChannel{
		fakeChannel: fakeChannel{name: event.ChannelDM}, incoming: newDM, accepted: make(chan error, 1),
	}
	sender := &recordingSender{}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "1001", SelfName: "鱼", Now: func() time.Time { return now },
		AutoApproveDM: true, Channels: []channel.Channel{ch}, ActionSender: sender,
		Script: llm.RuleReplier(nil, "我在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	for _, message := range []event.Event{missed, history} {
		if _, err := a.Stores.Events.Append(ctx, message); err != nil {
			t.Fatal(err)
		}
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- a.Run(runCtx, time.Hour) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("停止应用：%v", err)
		}
	}()
	select {
	case err := <-ch.accepted:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := a.Room.Wait(ctx, newDM.ThreadID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	recovered, err := a.Stores.Continuity.GetInboundReply(ctx, missed.ID)
	if err != nil || recovered.Status != channel.InboundNeedsReview || sender.CountByReplyTo(missed.ID) != 0 {
		t.Fatalf("漏记消息应补进待核对且零投递：%+v %v", recovered, err)
	}
	if _, err := a.Stores.Continuity.GetInboundReply(ctx, history.ID); !errors.Is(err, channel.ErrContinuityNotFound) {
		t.Fatalf("首次回填的历史不进入待办：%v", err)
	}
	rec, err := a.Stores.Continuity.GetInboundReply(ctx, newDM.ID)
	if err != nil || rec.Status != channel.InboundRepliedAuto || sender.CountByReplyTo(newDM.ID) != 1 {
		t.Fatalf("正式采集入口应处理一条可信离线私信且只投递一次：%+v %v (%d)", rec, err, sender.CountByReplyTo(newDM.ID))
	}
}
