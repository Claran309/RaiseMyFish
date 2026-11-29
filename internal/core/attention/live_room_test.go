package attention

import (
	"slices"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/scene"
)

func TestLiveRoomEvidence(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	sc := scene.New(scene.Thread{ID: "live:1", Channel: event.ChannelLive, CreatedAt: now.Add(-time.Second)})
	for _, msg := range []event.Event{
		{ID: "a-1", ActorID: "a", Text: "猫耳帽好像要掉了"},
		{ID: "b-1", ActorID: "b", Text: "这顶猫耳帽真可爱"},
	} {
		hints := event.ClassifyMessage(msg.Text, "fish", "鱼", false)
		msg.ThreadID, msg.Channel, msg.Scope, msg.Kind = sc.ThreadID, event.ChannelLive, event.ScopePublic, event.KindMessage
		msg.OccurredAt, msg.Salience, msg.Tags = now.Add(-time.Second), hints.Salience, hints.Tags
		sc = scene.Apply(sc, msg, "fish")
	}
	obs := perception.Observation{
		ID: "vision", ThreadID: sc.ThreadID, End: now.Add(-2 * time.Second), Summary: "桌上滚过一顶猫耳帽",
		Scope: event.ScopeRoom, Modality: perception.ModalityVideo,
	}
	req := Request{Scene: sc, SelfID: "fish", Now: now, Visuals: []perception.Observation{obs}}
	if off := Evaluate(req); len(off.Opportunities) != 0 {
		t.Fatalf("直播主动接话默认应关闭，未开启时不得生成房间机会：%+v", off)
	}
	req.LiveRoomProactive = true
	req.LiveDirectOnly = true // 验证独立开关在仅点名模式下仍可单独启用房间主动接话
	result := Evaluate(req)
	if len(result.Opportunities) != 1 {
		t.Fatalf("同房间同题证据应生成机会：%+v", result)
	}
	op := result.Opportunities[0]
	if op.Kind != KindLiveRoom || op.ObservationID != obs.ID || op.Topic != "猫耳帽" || op.AddresseeID != "" ||
		!slices.Equal(op.EventIDs, []string{"a-1", "b-1"}) {
		t.Fatalf("房间机会绑定不符：%+v", op)
	}
	req.Now = now.Add(time.Second)
	second := Evaluate(req)
	if len(second.Opportunities) != 1 || second.Opportunities[0].ID != op.ID {
		t.Fatal("同一组证据的幂等标识不得随 tick 改变")
	}
	for _, tc := range []struct {
		name   string
		change func(*Request)
	}{
		{"开关关闭", func(r *Request) { r.LiveRoomProactive = false }},
		{"同话题已接过", func(r *Request) { r.RecentRoomTopics = map[string]struct{}{"猫耳帽": {}} }},
		{"同画面观察已接过", func(r *Request) { r.RecentRoomObservations = map[string]struct{}{obs.ID: {}} }},
		{"过期视觉", func(r *Request) { r.Visuals[0].End = now.Add(-LiveEvidenceWindow - time.Second) }},
		{"跨房间视觉", func(r *Request) { r.Visuals[0].ThreadID = "live:2" }},
		{"跨房间弹幕", func(r *Request) { r.Scene.Recent[1].ThreadID = "live:2" }},
		{"单人重复", func(r *Request) { r.Scene.Recent[1].ActorID = "a" }},
		{"私密观察", func(r *Request) { r.Visuals[0].Scope = event.ScopeUserPrivate }},
		{"音频", func(r *Request) { r.Visuals[0].Modality = perception.ModalityAudio }},
		{"无共同证据", func(r *Request) { r.Scene.Recent[1].Text = "这顶绿色帽子真可爱" }},
		{"已收口的原始证据", func(r *Request) { r.ExistingEventIDs = map[string]struct{}{"a-1": {}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			negative := req
			negative.Scene = scene.Clone(sc)
			negative.Visuals = []perception.Observation{obs}
			tc.change(&negative)
			if out := Evaluate(negative); len(out.Opportunities) != 0 {
				t.Fatalf("越界或不足的证据不应生成机会：%+v", out)
			}
		})
	}
}

func TestLiveOpportunityExpiryKinds(t *testing.T) {
	deadline := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC)
	for _, kind := range []OpportunityKind{KindLiveRoom, KindLiveJoke, KindDirect, ""} {
		op := Opportunity{Channel: event.ChannelLive, Kind: kind, Deadline: deadline}
		if op.ExpiredAt(deadline.Add(-time.Nanosecond)) ||
			op.ExpiredAt(deadline) != (kind == KindLiveRoom || kind == KindLiveJoke) {
			t.Fatalf("机会类型 %q 的截止判定错误", kind)
		}
	}
}

func TestDirectOpportunitySurvivesMentionWindow(t *testing.T) {
	now := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC)
	sc := scene.New(scene.Thread{ID: "live:fallback", Channel: event.ChannelLive})
	for _, msg := range []event.Event{
		{ID: "a-ordinary", ActorID: "a", Text: "接个梗", Salience: 1},
		{ID: "b-direct", ActorID: "a", AddresseeID: "fish", Text: "@鱼 给个信号", Salience: 1},
	} {
		msg.ThreadID, msg.OccurredAt, msg.Channel, msg.Kind = sc.ThreadID, now, event.ChannelLive, event.KindMessage
		sc = scene.Apply(sc, msg, "fish")
	}
	// 模拟近期原文仍在，但点名队列已截断的场景。
	sc.Mentions = nil
	result := Evaluate(Request{Scene: sc, SelfID: "fish", Now: now})
	if len(result.Opportunities) != 1 {
		t.Fatalf("原文兜底应生成合并机会：%+v", result)
	}
	op := result.Opportunities[0]
	if op.Kind != KindDirect || op.AddresseeID != "a" || op.ExpiredAt(op.Deadline.Add(time.Second)) ||
		!slices.Equal(op.EventIDs, []string{"a-ordinary", "b-direct"}) {
		t.Fatalf("合并时不得丢掉旧点名的直接类型：%+v", op)
	}
}
