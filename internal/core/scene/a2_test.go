package scene

import (
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestA2Observed(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	sc := applyTopics(Scene{ThreadID: "room-a2"}, event.Event{Tags: []string{"direct", "question", "mention", event.TagDMReplyEligible, "猫"}})
	if len(sc.Topics) != 1 || sc.Topics[0].Name != "猫" {
		t.Error(sc.Topics)
	}
	sc = Apply(sc, event.Event{ID: "turn-a", ThreadID: "room-a2", Channel: event.ChannelQQ, ActorID: "u-1", Kind: event.KindMessage, Text: "你好", OccurredAt: now}, "fish")
	if !strings.Contains(Digest(sc, now), "turn-a") {
		t.Error("缺少未回复记录")
	}
	// 非回执来源的 KindActionSent 不得清除静默未回复标记。
	unverified := Apply(sc, event.Event{ID: "sent-unverified", ThreadID: "room-a2", Channel: event.ChannelQQ, ActorID: "fish", Kind: event.KindActionSent, ReplyTo: "turn-a", Text: "草稿", OccurredAt: now.Add(time.Second)}, "fish")
	if !strings.Contains(Digest(unverified, now.Add(time.Second)), "turn-a") {
		t.Error("未确认外发不应清除静默未回复状态")
	}
	// 生产 action_ledger 确认回执事件应标记 Verified=true 并清除静默状态。
	sc = Apply(sc, event.Event{ID: "sent-acked", Source: "action_ledger", ThreadID: "room-a2", Channel: event.ChannelQQ, ActorID: "fish", Kind: event.KindActionSent, ReplyTo: "turn-a", Text: "收到啦", OccurredAt: now.Add(2 * time.Second)}, "fish")
	if len(sc.RecentActions) != 1 || !sc.RecentActions[0].Verified {
		t.Fatalf("action_ledger 回执事件应设置 Verified=true：%+v", sc.RecentActions)
	}
	if strings.Contains(Digest(sc, now.Add(2*time.Second)), "turn-a") {
		t.Error("已确认回复后不应继续出现在静默状态中")
	}
}
