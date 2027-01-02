package contextproviders

import (
	"RaiseMyFish/internal/adapters/inmem"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
	"strings"
	"testing"
	"time"
)

func TestFreezePrompt(t *testing.T) {
	b := inmem.New()
	compiler, err := cc.NewCompiler(All(Deps{Self: b.Self, SelfID: "bot", Persona: persona.Pack{Soul: "核心"}, GrowthPrompt: &fakeGrowthPromptSource{}}), nil, 12000, nil)
	if err != nil {
		t.Fatal(err)
	}
	const thread = "qq:group:g"
	now := time.Now()
	for _, n := range []int{199, 200, 201, 612, 30000} {
		body := strings.Repeat("甲", n-1) + "尾"
		r := cc.Request{Now: now, ThreadID: thread, SelfID: "bot", Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: thread, ActorID: "a"}, Scene: scene.Scene{ThreadID: thread, Channel: event.ChannelQQ}, Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q", ActorID: "a", Text: body}}}}
		for _, v := range []event.Ref{
			{ID: "q", Text: body, ActorID: "a", Kind: event.KindMessage, ThreadID: thread},
			{ID: "s", ActorID: "bot", Text: "卡片摘要", Kind: event.KindActionSent, ThreadID: thread},
			{ID: "x", ActorID: "bot", Text: "隔群摘要", Kind: event.KindActionSent, ThreadID: "other"},
			{ID: "z", ActorID: "bot", Text: "未确认摘要", Kind: "action_unknown", ThreadID: thread},
			{ID: "j", ActorID: "2", Text: "加入了群聊", Kind: event.KindMemberJoin, ThreadID: thread},
			{ID: "l", ActorID: "3", Text: "离开了群聊", Kind: event.KindPresence, ThreadID: thread},
			{ID: "k", ActorID: "4", Text: "加入了群聊", Kind: event.KindMemberJoin, ThreadID: "other"},
		} {
			v.At = now
			v.Channel = event.ChannelQQ
			v.Scope = event.ScopeRoom
			r.Scene.Recent = append(r.Scene.Recent, scene.RecentEvent{Ref: v, Tags: []string{"qq_notice"}})
		}
		snap, err := compiler.Compile(t.Context(), r)
		if n > 12000 {
			if err == nil {
				t.Error("未报告超限")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		msgs, _ := snap.PromptPlan.BuildMessages("", "")
		var all string
		for _, m := range msgs {
			all += m.Content
		}
		if strings.Count(all, body) != 1 {
			t.Error(n, "触发正文丢失或重复")
		}
		if !strings.Contains(all, "卡片摘要") || strings.Contains(all, "隔群摘要") || strings.Contains(all, "未确认摘要") {
			t.Error("历史隔离")
		}
		if strings.Count(all, "加入了群聊") != 1 || strings.Count(all, "离开了群聊") != 1 {
			t.Error("通知缺失或越界")
		}
	}
}
