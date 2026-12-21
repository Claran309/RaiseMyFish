package contextproviders

import (
	"bytes"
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

func TestLessonProviderTierSeparationAndAudienceIsolation(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	shadow := inmem.NewShadowStore()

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
		RuleKey:         "study.encourage",
		SessionAudience: azhePrivAud,
		SourceKind:      c.LessonSourceSoftFeedback,
		Title:           "考研复试别给太大压力",
		AppliesWhen:     "阿哲私聊聊到复试焦虑时",
		Guidance:        "先安抚情绪再陪他拆解复习节奏",
		EvidenceRefs:    []c.LessonEvidenceRef{{SessionID: "sess-1", EventID: "ev-1"}},
		Now:             now,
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
		Contexts:     map[string]string{"live": "直播间口径", "qq_private": "QQ私聊口径"},
	}

	var providers []corecontext.Provider
	for _, prov := range All(Deps{
		Persona:        pack,
		ChannelRules:   "直播弹幕不超过 40 字",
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
	liveReq := corecontext.Request{
		ThreadID:    liveScene.ThreadID,
		Scene:       liveScene,
		Audience:    event.Audience{Channel: event.ChannelLive, ThreadID: liveScene.ThreadID, ActorID: "路过吃瓜小陈"},
		ToolSchemas: "- recall_experiences: 检索可见经历",
		Now:         now.Add(5 * time.Minute),
	}

	// 1. 公开直播间此时无公开教训，且绝不能泄露阿哲的 user_private 教训
	snapBefore, err := compiler.Compile(ctx, liveReq)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(snapBefore.Rendered, "考研复试") {
		t.Fatalf("公开直播间泄露了 user_private 经验: %s", snapBefore.Rendered)
	}
	prefixBefore, _, ok := strings.Cut(snapBefore.Rendered, "\n\n## 当前场景")
	if !ok {
		t.Fatalf("缺少场景分界: %s", snapBefore.Rendered)
	}

	// 2. 主人新增一条公开直播间教训后，再次编译：Tier 0/1 静态前缀必须字节级完全不变，且新教训落在 Tier 2 动态尾部
	if _, err := shadow.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:         "live.food",
		SessionAudience: ownerAud,
		RequestedScope:  event.ScopePublic,
		SourceKind:      c.LessonSourceOwnerCorrection,
		Title:           "深夜夜宵互动节奏",
		AppliesWhen:     "观众讨论深夜吃什么时",
		Guidance:        "挑一种具体小吃轻松接话",
		Now:             now.Add(6 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	snapAfter, err := compiler.Compile(ctx, liveReq)
	if err != nil {
		t.Fatal(err)
	}
	prefixAfter, tailAfter, ok := strings.Cut(snapAfter.Rendered, "\n\n## 当前场景")
	if !ok {
		t.Fatalf("缺少场景分界: %s", snapAfter.Rendered)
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
}
