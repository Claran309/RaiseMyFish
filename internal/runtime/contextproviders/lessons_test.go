package contextproviders

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
)

type captureLessonRetriever struct {
	lastQuery c.LessonQuery
	res       c.LessonRetrievalResult
}

func (r *captureLessonRetriever) RetrieveLessons(_ context.Context, _ person.Audience, q c.LessonQuery) (c.LessonRetrievalResult, error) {
	r.lastQuery = q
	return r.res, nil
}

func TestLessonProviderTierSeparationCrossChannelAndEmbedder(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	shadow := inmem.NewShadowStore()
	shadow.SetLessonGovernance(c.LessonGovernanceOptions{
		Constitution: "- 严禁泄露用户私密信息。\n- 不得编造离线经历。\n",
	})

	ownerAcc := person.Account{Channel: event.ChannelDM, ExternalUserID: "直播间掌柜"}
	ownerID, err := shadow.ResolveOrCreate(ctx, ownerAcc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, person.Change{Account: ownerAcc, Version: ownerID.Version, Operator: person.OwnerID, Reason: "绑定主人", At: now}, person.OwnerID, true); err != nil {
		t.Fatal(err)
	}
	azheAcc := person.Account{Channel: event.ChannelQQ, ExternalUserID: "熬夜冠军阿哲"}
	azheID, err := shadow.ResolveOrCreate(ctx, azheAcc)
	if err != nil {
		t.Fatal(err)
	}
	azheID, err = shadow.Bind(ctx, person.Change{Account: azheAcc, Version: azheID.Version, Operator: person.OwnerID, Reason: "开启私聊授权", At: now}, azheID.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}

	ownerAud := person.Audience{Account: ownerAcc, PersonID: person.OwnerID, ThreadID: "dm:fish:owner", IsPrivate: true, AllowPrivateChannel: true}
	azhePrivAud := person.Audience{Account: azheAcc, PersonID: azheID.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}

	// 写入 1 条私密经验（仅阿哲私聊可见）
	privProp, err := shadow.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "study.encourage",
		SessionAudience:  azhePrivAud,
		SourceKind:       c.LessonSourceSoftFeedback,
		Title:            "考研复试别给太大压力",
		AppliesWhen:      "阿哲私聊聊到复试焦虑时",
		DoesNotApplyWhen: "阿哲明确要求高压模拟面试追问时",
		Guidance:         "先安抚情绪再陪他拆解复习节奏",
		EvidenceRefs:     []c.LessonEvidenceRef{{SessionID: "sess-1", EventID: "ev-1"}},
		Now:              now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.CorroborateCandidate(ctx, privProp.Lesson.ID, c.LessonEvidenceRef{SessionID: "sess-2", EventID: "ev-2"}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.PromoteCandidate(ctx, c.PromoteLessonInput{
		LessonID: privProp.Lesson.ID,
		Anchor:   c.AnchorValidation{Cases: []c.AnchorCase{{CaseID: "a1", BaselineScore: 0.4, InjectedScore: 0.8}}},
		Now:      now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	pack := persona.Pack{
		Constitution: "严禁泄露用户私密信息。",
		Soul:         "魔鱼灵魂设定",
		Rules:        "通用表达规则",
		Samples:      "示例对话",
		Contexts:     map[string]string{"live": "直播间口径：简短欢快", "dm": "私信口径：温和细致"},
	}

	var providers []corecontext.Provider
	for _, prov := range All(Deps{
		Persona:        pack,
		ChannelRules:   "房间固定规则：不刷屏",
		Lessons:        shadow,
		LessonIdentity: shadow,
		Now:            func() time.Time { return now },
	}) {
		switch prov.Section() {
		case corecontext.SectionSafety, corecontext.SectionConstitution, corecontext.SectionPersona,
			corecontext.SectionToolSchemas, corecontext.SectionChannelRules, corecontext.SectionScene,
			corecontext.SectionPolicy, corecontext.SectionProceduralLessons:
			providers = append(providers, prov)
		}
	}
	compiler, err := corecontext.NewCompiler(providers, nil, 3000, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	liveScene := scene.New(scene.Thread{ID: "live:room:77665", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	dmScene := scene.New(scene.Thread{ID: "dm:fish:guest", Kind: scene.KindDM, Channel: event.ChannelDM, CreatedAt: now})
	liveReq := corecontext.Request{
		ThreadID:    liveScene.ThreadID,
		Scene:       liveScene,
		Audience:    event.Audience{Channel: event.ChannelLive, ThreadID: liveScene.ThreadID, ActorID: "路过吃瓜小陈"},
		ToolSchemas: "- live_status: 查看直播间状态",
		Now:         now.Add(5 * time.Minute),
	}
	dmReq := corecontext.Request{
		ThreadID:    dmScene.ThreadID,
		Scene:       dmScene,
		Audience:    event.Audience{Channel: event.ChannelDM, ThreadID: dmScene.ThreadID, ActorID: "晚风吹过南岸", Private: true},
		ToolSchemas: "- recall_experiences: 检索可见经历\n- search_commitments: 查询承诺",
		Now:         now.Add(5 * time.Minute),
	}

	// P1-06: 跨渠道（live vs dm，即使工具目录与渠道口径均不同）Tier 0（截止于 "## 工具定义" 之前）必须字节级 100% 一致
	snapLiveBefore, err := compiler.Compile(ctx, liveReq)
	if err != nil {
		t.Fatal(err)
	}
	snapDM, err := compiler.Compile(ctx, dmReq)
	if err != nil {
		t.Fatal(err)
	}
	tier0Live, tier1And2Live, okLive := strings.Cut(snapLiveBefore.Rendered, "\n\n## 工具定义")
	tier0DM, tier1And2DM, okDM := strings.Cut(snapDM.Rendered, "\n\n## 工具定义")
	if !okLive || !okDM {
		t.Fatalf("缺少 Tier 1 工具定义分界: live=%q dm=%q", snapLiveBefore.Rendered, snapDM.Rendered)
	}
	if !bytes.Equal([]byte(tier0Live), []byte(tier0DM)) {
		t.Fatalf("跨渠道 Tier 0 静态前缀必须字节级完全一致!\nlive:\n%s\ndm:\n%s", tier0Live, tier0DM)
	}
	if !strings.Contains(tier1And2Live, "直播间口径") || !strings.Contains(tier1And2DM, "私信口径") {
		t.Fatalf("渠道口径应归属 Tier 1: live=%q dm=%q", tier1And2Live, tier1And2DM)
	}

	// 公开直播间此时无公开教训，且绝不能泄露阿哲的 user_private 教训
	if strings.Contains(snapLiveBefore.Rendered, "考研复试") {
		t.Fatalf("公开直播间泄露了 user_private 经验: %s", snapLiveBefore.Rendered)
	}
	prefixBefore, _, ok := strings.Cut(snapLiveBefore.Rendered, "\n\n## 当前场景")
	if !ok {
		t.Fatalf("缺少场景分界: %s", snapLiveBefore.Rendered)
	}

	// 主人新增公开教训后再次编译：同渠道 Tier 0+1 静态前缀必须字节级完全不变，新教训落在 Tier 2 动态尾部
	if _, err := shadow.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "live.food",
		SessionAudience:  ownerAud,
		RequestedScope:   event.ScopePublic,
		SourceKind:       c.LessonSourceOwnerCorrection,
		Title:            "深夜夜宵互动节奏",
		AppliesWhen:      "观众讨论深夜吃什么时",
		DoesNotApplyWhen: "观众明确说正在控制饮食不聊食物时",
		Guidance:         "挑一种具体小吃轻松接话",
		Now:              now.Add(6 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	snapLiveAfter, err := compiler.Compile(ctx, liveReq)
	if err != nil {
		t.Fatal(err)
	}
	prefixAfter, tailAfter, ok := strings.Cut(snapLiveAfter.Rendered, "\n\n## 当前场景")
	if !ok {
		t.Fatalf("缺少场景分界: %s", snapLiveAfter.Rendered)
	}
	if !bytes.Equal([]byte(prefixBefore), []byte(prefixAfter)) {
		t.Fatalf("新增动态教训后 Tier 0/1 静态前缀发生变化!\nbefore:\n%s\nafter:\n%s", prefixBefore, prefixAfter)
	}
	if !strings.Contains(tailAfter, corecontext.ProceduralLessonsOpenTag) ||
		!strings.Contains(tailAfter, corecontext.ProceduralLessonsDisclaimer) ||
		!strings.Contains(tailAfter, "深夜夜宵互动节奏") {
		t.Fatalf("动态教训未按规范注入 Tier 2 动态尾部: %s", tailAfter)
	}
	if strings.Contains(tailAfter, "考研复试") {
		t.Fatalf("公开直播间仍不得看到私密经验: %s", tailAfter)
	}

	// P1-06: 验证 lessonProvider 接入 Embedder（成功时传归一化 1024 维向量，失败时优雅降级文本检索）
	vec1024 := make([]float32, 1024)
	vec1024[7] = 2.5
	embed := &scriptedEmbedder{vector: vec1024}
	capRet := &captureLessonRetriever{}
	lp := lessonProvider{dep: Deps{Lessons: capRet, Embedder: embed, Now: func() time.Time { return now }}}
	reqWithTrigger := liveReq
	reqWithTrigger.Opportunity = &corecontext.Opportunity{
		Triggers: []corecontext.Trigger{{EventID: "t1", Text: "深夜吃生煎包"}},
	}
	if _, err := lp.Provide(ctx, reqWithTrigger); err != nil {
		t.Fatalf("lessonProvider 接入 Embedder 失败: %v", err)
	}
	if len(capRet.lastQuery.Embedding) != 1024 || capRet.lastQuery.QueryText != "深夜吃生煎包" {
		t.Fatalf("lessonProvider 未传递归一化 1024 维查询向量: dim=%d query=%q", len(capRet.lastQuery.Embedding), capRet.lastQuery.QueryText)
	}

	embed.err = errors.New("向量服务短暂不可用")
	if _, err := lp.Provide(ctx, reqWithTrigger); err != nil {
		t.Fatalf("Embedder 失败不应导致 lessonProvider 失败: %v", err)
	}
	if len(capRet.lastQuery.Embedding) != 0 || capRet.lastQuery.QueryText != "深夜吃生煎包" {
		t.Fatalf("Embedder 失败应优雅降级为纯文本检索: dim=%d query=%q", len(capRet.lastQuery.Embedding), capRet.lastQuery.QueryText)
	}
}

func TestS4AQQFence(t *testing.T) {
	d, err := (channelRulesProvider{}).Provide(t.Context(), corecontext.Request{Audience: event.Audience{Channel: event.ChannelQQ}})
	if err != nil || !strings.Contains(d.Text, "禁止使用 ```") || !strings.Contains(d.Text, "纯文本缩进") {
		t.Fatal(d.Text, err)
	}
}
