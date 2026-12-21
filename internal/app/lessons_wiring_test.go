package app

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/reasoner"
)

// TestDemoAppWiresProceduralLessonsRetrieval 验证 app 装配已将 ShadowStore 接入上下文编译与 Reasoner 完整链路，
// 且动态教训严格落在 Tier 2 动态尾部、不改变 Tier 0/1 静态前缀。
func TestDemoAppWiresProceduralLessonsRetrieval(t *testing.T) {
	ctx := t.Context()
	clock := newMutableClock(time.Date(2026, 12, 21, 19, 0, 0, 0, time.UTC))
	now := clock.Now()

	pack := persona.Pack{
		Meta:         persona.Meta{Name: "moyu-demo", Version: "1.0", Channels: []string{"live", "comment", "dm", "qq_private", "qq_group"}},
		Constitution: "- 严禁泄露用户私密信息。\n- 不得编造未发生的离线经历。\n",
		Soul:         "魔鱼测试人格核心",
		Rules:        "通用对话规则",
		Samples:      "示例对话",
		Contexts: map[string]string{
			"live":       "直播间口径",
			"comment":    "评论区口径",
			"dm":         "私信口径",
			"qq_private": "QQ私聊口径",
			"qq_group":   "QQ群聊口径",
		},
	}

	var prompts []string
	demo, err := NewDemo(ctx, DemoOptions{
		Persona:  pack,
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		Sender:   dryrun.New(),
		Now:      clock.Now,
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			prompts = append(prompts, req.User)
			return reasoner.Response{Text: "今晚来份生煎包！"}, nil
		},
	})
	if err != nil {
		t.Fatalf("构造 Demo 应用失败: %v", err)
	}
	defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()

	lessonStore, ok := demo.Stores.Experiences.(cognition.LessonStore)
	if !ok {
		t.Fatalf("demo.Stores.Experiences 未实现 cognition.LessonStore")
	}
	personStore, ok := demo.Stores.Experiences.(person.Store)
	if !ok {
		t.Fatalf("demo.Stores.Experiences 未实现 person.Store")
	}

	// 第 1 轮：无活跃经验，验证未渲染程序性经验块并记录 Tier 0/1 静态前缀基线
	ingest(t, ctx, demo, event.Event{
		ID: "evt-lesson-1", ThreadID: "live:room:77665", Channel: event.ChannelLive,
		ActorID: "熬夜冠军阿哲", ActorName: "熬夜冠军阿哲", AddresseeID: "fish-self",
		Kind: event.KindMessage, Text: "魔鱼今晚夜宵吃点啥", Salience: 1, OccurredAt: now,
	})
	if err := demo.Room.Wait(ctx, "live:room:77665"); err != nil {
		t.Fatal(err)
	}
	if _, err := demo.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(prompts) == 0 {
		t.Fatalf("第 1 轮未触发模型调用")
	}
	firstPrompt := prompts[len(prompts)-1]
	if strings.Contains(firstPrompt, corecontext.ProceduralLessonsOpenTag) {
		t.Fatalf("无活跃经验时不应渲染程序性经验块: %s", firstPrompt)
	}
	prefixBefore, _, ok := strings.Cut(firstPrompt, "\n\n## 自我卡")
	if !ok {
		t.Fatalf("第 1 轮缺少 Tier 2 动态起点分界（自我卡）: %s", firstPrompt)
	}

	// 绑定主人并写入一条公开活跃经验（自动使用 NewDemo 装配注入的只读 L0 宪法）
	ownerAcc := person.Account{Channel: event.ChannelDM, ExternalUserID: "直播间掌柜"}
	ownerID, err := personStore.ResolveOrCreate(ctx, ownerAcc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := personStore.Bind(ctx, person.Change{Account: ownerAcc, Version: ownerID.Version, Operator: person.OwnerID, Reason: "绑定主人", At: now}, person.OwnerID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := lessonStore.ProposeLesson(ctx, cognition.LessonProposal{
		RuleKey:          "live.midnight_snack",
		SessionAudience:  person.Audience{Account: ownerAcc, PersonID: person.OwnerID, ThreadID: "dm:fish:owner", IsPrivate: true, AllowPrivateChannel: true},
		RequestedScope:   event.ScopePublic,
		SourceKind:       cognition.LessonSourceOwnerCorrection,
		Title:            "深夜夜宵轻松接梗",
		AppliesWhen:      "观众深夜聊夜宵吃什么时",
		DoesNotApplyWhen: "观众明确表示正在忌口不想听食物时",
		Guidance:         "挑一个接地气的小吃顺着聊",
		Now:              now,
	}); err != nil {
		t.Fatalf("写入公开活跃经验失败: %v", err)
	}

	// 第 2 轮：推进时间触发新消息，验证程序性经验经装配路径注入 Tier 2 动态尾部且 Tier 0/1 静态前缀逐字节不变
	clock.Advance(30 * time.Second)
	ingest(t, ctx, demo, event.Event{
		ID: "evt-lesson-2", ThreadID: "live:room:77665", Channel: event.ChannelLive,
		ActorID: "晚风吹过南岸", ActorName: "晚风吹过南岸", AddresseeID: "fish-self",
		Kind: event.KindMessage, Text: "魔鱼夜宵推荐个好吃的", Salience: 1, OccurredAt: clock.Now(),
	})
	if err := demo.Room.Wait(ctx, "live:room:77665"); err != nil {
		t.Fatal(err)
	}
	if _, err := demo.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	secondPrompt := prompts[len(prompts)-1]
	prefixAfter, tailAfter, ok := strings.Cut(secondPrompt, "\n\n## 自我卡")
	if !ok {
		t.Fatalf("第 2 轮缺少 Tier 2 动态起点分界（自我卡）: %s", secondPrompt)
	}
	if !bytes.Equal([]byte(prefixBefore), []byte(prefixAfter)) {
		t.Fatalf("装配路径下新增经验破坏了 Tier 0/1 静态前缀")
	}
	if !strings.Contains(tailAfter, corecontext.ProceduralLessonsOpenTag) ||
		!strings.Contains(tailAfter, corecontext.ProceduralLessonsDisclaimer) ||
		!strings.Contains(tailAfter, "深夜夜宵轻松接梗") {
		t.Fatalf("装配路径未将活跃程序性经验检索并注入 Tier 2 尾部: %s", tailAfter)
	}
}
