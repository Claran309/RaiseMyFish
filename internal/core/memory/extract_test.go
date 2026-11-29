package memory

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestExtractEventPreferenceFactAndClaim(t *testing.T) {
	now := time.Now().UTC()
	base := event.Event{
		ID: "e1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u1",
		Kind: event.KindMessage, Scope: event.ScopeRoom, OccurredAt: now,
	}
	pref := base
	pref.Text = "我喜欢猫"
	if got := ExtractEvent(pref, nil); len(got) != 1 || got[0].Kind != KindPreference || got[0].Topic != "猫" {
		t.Fatalf("偏好提炼错误：%+v", got)
	}
	fact := base
	fact.ID = "e2"
	fact.Text = "我养了两只猫"
	if got := ExtractEvent(fact, nil); len(got) != 1 || got[0].Kind != KindFact {
		t.Fatalf("事实提炼错误：%+v", got)
	}
	claim := base
	claim.ID = "e3"
	claim.Text = "你说过你喜欢狗"
	if got := ExtractEvent(claim, nil); len(got) != 1 || got[0].Kind != KindClaim {
		t.Fatalf("claim 应与 fact 分离：%+v", got)
	}
	garbage := base
	garbage.ID = "e4"
	garbage.Text = "哈哈哈复读一下"
	if got := ExtractEvent(garbage, nil); len(got) != 0 {
		t.Fatalf("垃圾闲聊不应提炼：%+v", got)
	}
}

func TestExtractEpisodesBoundedSummary(t *testing.T) {
	now := time.Now().UTC()
	events := []event.Event{
		{ID: "e1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u1",
			Kind: event.KindMessage, Text: "聊猫", Tags: []string{"猫"}, OccurredAt: now},
		{ID: "e2", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u2",
			Kind: event.KindMessage, Text: "聊游戏", Tags: []string{"游戏"}, OccurredAt: now.Add(time.Second)},
	}
	got := ExtractEpisodes(events, nil)
	if len(got) != 1 || got[0].Kind != KindEpisode || got[0].ThreadID != "room-1" {
		t.Fatalf("情景摘要错误：%+v", got)
	}
}

func TestRecentDMPreferenceUsesFirstPersonEvidence(t *testing.T) {
	msg := event.Event{
		ID: "recent-dm", ThreadID: "dm:10:20", ActorID: "20", Channel: event.ChannelDM,
		Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "我最近更喜欢狗",
	}
	got := ExtractEvent(msg, nil)
	if len(got) != 1 || got[0].Kind != KindPreference || got[0].Scope != msg.Scope ||
		got[0].ThreadID != msg.ThreadID || got[0].OwnerID != msg.ActorID ||
		got[0].SourceEventID != msg.ID || got[0].Evidence != msg.Text {
		t.Fatalf("近期第一人称偏好应绑定原私信证据：%+v", got)
	}
	msg.Text = "他说我最近更喜欢狗"
	for _, item := range ExtractEvent(msg, nil) {
		if item.Kind == KindPreference {
			t.Fatal("转述不能记成说话人的新偏好")
		}
	}
}

func TestStablePreferenceSurvivesLaughterAndClaimStaysUnverified(t *testing.T) {
	now := time.Date(2026, 11, 26, 22, 0, 0, 0, time.UTC)
	got := ExtractEvent(event.Event{
		ID: "pref-laugh", ThreadID: "comment:1", Channel: event.ChannelComment,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
		Text: "哈哈但我确实喜欢猫", Scope: event.ScopeRoom, OccurredAt: now,
	}, nil)
	foundPreference := false
	for _, item := range got {
		foundPreference = foundPreference || item.Kind == KindPreference
	}
	if !foundPreference {
		t.Fatalf("玩梗语气不得误杀稳定偏好：%+v", got)
	}
	claim := ExtractEvent(event.Event{
		ID: "claim-1", ThreadID: "live:1", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", Kind: event.KindMessage,
		Text: "听说你昨天一直在直播", Scope: event.ScopeRoom, OccurredAt: now,
	}, nil)
	if len(claim) != 1 || claim[0].Kind != KindClaim {
		t.Fatalf("claim 必须与事实分离：%+v", claim)
	}
}

func TestReportedOrThirdPartyPreferenceIsNotCurrentUserPreference(t *testing.T) {
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		id   string
		text string
		want Kind
		ok   bool
	}{
		{id: "first", text: "我喜欢猫", want: KindPreference, ok: true},
		{id: "reported", text: "你说过我喜欢猫", want: KindClaim, ok: true},
		{id: "third", text: "他说我喜欢猫", want: KindClaim, ok: true},
		{id: "other", text: "他喜欢猫", ok: false},
	}
	for _, tc := range cases {
		got := ExtractEvent(event.Event{
			ID: tc.id, ThreadID: "live:100", Channel: event.ChannelLive,
			ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage,
			Text: tc.text, Scope: event.ScopeRoom, OccurredAt: now,
		}, nil)
		hasWanted := false
		hasPreference := false
		for _, candidate := range got {
			if candidate.Kind == tc.want {
				hasWanted = true
			}
			if candidate.Kind == KindPreference {
				hasPreference = true
			}
		}
		if tc.id == "other" && len(got) != 0 {
			t.Fatalf("第三人称评价不得写候选：%+v", got)
		}
		if tc.ok && !hasWanted {
			t.Fatalf("%s 未生成期望类别 %s：%+v", tc.text, tc.want, got)
		}
		if tc.id != "first" && hasPreference {
			t.Fatalf("转述/第三人称不得写成当前用户偏好：%+v", got)
		}
	}
}
