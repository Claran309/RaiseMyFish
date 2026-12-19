package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/viewer"
)

func TestExtractionGarbageDoesNotWriteLongTermFact(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 16, 10, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "garbage-1", ThreadID: "room-garbage", Channel: event.ChannelLive,
		ActorID: "u-noise", ActorName: "路人", Kind: event.KindMessage,
		Text: "哈哈哈哈 随便说说 复读一下", OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "room-garbage"); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 100); err != nil {
		t.Fatal(err)
	}
	items, err := backend.Memory.ListRecentByOwner(ctx, "u-noise", now.Add(-time.Hour), 20)
	if err != nil || len(items) != 0 {
		t.Fatalf("垃圾闲聊不得写长期事实：%+v %v", items, err)
	}
}

func TestExtractionFailureDoesNotBlockReply(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 16, 20, 0, 0, time.UTC)
	backend := newTestBackend(now)
	sender := dryrun.New()
	failing := &failingMemory{Repository: backend.Memory, cursor: backend.Memory, timeline: backend.Memory}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Memory: failing, Sender: sender,
		Script: llm.RuleReplier(nil, "还在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "extract-fail", ThreadID: "room-extract-fail", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
		Text: "我喜欢猫", OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "room-extract-fail"); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 100); err == nil {
		t.Fatal("记忆仓储失败时提炼任务应返回错误以触发重试")
	}
	ingest(t, ctx, a, event.Event{
		ID: "reply-after-fail", ThreadID: "room-extract-fail", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now.Add(time.Second),
	})
	if err := a.Room.Wait(ctx, "room-extract-fail"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("提炼失败不得阻塞回复：%+v", sender.Stats())
	}
}

type failingMemory struct {
	memory.Repository
	cursor   memory.ExtractionCursorStore
	timeline memory.OwnerTimeline
}

func (f *failingMemory) Upsert(context.Context, memory.Item) (memory.Item, error) {
	return memory.Item{}, errors.New("memory upsert unavailable")
}

func (f *failingMemory) LoadMemoryExtractSeq(ctx context.Context, key string) (int64, error) {
	return f.cursor.LoadMemoryExtractSeq(ctx, key)
}

func (f *failingMemory) SaveMemoryExtractSeq(ctx context.Context, key string, seq int64) error {
	return f.cursor.SaveMemoryExtractSeq(ctx, key, seq)
}

func (f *failingMemory) ListRecentByOwner(ctx context.Context, ownerID string, since time.Time, limit int) ([]memory.Item, error) {
	return f.timeline.ListRecentByOwner(ctx, ownerID, since, limit)
}

func TestDirectMentionNonQuestionSendsAndNoiseStaysSilent(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Sender: sender, Script: llm.RuleReplier(nil, "我在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "mention-1", ThreadID: "room-mention", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, Tags: []string{"direct"}, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "room-mention"); err != nil {
		t.Fatal(err)
	}
	result, err := a.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Opportunities != 1 || sender.Stats().Sent != 1 {
		t.Fatalf("直接点名非问句应产生并发送：tick=%+v sender=%+v", result, sender.Stats())
	}
	ingest(t, ctx, a, event.Event{
		ID: "noise-1", ThreadID: "room-noise", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", Kind: event.KindMessage,
		Text: "路过看看", Salience: 0.1, OccurredAt: now.Add(time.Second),
	})
	if err := a.Room.Wait(ctx, "room-noise"); err != nil {
		t.Fatal(err)
	}
	result, err = a.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Opportunities != 0 || sender.Stats().Sent != 1 {
		t.Fatalf("普通噪音不应回复：tick=%+v sender=%+v", result, sender.Stats())
	}
}

func TestPreferenceExtractionInjectedNextTurnAndIdempotent(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 15, 10, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: llm.RuleReplier(nil, "记得。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "pref-1", ThreadID: "room-pref", Channel: event.ChannelLive,
		ActorID: "u-pref", ActorName: "猫猫", Kind: event.KindMessage,
		Text: "我喜欢猫", OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "room-pref"); err != nil {
		t.Fatal(err)
	}
	if err := a.enqueueMemoryExtract(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Jobs.Step(ctx, 10); err != nil {
		t.Fatal(err)
	}
	items, err := backend.Memory.ListRecentByOwner(ctx, "u-pref", now.Add(-time.Hour), 20)
	if err != nil || len(items) != 1 || items[0].Kind != memory.KindPreference {
		t.Fatalf("偏好未提炼：%+v %v", items, err)
	}
	relationship, err := backend.Self.GetRelationship(ctx, "room-pref", "u-pref")
	if err != nil || !strings.Contains(relationship.Summary, "喜欢猫") {
		t.Fatalf("关系摘要未随偏好更新：%+v %v", relationship, err)
	}
	ingest(t, ctx, a, event.Event{
		ID: "pref-2", ThreadID: "room-pref", Channel: event.ChannelLive,
		ActorID: "u-pref", ActorName: "猫猫", Kind: event.KindMessage,
		Text: "我喜欢猫", OccurredAt: now.Add(time.Second),
	})
	if err := a.Room.Wait(ctx, "room-pref"); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 100); err != nil {
		t.Fatal(err)
	}
	items, err = backend.Memory.ListRecentByOwner(ctx, "u-pref", now.Add(-time.Hour), 20)
	if err != nil || len(items) != 1 {
		t.Fatalf("重复偏好不应重复写：%+v %v", items, err)
	}
	ingest(t, ctx, a, event.Event{
		ID: "pref-q", ThreadID: "room-pref", Channel: event.ChannelLive,
		ActorID: "u-pref", ActorName: "猫猫", Kind: event.KindMessage,
		Text: "我喜欢什么？", OccurredAt: now.Add(2 * time.Second),
	})
	if err := a.Room.Wait(ctx, "room-pref"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := backend.Contexts.ListSnapshots(ctx, "room-pref", 1)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("缺少上下文快照：%v", err)
	}
	if !strings.Contains(snaps[0].Rendered, "我喜欢猫") {
		t.Fatalf("下一轮上下文看不到偏好：\n%s", snaps[0].Rendered)
	}
	foundFact := false
	for _, participant := range snaps[0].Participants {
		if participant.ActorID == "u-pref" {
			for _, fact := range participant.Facts {
				foundFact = foundFact || strings.Contains(fact, "喜欢猫")
			}
		}
	}
	if !foundFact {
		t.Fatalf("ParticipantCard.Facts 未注入观众偏好：%+v", snaps[0].Participants)
	}
}

func TestDMViewerProfileDoesNotLeakToLive(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 15, 20, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "dm-pref", ThreadID: "dm:u-secret", Channel: event.ChannelDM,
		ActorID: "u-secret", ActorName: "秘密", AddresseeID: "u-secret",
		Kind: event.KindMessage, Text: "我喜欢狗", Scope: event.ScopeUserPrivate,
		OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "dm:u-secret"); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 100); err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "dm-profile-q", ThreadID: "dm:u-secret", Channel: event.ChannelDM,
		ActorID: "u-secret", ActorName: "秘密", AddresseeID: "u-secret",
		Kind: event.KindMessage, Text: "我喜欢什么？", Scope: event.ScopeUserPrivate,
		OccurredAt: now.Add(time.Second),
	}, "fish", "u-secret", "dm-profile-q"))
	if err := a.Room.Wait(ctx, "dm:u-secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	dmSnaps, err := backend.Contexts.ListSnapshots(ctx, "dm:u-secret", 10)
	if err != nil {
		t.Fatal(err)
	}
	dmVisible := false
	for _, snapshot := range dmSnaps {
		dmVisible = dmVisible || strings.Contains(snapshot.Rendered, "喜欢狗")
	}
	if !dmVisible {
		t.Fatalf("DM 下一轮应看到自己的私密档案：%+v", dmSnaps)
	}
	if _, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "live:room-dm-leak", "u-secret"); err != viewer.ErrNotFound {
		t.Fatalf("私信档案不得以 room scope 读取：%v", err)
	}
	sender := a.Sender.(*dryrun.Sender)
	ingest(t, ctx, a, event.Event{
		ID: "live-q", ThreadID: "live:room-dm-leak", Channel: event.ChannelLive,
		ActorID: "u-other", ActorName: "路人", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now.Add(2 * time.Second),
	})
	if err := a.Room.Wait(ctx, "live:room-dm-leak"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := backend.Contexts.ListSnapshots(ctx, "live:room-dm-leak", 1)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("缺少直播上下文：%v", err)
	}
	if strings.Contains(snaps[0].Rendered, "喜欢狗") {
		t.Fatalf("DM 档案泄漏到直播上下文：\n%s", snaps[0].Rendered)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("直播自身仍应回复：%+v", sender.Stats())
	}
}

func TestSummaryNotInjectedIntoNextContext(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 15, 30, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if err := backend.Memory.SaveSummary(ctx, memory.Summary{
		ID: "summary-session-1", Resolution: "session", Scope: event.ScopeRoom,
		ThreadID: "room-summary-visible", Text: "刚才聊过猫和游戏。",
		From: now.Add(-time.Hour), To: now, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, a, event.Event{
		ID: "summary-q", ThreadID: "room-summary-visible", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "room-summary-visible"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := backend.Contexts.ListSnapshots(ctx, "room-summary-visible", 1)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("缺少上下文：%v", err)
	}
	if len(snaps[0].MemoryBrief.Summaries) != 0 || strings.Contains(snaps[0].Rendered, "聊过猫") {
		t.Fatalf("摘要被盲注：%+v\n%s", snaps[0].MemoryBrief, snaps[0].Rendered)
	}
}

func TestGapPublicAndInternalReasonsByScope(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 15, 40, 0, 0, time.UTC)
	backend := newTestBackend(now)
	end := now.Add(-time.Hour)
	gap, err := backend.Self.RecordGap(ctx, self.PresenceInterval{
		Online: false, StartedAt: now.Add(-6 * time.Hour), LastSeenAt: end, EndedAt: &end,
		ReasonCode: "owner_injected", ReasonText: "家里路由器坏了", PublicText: "家里断网",
		Source: "test", Confidence: 1, CreatedAt: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", OwnerIDs: []string{"u-owner"},
		Now: func() time.Time { return now }, Backend: backend, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if _, err := a.Operator.InjectPresenceReason(ctx, gap.ID, "家里路由器坏了", "家里断网", "owner"); err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, a, event.Event{
		ID: "gap-live", ThreadID: "live:gap", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼鱼，昨天为什么离线？", Salience: 1, OccurredAt: now,
	})
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "gap-dm", ThreadID: "dm:gap", Channel: event.ChannelDM,
		ActorID: "u-dm", ActorName: "私信", AddresseeID: "u-dm", Kind: event.KindMessage,
		Scope: event.ScopeUserPrivate, Text: "你昨天怎么没上线？", OccurredAt: now,
	}, "fish", "u-dm", "gap-dm"))
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "gap-owner-dm", ThreadID: "dm:owner-gap", Channel: event.ChannelDM,
		ActorID: "u-owner", ActorName: "主人", AddresseeID: "u-owner", Kind: event.KindMessage,
		Scope: event.ScopeUserPrivate, Text: "你昨天怎么没上线？", OccurredAt: now,
	}, "fish", "u-owner", "gap-owner-dm"))
	if err := a.Room.Wait(ctx, "live:gap"); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "dm:gap"); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "dm:owner-gap"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	liveSnaps, _ := backend.Contexts.ListSnapshots(ctx, "live:gap", 1)
	dmSnaps, _ := backend.Contexts.ListSnapshots(ctx, "dm:gap", 1)
	ownerDMSnaps, _ := backend.Contexts.ListSnapshots(ctx, "dm:owner-gap", 1)
	if len(liveSnaps) == 0 || len(dmSnaps) == 0 || len(ownerDMSnaps) == 0 {
		t.Fatalf("缺少 gap 上下文：live=%d dm=%d ownerDM=%d", len(liveSnaps), len(dmSnaps), len(ownerDMSnaps))
	}
	if liveSnaps[0].SelfCard.Gap == nil || liveSnaps[0].SelfCard.Gap.PublicText != "家里断网" ||
		liveSnaps[0].SelfCard.Gap.InternalText != "" {
		t.Fatalf("直播只应看到公开原因：%+v", liveSnaps[0].SelfCard.Gap)
	}
	if strings.Contains(liveSnaps[0].Rendered, "路由器") {
		t.Fatalf("内部原因不得进直播上下文：\n%s", liveSnaps[0].Rendered)
	}
	if !strings.Contains(liveSnaps[0].Rendered, "历史区间记忆") || !strings.Contains(liveSnaps[0].Rendered, "公开原因：家里断网") {
		t.Fatal("直播历史回想应读取公开离线解释")
	}
	if dmSnaps[0].SelfCard.Gap == nil || dmSnaps[0].SelfCard.Gap.PublicText != "家里断网" ||
		dmSnaps[0].SelfCard.Gap.InternalText != "" {
		t.Fatalf("普通私聊不得读取内部原因：%+v", dmSnaps[0].SelfCard.Gap)
	}
	if strings.Contains(dmSnaps[0].Rendered, "路由器") {
		t.Fatalf("内部原因不得进普通私聊上下文：\n%s", dmSnaps[0].Rendered)
	}
	if ownerDMSnaps[0].SelfCard.Gap == nil || ownerDMSnaps[0].SelfCard.Gap.InternalText != "家里路由器坏了" {
		t.Fatalf("主人私聊应拿到内部原因：%+v", ownerDMSnaps[0].SelfCard.Gap)
	}
}

func TestOldStartupGapIsNotRepeatedInNarrative(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 16, 0, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	a.StartupGap = &self.Gap{
		From: now.Add(-72 * time.Hour), To: now.Add(-48 * time.Hour),
		Duration: 24 * time.Hour, PublicText: "旧原因",
	}
	if err := a.RefreshNarrative(ctx); err != nil {
		t.Fatal(err)
	}
	narrative, err := backend.Self.LatestNarrative(ctx, "day")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(narrative.Text, "离线了约") || strings.Contains(narrative.Text, "旧原因") {
		t.Fatalf("超过有效期的启动 gap 不应反复写入叙事：%s", narrative.Text)
	}
}

func TestSelfCardRecentActionsPopulated(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 16, 30, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "recent-action", ThreadID: "live:actions", Channel: event.ChannelLive,
		ActorID: "fish", ActorName: "鱼", Kind: event.KindActionSent,
		Text: "刚才说过这句话", Scope: event.ScopeRoom, OccurredAt: now,
	})
	ingest(t, ctx, a, event.Event{
		ID: "action-q", ThreadID: "live:actions", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now.Add(time.Second),
	})
	if err := a.Room.Wait(ctx, "live:actions"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := backend.Contexts.ListSnapshots(ctx, "live:actions", 1)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("缺少上下文：%v", err)
	}
	if len(snaps[0].SelfCard.RecentActions) == 0 ||
		!strings.Contains(snaps[0].Rendered, "刚才说过这句话") {
		t.Fatalf("SelfCard.RecentActions 未注入：%+v\n%s", snaps[0].SelfCard, snaps[0].Rendered)
	}
}

func TestRefreshNarrativeKeepsOpenQuestionsInSourceThreads(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 16, 40, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	for i, threadID := range []string{"live:narrative-a", "live:narrative-b"} {
		ingest(t, ctx, a, event.Event{
			ID: threadID + "-q", ThreadID: threadID, Channel: event.ChannelLive,
			ActorID: "u" + string(rune('a'+i)), ActorName: "观众", AddresseeID: "fish",
			Kind: event.KindMessage, Text: "鱼你还在吗？", OccurredAt: now.Add(time.Duration(i) * time.Second),
		})
		if err := a.Room.Wait(ctx, threadID); err != nil {
			t.Fatal(err)
		}
		sc, err := a.Room.Snapshot(ctx, threadID)
		if err != nil || len(scene.OpenQuestionsFor(sc)) != 1 {
			t.Fatalf("线程应保留自己的未回答问题：%+v，%v", sc.OpenQuestions, err)
		}
	}
	if err := a.RefreshNarrative(ctx); err != nil {
		t.Fatal(err)
	}
	narrative, err := backend.Self.LatestNarrative(ctx, "day")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(narrative.Text, "问题没回答") {
		t.Fatalf("共享自述不应使用线程内问题计数：%s", narrative.Text)
	}
}
