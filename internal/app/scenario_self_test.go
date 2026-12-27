package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
)

func TestScenarioOfflineGapAndOwnerInjection(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock,
		Script: llm.RuleReplier(nil, "嗯。"), AutoApproveDM: true, AutoApproveComment: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	start := now.Add(-72 * time.Hour)
	lastSeen := now.Add(-48 * time.Hour)
	if _, err := a.Stores.Self.OpenPresence(ctx, self.PresenceInterval{
		Online: true, StartedAt: start, LastSeenAt: lastSeen, Source: "test", CreatedAt: start,
	}); err != nil {
		t.Fatal(err)
	}
	gap, err := a.Presence.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gap.IntervalID == 0 || gap.Duration < 47*time.Hour {
		t.Fatalf("未检测到离线 gap：%+v", gap)
	}
	msg, err := a.Operator.Ask(ctx, "你这两天为什么没上线？", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.Answer, "supported") || !strings.Contains(msg.Answer, "没有") {
		t.Fatalf("未命中的原因必须承认未知：%s", msg.Answer)
	}
	if _, err := a.Operator.InjectPresenceReason(ctx, gap.IntervalID, "环境压测，资源不足", "设备出了状况，被迫下线", "owner"); err != nil {
		t.Fatal(err)
	}
	msg, err = a.Operator.Ask(ctx, "你这两天为什么没上线？", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.Answer, "设备出了状况") {
		t.Fatalf("主人注入的公开原因没有进入回答：%s", msg.Answer)
	}
	audits, err := a.Stores.Audit.ListAudit(ctx, 10)
	if err != nil || len(audits) == 0 {
		t.Fatalf("主人注入必须可审计：%v", err)
	}
}

func TestScenarioHumorThenFactFrame(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 21, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	sender := dryrun.New()
	script := llm.RuleReplier([]llm.Rule{
		{Contains: "核查事实：unknown", Reply: "记录里没有这一条，我不敢乱说。"},
	}, "先接住梗。")
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "鱼", Now: clock,
		Sender: sender, Script: script, AutoApproveDM: true, AutoApproveComment: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	for _, e := range []event.Event{
		{ID: "h1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u1", ActorName: "甲",
			AddresseeID: "fish", Kind: event.KindMessage, Text: "鱼你在直播吗哈哈哈", OccurredAt: now},
		{ID: "f1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u1", ActorName: "甲",
			AddresseeID: "fish", Kind: event.KindMessage, Text: "我说真的，你到底有没有直播？",
			OccurredAt: now.Add(time.Second)},
	} {
		e.ReceivedAt = e.OccurredAt
		if _, err := a.Ingest(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Room.Wait(ctx, "room-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := a.Stores.Contexts.ListSnapshots(ctx, "room-1", 1)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("缺少上下文：%v", err)
	}
	joined := strings.Join(snaps[0].PolicyHints, "\n")
	if !strings.Contains(joined, "核查事实：unknown") {
		t.Fatalf("认真求证时应切事实帧：%s", joined)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("应发送一条事实帧回复：%+v", sender.Stats())
	}
}

func TestScenarioFactGuardVerdicts(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 22, 0, 0, 0, time.UTC)
	backend := newTestBackend(now)
	if _, err := backend.Self.OpenPresence(ctx, self.PresenceInterval{
		Online: true, StartedAt: now.Add(-time.Hour), LastSeenAt: now, Source: "test", CreatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.EventLog.Append(ctx, event.Event{
		ID: "a1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "fish", ActorName: "鱼",
		Kind: event.KindActionSent, Text: "我今晚直播", OccurredAt: now, ReceivedAt: now, DedupeKey: "a1",
	}); err != nil {
		t.Fatal(err)
	}
	guard := NewFactGuardForTest(backend, now)
	cases := []struct {
		claim self.FactClaim
		want  self.FactVerdict
	}{
		{self.FactClaim{Kind: self.FactOnline, Raw: "你现在在线吗"}, self.VerdictSupported},
		{self.FactClaim{Kind: self.FactOnline, Raw: "你这两天没上线吧"}, self.VerdictContradicted},
		{self.FactClaim{Kind: self.FactSaid, Raw: "你说你会直播"}, self.VerdictSupported},
		{self.FactClaim{Kind: self.FactStream, Raw: "你昨天直播了吗"}, self.VerdictUnknown},
	}
	for _, tc := range cases {
		got, err := guard.Check(ctx, tc.claim)
		if err != nil {
			t.Fatal(err)
		}
		if got.Verdict != tc.want {
			t.Fatalf("claim %q verdict=%s want=%s summary=%s", tc.claim.Raw, got.Verdict, tc.want, got.Summary)
		}
	}
}
