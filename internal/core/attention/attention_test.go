package attention

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
)

func TestEvaluateOnlyDirectQuestionsAndMerge(t *testing.T) {
	now := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	s := scene.New(scene.Thread{ID: "room-1", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	s = scene.Apply(s, event.Event{
		ID: "e1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u1", ActorName: "甲",
		Kind: event.KindMessage, Text: "鱼你在吗？", AddresseeID: "fish", OccurredAt: now,
	}, "fish")
	s = scene.Apply(s, event.Event{
		ID: "e2", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u1", ActorName: "甲",
		Kind: event.KindMessage, Text: "今天直播吗？", AddresseeID: "fish", OccurredAt: now.Add(time.Second),
	}, "fish")
	s = scene.Apply(s, event.Event{
		ID: "e3", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u2", ActorName: "乙",
		Kind: event.KindMessage, Text: "路过", OccurredAt: now.Add(time.Second),
	}, "fish")
	res := Evaluate(Request{Scene: s, SelfID: "fish", Now: now.Add(2 * time.Second), Max: 8})
	if len(res.Opportunities) != 1 {
		t.Fatalf("同用户问题应合并为一个机会，得到 %+v", res.Opportunities)
	}
	if len(res.Opportunities[0].EventIDs) != 2 || res.Opportunities[0].Salience < 0.9 {
		t.Fatalf("机会聚合错误：%+v", res.Opportunities[0])
	}
}

func TestOverloadDropsLowSalience(t *testing.T) {
	now := time.Now().UTC()
	s := scene.New(scene.Thread{ID: "room-1", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	for i := 0; i < 30; i++ {
		s = scene.Apply(s, event.Event{
			ID: "q" + string(rune('a'+i)), ThreadID: "room-1", Channel: event.ChannelLive,
			ActorID: "u" + string(rune('a'+i)), Kind: event.KindMessage,
			Text: "有人吗？", OccurredAt: now.Add(time.Duration(i) * time.Millisecond),
		}, "fish")
	}
	res := Evaluate(Request{Scene: s, SelfID: "fish", Now: now.Add(time.Minute), Max: 5, Overloaded: true})
	if len(res.Opportunities) > 5 {
		t.Fatalf("过载时机会必须有界：%d", len(res.Opportunities))
	}
	if res.Deferred == 0 && res.Dropped == 0 {
		t.Fatal("过载应报告未完成/丢弃，不能假装全部处理")
	}
}

func TestDirectMentionNonQuestionBypassesSalienceGate(t *testing.T) {
	now := time.Now().UTC()
	s := scene.New(scene.Thread{ID: "room-1", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	s = scene.Apply(s, event.Event{
		ID: "direct-1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u1", ActorName: "甲",
		AddresseeID: "fish", Kind: event.KindMessage, Text: "鱼你好", OccurredAt: now,
	}, "fish")
	res := Evaluate(Request{Scene: s, SelfID: "fish", SelfNames: []string{"鱼"}, Now: now.Add(time.Second), Max: 8})
	if len(res.Opportunities) != 1 || res.Opportunities[0].EventIDs[0] != "direct-1" {
		t.Fatalf("直接点名非问句必须产生机会：%+v", res.Opportunities)
	}
	if res.Opportunities[0].Salience < 1 || res.Opportunities[0].Reason != "直接点名或回复主体" {
		t.Fatalf("直接点名候选错误：%+v", res.Opportunities[0])
	}
}

func TestPlainNoiseDoesNotProduceOpportunity(t *testing.T) {
	now := time.Now().UTC()
	s := scene.New(scene.Thread{ID: "room-1", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	s = scene.Apply(s, event.Event{
		ID: "noise-1", ThreadID: "room-1", Channel: event.ChannelLive, ActorID: "u1", ActorName: "甲",
		Kind: event.KindMessage, Text: "路过看看", Salience: 0.12, OccurredAt: now,
	}, "fish")
	res := Evaluate(Request{Scene: s, SelfID: "fish", SelfNames: []string{"鱼"}, Now: now.Add(time.Second), Max: 8})
	if len(res.Opportunities) != 0 {
		t.Fatalf("普通噪音不应产生机会：%+v", res.Opportunities)
	}
}

func TestHistoricalDMsRemainInSceneWithoutCreatingReplies(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s := scene.New(scene.Thread{ID: "dm:test", Kind: scene.KindDM, Channel: event.ChannelDM, CreatedAt: now})
	for _, old := range []event.Event{
		{ID: "old-question", Text: "鱼，你昨天在吗？", AddresseeID: "fish"},
		{ID: "old-plain", Text: "昨天的消息"},
	} {
		old.ThreadID, old.Channel, old.Kind = s.ThreadID, event.ChannelDM, event.KindMessage
		old.ActorID, old.Salience = "u1", 1
		old.OccurredAt, old.ReceivedAt = now.Add(-24*time.Hour), now
		s = scene.Apply(s, old, "fish")
	}
	if result := Evaluate(Request{Scene: s, SelfID: "fish", Now: now}); len(result.Opportunities) != 0 || len(s.Recent) != 2 {
		t.Fatalf("历史私信应进入场景但不能产生机会：%+v", result)
	}
	s = scene.Apply(s, event.MarkDMInboundEligible(event.Event{
		ID: "fresh", ThreadID: s.ThreadID, Channel: event.ChannelDM, Kind: event.KindMessage,
		ActorID: "u1", Text: "我刚到了", Salience: 1, OccurredAt: now.Add(-time.Second), ReceivedAt: now,
	}, "fish", "u1", "fresh"), "fish")
	result := Evaluate(Request{Scene: s, SelfID: "fish", Now: now})
	if len(result.Opportunities) != 1 || len(result.Opportunities[0].EventIDs) != 1 || result.Opportunities[0].EventIDs[0] != "fresh" {
		t.Fatalf("应仅回复新私信：%+v", result.Opportunities)
	}
	op := result.Opportunities[0]
	if op.StaleDMAt(now) || !op.StaleDMAt(op.Triggers[0].OccurredAt.Add(DMReplyWindow)) {
		t.Fatal("出队时应使用原始消息时间，到达窗口后过期")
	}
}

func TestLiveDirectOnlySkipsQuestionsForOtherViewers(t *testing.T) {
	now := time.Now().UTC()
	s := scene.New(scene.Thread{ID: "live:test", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	apply := func(id, target, text string) {
		s = scene.Apply(s, event.Event{
			ID: id, ThreadID: s.ThreadID, Channel: event.ChannelLive, Kind: event.KindMessage,
			ActorID: "viewer", AddresseeID: target, Text: text, Salience: 1, OccurredAt: now,
		}, "fish")
	}
	apply("ambient", "", "主播现在玩什么？")
	apply("other", "someone-else", "你玩什么？")
	req := Request{Scene: s, SelfID: "fish", LiveDirectOnly: true, Now: now}
	if result := Evaluate(req); len(result.Opportunities) != 0 {
		t.Fatalf("只回复点名模式应忽略普通和指向他人的问题：%+v", result)
	}
	apply("direct", "fish", "你好")
	req.Scene = s
	result := Evaluate(req)
	if len(result.Opportunities) != 1 || len(result.Opportunities[0].EventIDs) != 1 ||
		result.Opportunities[0].EventIDs[0] != "direct" {
		t.Fatalf("点名应保留，旁话不能并入同一触发：%+v", result)
	}
}

func TestQQGroupQuestions(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		text, to string
		dm       bool
		want     int
	}{
		{"有人吃饭吗？", "", false, 0}, {"有人吃饭吗？", "other", false, 0}, {"在吗？", "bot", false, 1}, {"小鱼在吗？", "", false, 1}, {"在吗？", "", true, 1},
	} {
		s := scene.New(scene.Thread{ID: "qq:group:test", Channel: event.ChannelQQ, Kind: scene.KindRoom})
		if tc.dm {
			s.Kind = scene.KindDM
		}
		s = scene.Apply(s, event.Event{ID: "q", ActorID: "u", Channel: event.ChannelQQ, Kind: event.KindMessage, Text: tc.text, AddresseeID: tc.to, OccurredAt: now}, "bot")
		s.Recent[0].Salience = 1
		res := Evaluate(Request{Scene: s, SelfID: "bot", SelfNames: []string{"小鱼"}, Now: now, Max: 1})
		if len(res.Opportunities) != tc.want || tc.want == 0 && len(res.Skips) == 0 {
			t.Errorf("%+v: %+v", tc, res)
		}
	}
}

func TestQQGroupThreadWithoutChannel(t *testing.T) {
	r := Request{Scene: scene.Scene{ThreadID: "qq:group:g"}, SelfID: "bot", OwnerIDs: []string{"owner"}}
	q := scene.OpenQuestion{ActorID: "owner", Text: "饭吃了吗？"}
	if score, _ := scoreQuestion(r, q); score >= 0.25 {
		t.Fatal(score)
	}
	q.AddresseeID = r.SelfID
	if score, _ := scoreQuestion(r, q); score != 1 {
		t.Fatal(score)
	}
}
