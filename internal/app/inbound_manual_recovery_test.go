package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

type recoveryDMChannel struct {
	*controllableChannel
	calls   atomic.Int32
	results []string
}

func (c *recoveryDMChannel) VerifyInboundReply(context.Context, event.Event) (string, string) {
	idx := c.calls.Add(1) - 1
	if int(idx) >= len(c.results) {
		return "unknown", ""
	}
	return c.results[idx], ""
}

func TestSelectedHistoricalDMRequiresProofBeforeQueueAndSend(t *testing.T) {
	for _, tc := range []struct {
		name      string
		proof     []string
		selectErr bool
		sent      int
		status    channel.InboundReplyStatus
	}{
		{"confirmed twice", []string{"false", "false"}, false, 1, channel.InboundRepliedAuto},
		{"unverified at selection", []string{"unknown"}, true, 0, channel.InboundNeedsReview},
		{"manual reply before send", []string{"false", "true"}, false, 0, channel.InboundManualReplied},
		{"unverified before send", []string{"false", "unknown"}, false, 0, channel.InboundNeedsReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
			dm := &recoveryDMChannel{controllableChannel: newControllableChannel(event.ChannelDM), results: tc.proof}
			sender := &recordingSender{}
			a, err := NewDemo(ctx, DemoOptions{SelfID: "1001", SelfName: "鱼", Channels: []channel.Channel{dm},
				ActionSender: sender, Script: llm.RuleReplier(nil, "收到你的消息啦。"), AutoApproveDM: true})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close(context.Background())
			incoming := event.AttachDMProvenance(event.Event{ID: "dm:1001:2001:5001", DedupeKey: "dm:1001:2001:5001",
				Source: "bilibili-dm", Channel: event.ChannelDM, ThreadID: "dm:1001:2001", ActorID: "2001",
				AddresseeID: "1001", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "一条历史私信", OccurredAt: at},
				event.DMProvenance{RecvActor: "1001", PeerID: "2001", MsgKey: "5001", MsgSeqno: "10",
					CollectMode: event.DMCollectModeBackfill, CollectSource: event.DMCollectSourceSessionMsgs,
					TimeTrust: event.DMTimeTrustPlatform, PlatformAt: at.Format(time.RFC3339), ReadStatus: event.DMReadStatusUnread})
			if _, err := a.Ingest(ctx, incoming); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Tick(ctx); err != nil || sender.Total() != 0 || dm.calls.Load() != 0 {
				t.Fatalf("历史私信不得自动发送或核对：%v", err)
			}
			_, err = a.ResolveInboundReply(ctx, incoming.ID, channel.ResolveReply, "owner", "明确选择回复")
			if (err != nil) != tc.selectErr {
				t.Fatalf("单条回复选择结果：%v", err)
			}
			if err := a.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			entry, err := a.Stores.Continuity.GetInboundReply(ctx, incoming.ID)
			if err != nil || entry.Status != tc.status || sender.Total() != tc.sent || int(dm.calls.Load()) != len(tc.proof) {
				t.Fatalf("账本=%s，投递=%d，复核=%d：%v", entry.Status, sender.Total(), dm.calls.Load(), err)
			}
			if tc.sent == 1 {
				if _, err := a.ResolveInboundReply(ctx, incoming.ID, channel.ResolveReply, "owner", "重复点击"); err == nil || sender.Total() != 1 {
					t.Fatal("同一入站不应再次获得发送资格")
				}
			}
		})
	}
}
