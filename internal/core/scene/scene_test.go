package scene

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
)

func ev(id, actor, name, text string, at time.Time) event.Event {
	return event.Event{
		ID: id, ThreadID: "room-1", Channel: event.ChannelLive, ActorID: actor,
		ActorName: name, Kind: event.KindMessage, Text: text, Scope: event.ScopePublic,
		OccurredAt: at, ReceivedAt: at,
	}
}

func TestAliasSurvivesWithoutSummarizer(t *testing.T) {
	now := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	s := New(Thread{ID: "room-1", Kind: KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	s = Apply(s, ev("e1", "u-a", "甲", "以后叫我 A", now), "fish")
	s = Apply(s, ev("e2", "u-b", "乙", "为什么叫他 A？", now.Add(time.Second)), "fish")
	alias, ok := selfCurrent(s, "u-a", now.Add(2*time.Second))
	if !ok || alias != "A" {
		t.Fatalf("A 的即时称呼应存在，得到 %q ok=%v", alias, ok)
	}
	if len(OpenQuestionsFor(s)) != 1 {
		t.Fatalf("B 的问题应进入场景，得到 %+v", s.OpenQuestions)
	}
	if !containsAll(Digest(s, now.Add(2*time.Second)), "A", "为什么") {
		t.Fatalf("摘要缺少称呼或问题：%s", Digest(s, now.Add(2*time.Second)))
	}
}

func TestAliasRevocationAndBoundary(t *testing.T) {
	now := time.Now().UTC()
	s := New(Thread{ID: "room-1", Kind: KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	s = Apply(s, ev("e1", "u-a", "甲", "叫我 A", now), "fish")
	s = Apply(s, ev("e2", "u-a", "甲", "别叫我 A，也不要问年龄", now.Add(time.Second)), "fish")
	if _, ok := selfCurrent(s, "u-a", now.Add(2*time.Second)); ok {
		t.Fatal("撤回后不应再有有效称呼")
	}
	if len(self.ActiveBoundaries(s.Boundaries, s.ThreadID)) == 0 {
		t.Fatal("明确边界应写入场景")
	}
}

func TestSocialObservationIsNotUserFact(t *testing.T) {
	now := time.Now().UTC()
	s := New(Thread{ID: "room-1", Kind: KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	s = Apply(s, ev("e1", "u-a", "甲", "大家好", now), "fish")
	s = Apply(s, ev("e2", "u-b", "乙", "甲有点偏颇", now.Add(time.Second)), "fish")
	if len(s.Social) != 1 || s.Social[0].EntityID != "u-a" || s.Social[0].Stance != "bias" {
		t.Fatalf("争论应只进入社会观察：%+v", s.Social)
	}
}

func TestDirectMentionIsSceneFact(t *testing.T) {
	now := time.Now().UTC()
	s := New(Thread{ID: "room-1", Kind: KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	e := ev("direct-1", "u-a", "甲", "鱼你好", now)
	e.AddresseeID = "fish"
	s = Apply(s, e, "fish")
	mentions := OpenMentionsFor(s)
	if len(mentions) != 1 || mentions[0].EventID != "direct-1" {
		t.Fatalf("直接点名未进入场景：%+v", s.Mentions)
	}
	if !containsAll(Digest(s, now), "直接点名", "鱼你好") {
		t.Fatalf("摘要缺少直接点名：%s", Digest(s, now))
	}
	s = Apply(s, event.Event{
		ID: "action-1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "fish",
		Kind: event.KindActionSent, ReplyTo: "direct-1", AddresseeID: "u-a",
		OccurredAt: now.Add(time.Second),
	}, "fish")
	if len(OpenMentionsFor(s)) != 0 {
		t.Fatalf("回复后点名应结清：%+v", s.Mentions)
	}
}

func TestTopicsFromTextAndDigest(t *testing.T) {
	now := time.Now().UTC()
	s := New(Thread{ID: "room-1", Kind: KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	s = Apply(s, ev("topic-1", "u-a", "甲", "今天聊猫和游戏", now), "fish")
	if len(s.Topics) < 2 {
		t.Fatalf("应从文本生成话题：%+v", s.Topics)
	}
	if !containsAll(Digest(s, now), "热门话题", "猫", "游戏") {
		t.Fatalf("摘要缺少热门话题：%s", Digest(s, now))
	}
}

func selfCurrent(s Scene, owner string, at time.Time) (string, bool) {
	active, ok := self.Current(s.Aliases, s.ThreadID, owner, at)
	if !ok {
		return "", false
	}
	return active.Alias, true
}

func containsAll(s string, values ...string) bool {
	for _, v := range values {
		found := false
		for i := 0; i+len(v) <= len(s); i++ {
			if s[i:i+len(v)] == v {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
