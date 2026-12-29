package contextproviders

import (
	"strings"
	"testing"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/viewer"
)

func TestQQRulesFrozen(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		provider := channelRulesProvider{dep: Deps{QQNativeVision: enabled}}
		r := context.Request{Audience: event.Audience{Channel: event.ChannelQQ}}
		a, err := provider.Provide(t.Context(), r)
		r.SnapshotID = "another-turn"
		b, err2 := provider.Provide(t.Context(), r)
		if err != nil || err2 != nil || a.Section != context.SectionChannelRules || a.Text != b.Text ||
			strings.Contains(a.Text, "输入能力：文本及本轮用户附带的图片；未附图片或图片无法查看时不要编造画面。") != enabled ||
			strings.Contains(a.Text, "QQ 通道当前仅支持文本、不支持查看图片。") == enabled {
			t.Errorf("QQ 视觉 %v 规则错误或跨轮变化 %q", enabled, a.Text)
		}
	}
}

func TestA2Providers(t *testing.T) {
	samples := strings.Repeat("示例文本", 1800)
	d, _ := (personaProvider{pack: persona.Pack{Soul: "核心", Samples: samples}}).Provide(t.Context(), context.Request{})
	if d.Truncated || !strings.HasSuffix(d.Text, samples) {
		t.Error("样例截断")
	}
	r := context.Request{ThreadID: "qq:x:private:a", Audience: event.Audience{Private: true, ActorID: "a", Channel: event.ChannelQQ, ThreadID: "qq:x:private:a"}, Scene: scene.Scene{Channel: event.ChannelQQ}, Opportunity: &context.Opportunity{Reason: "why", Triggers: []context.Trigger{{Text: "你好"}}}}
	d, _ = (triggerProvider{}).Provide(t.Context(), r)
	if !strings.Contains(d.Text, "why") {
		t.Error("缺触发原因")
	}
	d, _ = (channelRulesProvider{}).Provide(t.Context(), r)
	if !strings.Contains(d.Text, "跨线程") || !strings.Contains(d.Text, "不支持查看图片") {
		t.Error("缺少可见边界")
	}
	for _, id := range []string{r.ThreadID, "other"} {
		r.Scene.Recent = append(r.Scene.Recent, scene.RecentEvent{Ref: event.Ref{ThreadID: id, ActorID: "a", Scope: event.ScopeUserPrivate, Text: id}})
	}
	d, _ = (recentProvider{}).Provide(t.Context(), r)
	if strings.Contains(d.Text, "other") || !strings.Contains(d.Text, r.ThreadID) {
		t.Error(d.Text)
	}
}

func TestA2PrivateWindow(t *testing.T) {
	for _, ch := range []event.Channel{event.ChannelDM, event.ChannelQQ} {
		backend := inmem.New()
		thread := "dm:x:a"
		if ch == event.ChannelQQ {
			thread = "qq:x:private:a"
		}
		r := context.Request{ThreadID: thread, Audience: event.Audience{Channel: ch, ThreadID: thread, ActorID: "a", Private: true}, SelfID: "self", Scene: scene.Scene{ThreadID: thread, Channel: ch, Kind: scene.KindDM}}
		for _, ref := range []event.Ref{
			{ThreadID: thread, ActorID: "a", Text: "上文"},
			{ThreadID: thread, ActorID: "other", Text: "旁人"},
			{ThreadID: "other", ActorID: "a", Text: "别处"},
			{ThreadID: thread, ActorID: "self", AddresseeID: "a", Text: "回应", Kind: event.KindActionSent},
		} {
			ref.Scope = event.ScopeUserPrivate
			r.Scene.Recent = append(r.Scene.Recent, scene.RecentEvent{Ref: ref})
		}
		if err := backend.Viewer.UpsertProfile(t.Context(), viewer.Profile{OwnerID: "a", Scope: event.ScopeUserPrivate, ThreadID: thread, Summary: "长期档案"}); err != nil {
			t.Fatal(err)
		}
		compiler, err := context.NewCompiler(All(Deps{Self: backend.Self, SelfID: "self", Profiles: backend.Viewer, Persona: persona.Pack{Soul: "核心"}, GrowthPrompt: &fakeGrowthPromptSource{}}), nil, 12000, nil)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := compiler.Compile(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.RecentTurns) != 2 || len(snap.PromptPlan.Zone3History) != 2 || strings.Contains(snap.Rendered, "长期档案") {
			t.Fatalf("%s 滑窗或授权错误 %+v", ch, snap.RecentTurns)
		}
	}
}
func TestA2QQNames(t *testing.T) {
	backend := inmem.New()
	p := participantProvider{dep: Deps{Self: backend.Self}}
	r := context.Request{ThreadID: "group", Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "group", ActorID: "a"}, Scene: scene.Scene{Participants: []scene.Participant{{ID: "a", Name: "同名"}, {ID: "b", Name: "同名"}}}}
	d, err := p.Provide(t.Context(), r)
	if err != nil || len(d.Payload.([]context.ParticipantCard)) != 1 {
		t.Fatal(d, err)
	}
}
