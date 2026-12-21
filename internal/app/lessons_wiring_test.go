package app

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/contextproviders"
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

// TestCrossChannelTier0AndSameChannelTier01WithRealAppToolCatalogs (P1-06):
// 使用真实 app/tools.go 装配生成的不同渠道/档位工具目录（Live Fast / QQ Group Fast / DM Strong），
// 验证 SectionToolSchemas 归属 Tier 1、跨渠道 Tier 0 字节 100% 一致，且同渠道/档位增删动态教训时 Tier 0+1 静态前缀字节 100% 一致。
func TestCrossChannelTier0AndSameChannelTier01WithRealAppToolCatalogs(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)

	backend := inmem.New()
	shadow := backend.Shadow()
	pack := persona.Pack{
		Meta:         persona.Meta{Name: "moyu-tier-check", Version: "1.0", Channels: []string{"live", "comment", "dm", "qq_private", "qq_group"}},
		Constitution: "- 严禁泄露用户私密信息。\n- 不得编造未发生的离线经历。\n",
		Soul:         "魔鱼静态核心灵魂",
		Rules:        "通用核心准则",
		Samples:      "通用风格样例",
		Contexts: map[string]string{
			"live":       "直播间口径：短句轻快",
			"comment":    "评论区口径：简洁友好",
			"dm":         "私信口径：温柔细致",
			"qq_private": "QQ私聊口径：自然陪伴",
			"qq_group":   "QQ群聊口径：轻松克制",
		},
	}
	shadow.SetLessonGovernance(cognition.LessonGovernanceOptions{Constitution: pack.Constitution})

	fakeModel := llm.NewFake(func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{Text: `{"action":"final","final":"好"}`}, nil
	})
	deps := toolDeps{
		Model: fakeModel,
		Stores: Stores{
			Events: backend.EventLog, Scenes: backend.Scenes, Self: backend.Self,
			Memory: backend.Memory, Actions: backend.Actions, Experiences: shadow,
		},
		SelfID: "fish-self",
		Now:    func() time.Time { return now },
	}
	fastLoop, strongLoop, err := buildTieredToolLoops(deps, fakeModel, "strong", "test")
	if err != nil {
		t.Fatalf("构造 Fast/Strong 工具目录失败: %v", err)
	}
	qqFastLoop, err := buildQQFastLoop(deps)
	if err != nil {
		t.Fatalf("构造 QQ Fast 工具目录失败: %v", err)
	}

	liveSchema := fastLoop.SchemaText()
	qqSchema := qqFastLoop.SchemaText()
	dmSchema := strongLoop.SchemaText()
	if liveSchema == qqSchema || qqSchema == dmSchema || liveSchema == dmSchema {
		t.Fatalf("预期三套真实装配工具目录彼此不同:\nlive=%q\nqq=%q\ndm=%q", liveSchema, qqSchema, dmSchema)
	}
	if corecontext.SectionTier(corecontext.SectionToolSchemas) != corecontext.PromptTier1Channel {
		t.Fatalf("SectionToolSchemas 应归入 Tier 1，实际: %s", corecontext.SectionTier(corecontext.SectionToolSchemas))
	}

	compiler, err := corecontext.NewCompiler(contextproviders.All(contextproviders.Deps{
		Temporal:       shadow,
		Lessons:        shadow,
		LessonIdentity: shadow,
		Persona:        pack,
		SelfID:         "fish-self",
		Self:           backend.Self,
		Memory:         backend.Memory,
		Now:            func() time.Time { return now },
	}), nil, 4000, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	liveSnap, err := compiler.Compile(ctx, corecontext.Request{
		ThreadID:    "live:room:77665",
		Scene:       scene.New(scene.Thread{ID: "live:room:77665", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now}),
		Audience:    event.Audience{Channel: event.ChannelLive, ThreadID: "live:room:77665", ActorID: "熬夜冠军阿哲"},
		ToolSchemas: liveSchema,
		Now:         now,
	})
	if err != nil {
		t.Fatal(err)
	}
	qqReq := corecontext.Request{
		ThreadID:    "qq:group:90101",
		Scene:       scene.New(scene.Thread{ID: "qq:group:90101", Kind: scene.KindRoom, Channel: event.ChannelQQ, CreatedAt: now}),
		Audience:    event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:group:90101", ActorID: "晚风吹过南岸"},
		ToolSchemas: qqSchema,
		Now:         now,
	}
	qqSnapBefore, err := compiler.Compile(ctx, qqReq)
	if err != nil {
		t.Fatal(err)
	}
	dmSnap, err := compiler.Compile(ctx, corecontext.Request{
		ThreadID:    "dm:fish:owner",
		Scene:       scene.New(scene.Thread{ID: "dm:fish:owner", Kind: scene.KindDM, Channel: event.ChannelDM, CreatedAt: now}),
		Audience:    event.Audience{Channel: event.ChannelDM, ThreadID: "dm:fish:owner", ActorID: "直播间掌柜", Private: true},
		ToolSchemas: dmSchema,
		Now:         now,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 跨渠道（live / qq_group / dm）Tier 0（截止于 "\n\n## 工具定义" 之前）必须字节 100% 一致
	t0Live, _, ok1 := strings.Cut(liveSnap.Rendered, "\n\n## 工具定义")
	t0QQ, _, ok2 := strings.Cut(qqSnapBefore.Rendered, "\n\n## 工具定义")
	t0DM, _, ok3 := strings.Cut(dmSnap.Rendered, "\n\n## 工具定义")
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("缺少 Tier 1 工具定义分界: ok=%v/%v/%v", ok1, ok2, ok3)
	}
	if !bytes.Equal([]byte(t0Live), []byte(t0QQ)) || !bytes.Equal([]byte(t0Live), []byte(t0DM)) {
		t.Fatalf("真实工具目录下跨渠道 Tier 0 静态前缀不一致!\nlive:\n%s\nqq:\n%s\ndm:\n%s", t0Live, t0QQ, t0DM)
	}

	// 2. 同渠道/档位（qq_group + qqFastLoop）增删动态教训时，Tier 0+1 静态前缀（截止于 "\n\n## 自我卡" 之前）必须字节 100% 一致
	ownerAcc := person.Account{Channel: event.ChannelDM, ExternalUserID: "直播间掌柜"}
	ownerID, err := shadow.ResolveOrCreate(ctx, ownerAcc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, person.Change{Account: ownerAcc, Version: ownerID.Version, Operator: person.OwnerID, Reason: "绑定主人", At: now}, person.OwnerID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.ProposeLesson(ctx, cognition.LessonProposal{
		RuleKey:          "qq.group_pace",
		SessionAudience:  person.Audience{Account: ownerAcc, PersonID: person.OwnerID, ThreadID: "dm:fish:owner", IsPrivate: true, AllowPrivateChannel: true},
		RequestedScope:   event.ScopeRoom,
		RequestedChannel: event.ChannelQQ,
		RequestedThread:  "qq:group:90101",
		SourceKind:       cognition.LessonSourceOwnerCorrection,
		Title:            "夜宵群节奏克制",
		AppliesWhen:      "群友刷夜宵菜单时",
		DoesNotApplyWhen: "群友直接点名询问推荐时",
		Guidance:         "简短接一两句不过度插话",
		Now:              now,
	}); err != nil {
		t.Fatal(err)
	}

	qqSnapAfter, err := compiler.Compile(ctx, qqReq)
	if err != nil {
		t.Fatal(err)
	}
	t01Before, _, okB := strings.Cut(qqSnapBefore.Rendered, "\n\n## 自我卡")
	t01After, tailAfter, okA := strings.Cut(qqSnapAfter.Rendered, "\n\n## 自我卡")
	if !okB || !okA {
		t.Fatalf("缺少 Tier 2 动态分界: ok=%v/%v", okB, okA)
	}
	if !bytes.Equal([]byte(t01Before), []byte(t01After)) {
		t.Fatalf("同渠道/档位新增动态教训后 Tier 0+1 静态前缀发生偏移!")
	}
	if !strings.Contains(tailAfter, corecontext.ProceduralLessonsOpenTag) || !strings.Contains(tailAfter, "夜宵群节奏克制") {
		t.Fatalf("动态教训未落在 Tier 2 动态尾部: %s", tailAfter)
	}
}
