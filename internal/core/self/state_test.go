package self

import (
	"math"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestStateWeightsAmbientSpeechMentionsAndConfirmedReplies(t *testing.T) {
	start := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	neutral := DefaultState(start)
	state := neutral
	for i := 0; i < 400; i++ {
		now := start.Add(time.Duration(i) * 200 * time.Millisecond)
		state = state.ApplyEvent(event.Event{
			Kind: event.KindMessage, Channel: event.ChannelLive, ActorID: "viewer", AddresseeID: "host",
			Text: "主播，这张牌是垃圾牌吗？", OccurredAt: now,
		}, now, "fish")
	}
	if state.SocialBattery != neutral.SocialBattery || state.Stress != neutral.Stress ||
		state.Mood != neutral.Mood || state.Engagement <= neutral.Engagement || state.Engagement > 0.63 {
		t.Fatalf("旁听应提高投入，但不消耗社交电量或误判对话压力：%+v", state)
	}
	now := start.Add(2 * time.Minute)
	direct := event.Event{Kind: event.KindMessage, Channel: event.ChannelLive, ActorID: "viewer", AddresseeID: "fish", OccurredAt: now}
	addressed := state.ApplyEvent(direct, now, "fish")
	if addressed.Engagement <= state.Engagement || addressed.SocialBattery >= state.SocialBattery {
		t.Fatalf("点名应比旁听更有影响：%+v", addressed)
	}
	reply := event.Event{Kind: event.KindActionSent, Channel: event.ChannelLive, ActorID: "fish", OccurredAt: now}
	replied := addressed.ApplyEvent(reply, now, "fish")
	if replied.Energy >= addressed.Energy || replied.SocialBattery >= addressed.SocialBattery {
		t.Fatalf("实际发言应消耗能量和社交电量：%+v", replied)
	}
	for i := 0; i < 80; i++ {
		replied = replied.ApplyEvent(direct, now, "fish").ApplyEvent(reply, now, "fish")
	}
	if replied.SocialBattery < 0.22 || replied.Engagement > 0.87 ||
		replied.ProactiveRestReason() == "" || replied.ReplyGuidance() == "" {
		t.Fatalf("高负荷应有软边界并暂缓主动接话：%+v", replied)
	}
	recovered := replied.At(now.Add(22 * time.Minute))
	want := (replied.SocialBattery + neutral.SocialBattery) / 2
	if math.Abs(recovered.SocialBattery-want) > 1e-9 || recovered.ProactiveRestReason() != "" ||
		recovered.UpdatedAt != replied.UpdatedAt || recovered.Version != replied.Version {
		t.Fatalf("静默恢复不应改写事件时间与版本：%+v，期望社交电量 %.3f", recovered, want)
	}
	for _, ignored := range []event.Event{
		{Kind: event.KindPresence, ActorID: "fish", OccurredAt: now},
		{Kind: event.KindActionSent, Channel: event.ChannelLive, ActorID: "viewer", OccurredAt: now},
		{Kind: event.KindMessage, Channel: event.ChannelDM, ActorID: "viewer", AddresseeID: "fish", Tags: []string{event.TagDMHistoryOnly}, OccurredAt: now},
		{Kind: event.KindMessage, Channel: event.ChannelLive, ActorID: "viewer", AddresseeID: "fish", OccurredAt: now.Add(-time.Hour)},
	} {
		if got := replied.ApplyEvent(ignored, now, "fish"); got != replied {
			t.Fatalf("后台事件、他人动作和回填历史应跳过状态更新：%+v", ignored)
		}
	}
}
