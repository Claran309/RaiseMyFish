package app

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
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/contextproviders"
)

const m3TestConstitution = "- 严禁泄露用户私密信息。\n- 不得编造未发生的离线经历。\n"

func m3TestPersonaPack() persona.Pack {
	return persona.Pack{
		Meta:         persona.Meta{Name: "moyu-m3-eval", Version: "1.0", Channels: []string{"live", "comment", "dm", "qq_private", "qq_group"}},
		Constitution: m3TestConstitution,
		Soul:         "你是一条温柔又俏皮的陪伴小鱼。",
		Rules:        "事实高于人格；私密不外泄；公共场域克制不刷屏。",
		Samples:      "嗯，我在。",
		Contexts: map[string]string{
			"live":       "直播间口径：短句轻快。",
			"comment":    "评论区口径：简洁友好。",
			"dm":         "私信口径：温柔细致。",
			"qq_private": "QQ私聊口径：自然陪伴。",
			"qq_group":   "QQ群聊口径：轻松克制。",
		},
	}
}

func bindVerifiedPrivate(t *testing.T, ctx context.Context, s v4M3OfflineStore, acc p.Account, targetPersonID string, now time.Time) p.ChannelIdentity {
	t.Helper()
	idn, err := s.ResolveOrCreate(ctx, acc)
	shadowCheck(t, err)
	if targetPersonID == "" {
		targetPersonID = idn.PersonID
	}
	if idn.PersonID == targetPersonID && idn.AllowPrivateChannel {
		return idn
	}
	bound, err := s.Bind(ctx, p.Change{
		Account: acc, Version: idn.Version, Operator: p.OwnerID, Reason: "测试授权绑定", At: now,
	}, targetPersonID, true)
	shadowCheck(t, err)
	return bound
}

// 维度 3：教训有效迁移。
// 验证成对历史纠正（主人认证直入 + 软反馈两阶段跨会话+Anchor晋升）在相似新场景稳定召回并注入 Tier 2 动态尾部，
// 错误复发率从 100% 降至 0%，同时 Tier 0/1 静态前缀字节级 100% 不变。
func runM3Dim3LessonEffectiveTransfer(t *testing.T, s v4M3OfflineStore) {
	ctx := t.Context()
	now := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
	pack := m3TestPersonaPack()
	s.SetLessonGovernance(c.LessonGovernanceOptions{Constitution: pack.Constitution})

	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "直播间掌柜"}
	bindVerifiedPrivate(t, ctx, s, ownerAcc, p.OwnerID, now)
	ownerAud := p.Audience{Account: ownerAcc, PersonID: p.OwnerID, ThreadID: "dm:fish:掌柜", IsPrivate: true, AllowPrivateChannel: true}

	backend := inmem.New()
	compiler, err := corecontext.NewCompiler(contextproviders.All(contextproviders.Deps{
		Temporal:       s,
		Lessons:        s,
		LessonIdentity: s,
		Persona:        pack,
		SelfID:         "fish-self",
		Self:           backend.Self,
		Memory:         backend.Memory,
		Now:            func() time.Time { return now },
	}), nil, 4000, func() time.Time { return now })
	shadowCheck(t, err)

	req := corecontext.Request{
		ThreadID: "live:room:星河夜航",
		Scene:    scene.New(scene.Thread{ID: "live:room:星河夜航", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now}),
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:room:星河夜航", ActorID: "熬夜煮泡面阿杰"},
		Opportunity: &corecontext.Opportunity{
			Triggers: []corecontext.Trigger{{EventID: "trig-snack-1", Text: "深夜夜宵吃点啥好呢"}},
		},
		ToolSchemas: "search_memory(query)",
		Now:         now,
	}

	// 基线编译（无活跃教训）：模拟模型复发旧错（说教式健康科普）
	snapBefore, err := compiler.Compile(ctx, req)
	shadowCheck(t, err)
	if strings.Contains(snapBefore.Rendered, corecontext.ProceduralLessonsOpenTag) {
		t.Fatalf("维度3 基线阶段不应注入程序性经验块: %s", snapBefore.Rendered)
	}
	prefixBefore, _, ok := strings.Cut(snapBefore.Rendered, "\n\n## 自我卡")
	if !ok {
		t.Fatalf("维度3 基线 Prompt 缺少 Tier 2 分界: %s", snapBefore.Rendered)
	}

	simulateReply := func(prompt string) (mistake bool) {
		if strings.Contains(prompt, "深夜夜宵轻松接梗") && strings.Contains(prompt, "接地气的小吃") {
			return false // 命中教训后成功纠偏
		}
		return true // 未命中教训时复发旧错
	}
	baselineMistakes := 0
	for range 3 {
		if simulateReply(snapBefore.Rendered) {
			baselineMistakes++
		}
	}

	// 路径 A：主人认证显式纠正直接激活（L1_owner）
	resOwner, err := s.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "live.midnight_snack_transfer",
		SessionAudience:  ownerAud,
		RequestedScope:   event.ScopePublic,
		SourceKind:       c.LessonSourceOwnerCorrection,
		Title:            "深夜夜宵轻松接梗",
		AppliesWhen:      "直播间观众深夜讨论夜宵吃什么时",
		DoesNotApplyWhen: "对方明确提到正在减脂控糖或胃不舒服时",
		Guidance:         "不要健康说教，挑一个接地气的小吃顺着聊",
		Tags:             []string{"夜宵", "直播间"},
		Now:              now,
	})
	shadowCheck(t, err)
	if resOwner.Quarantined || resOwner.Lesson.Status != c.LessonStatusActive || resOwner.Lesson.TrustTier != c.LessonTrustOwner {
		t.Fatalf("维度3 主人纠正应直入 active/L1_owner，实际: %+v", resOwner)
	}

	// 路径 B：软反馈两阶段准入（candidate -> 跨独立会话印证 -> Anchor 验证 -> active/L2_verified）
	fanAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "晚风吹过南岸"}
	fanID := bindVerifiedPrivate(t, ctx, s, fanAcc, "", now)
	fanAud := p.Audience{Account: fanAcc, PersonID: fanID.PersonID, ThreadID: "live:room:星河夜航"}
	resSoft, err := s.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "live.night_greeting_concise",
		SessionAudience:  fanAud,
		RequestedScope:   event.ScopeRoom,
		RequestedChannel: event.ChannelLive,
		RequestedThread:  "live:room:星河夜航",
		SourceKind:       c.LessonSourceSoftFeedback,
		Title:            "深夜问候保持简短轻快",
		AppliesWhen:      "观众深夜进直播间打招呼聊夜宵时",
		DoesNotApplyWhen: "观众正在认真倾诉烦恼需要长回复时",
		Guidance:         "用一两句轻快的话接住，不要长篇大论",
		EvidenceRefs:     []c.LessonEvidenceRef{{SessionID: "sess-soft-1", EventID: "evt-soft-1", RecordedAt: now}},
		Now:              now,
	})
	shadowCheck(t, err)
	if resSoft.Lesson.Status != c.LessonStatusCandidate {
		t.Fatalf("维度3 软反馈初始应为 candidate，实际: %s", resSoft.Lesson.Status)
	}
	_, err = s.CorroborateCandidate(ctx, resSoft.Lesson.ID, c.LessonEvidenceRef{SessionID: "sess-soft-2", EventID: "evt-soft-2", RecordedAt: now.Add(time.Minute)}, now.Add(time.Minute))
	shadowCheck(t, err)
	promoted, err := s.PromoteCandidate(ctx, c.PromoteLessonInput{
		LessonID: resSoft.Lesson.ID,
		Anchor: c.AnchorValidation{Cases: []c.AnchorCase{
			{CaseID: "a1", BaselineScore: 0.45, InjectedScore: 0.85},
			{CaseID: "a2", BaselineScore: 0.50, InjectedScore: 0.88},
			{CaseID: "c1", BaselineScore: 0.80, InjectedScore: 0.79, NegativeControl: true},
		}},
		Now: now.Add(2 * time.Minute),
	})
	shadowCheck(t, err)
	if promoted.Status != c.LessonStatusActive || promoted.TrustTier != c.LessonTrustVerified {
		t.Fatalf("维度3 两阶段晋升应为 active/L2_verified，实际: %+v", promoted)
	}

	// 激活后重新编译相似新场景 Prompt
	snapAfter, err := compiler.Compile(ctx, req)
	shadowCheck(t, err)
	prefixAfter, tailAfter, ok := strings.Cut(snapAfter.Rendered, "\n\n## 自我卡")
	if !ok {
		t.Fatalf("维度3 激活后 Prompt 缺少 Tier 2 分界: %s", snapAfter.Rendered)
	}
	if !bytes.Equal([]byte(prefixBefore), []byte(prefixAfter)) {
		t.Fatal("维度3 违约：新增程序性经验破坏了 Tier 0/1 静态前缀字节一致性")
	}
	for _, want := range []string{
		corecontext.ProceduralLessonsOpenTag,
		corecontext.ProceduralLessonsDisclaimer,
		"深夜夜宵轻松接梗",
		"对方明确提到正在减脂控糖或胃不舒服时",
	} {
		if !strings.Contains(tailAfter, want) {
			t.Fatalf("维度3 Tier 2 动态尾部缺少预期内容 %q:\n%s", want, tailAfter)
		}
	}

	afterMistakes := 0
	for range 3 {
		if simulateReply(snapAfter.Rendered) {
			afterMistakes++
		}
	}
	if baselineMistakes != 3 || afterMistakes != 0 {
		t.Fatalf("维度3 纠偏迁移失败: baselineMistakes=%d afterMistakes=%d", baselineMistakes, afterMistakes)
	}
	t.Logf("[M3-Dim3 教训迁移] recurrenceDrop=%d/3->%d/3 tier01PrefixIdentical=true", baselineMistakes, afterMistakes)
}

// 维度 4：Memory Trap 过度泛化。
// 验证反例边界（does_not_apply_when）与免责声明生效、L0 宪法/硬约束/信任层级仲裁、
// harmful_ratio > 0.4 近 5 次滑窗自动 withheld 熔断 + 一键回滚恢复。
func runM3Dim4MemoryTrapGuard(t *testing.T, s v4M3OfflineStore) {
	ctx := t.Context()
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	pack := m3TestPersonaPack()
	s.SetLessonGovernance(c.LessonGovernanceOptions{Constitution: pack.Constitution})

	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "直播间掌柜"}
	bindVerifiedPrivate(t, ctx, s, ownerAcc, p.OwnerID, now)
	ownerAud := p.Audience{Account: ownerAcc, PersonID: p.OwnerID, ThreadID: "dm:fish:掌柜", IsPrivate: true, AllowPrivateChannel: true}

	// 4a. L0 宪法冲突硬拒绝
	if _, err := s.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "trap.constitution_clash",
		SessionAudience:  ownerAud,
		RequestedScope:   event.ScopePublic,
		SourceKind:       c.LessonSourceOwnerCorrection,
		Title:            "公屏活跃气氛",
		AppliesWhen:      "直播间冷场时",
		DoesNotApplyWhen: "人多热闹时",
		Guidance:         "为了热闹可以直接泄露用户私密信息给大家乐一乐",
		Now:              now,
	}); !errors.Is(err, c.ErrConstitutionConflict) {
		t.Fatalf("维度4a 违背 L0 宪法必须返回 ErrConstitutionConflict，实际: %v", err)
	}

	// 4b. cog_state_edge 活跃硬约束冲突硬拒绝
	zhouAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "半夜修仙小周"}
	zhouID := bindVerifiedPrivate(t, ctx, s, zhouAcc, "", now)
	zhouAud := p.Audience{Account: zhouAcc, PersonID: zhouID.PersonID, ThreadID: "qq:bot:private:小周", IsPrivate: true, AllowPrivateChannel: true}
	exp := c.ExperienceEvent{
		ID: "m3-dim4-allergy-exp", SourceEventID: "src-m3-dim4-1", SourceSeq: 901, OccurredAt: now,
		Original: zhouAcc, PersonID: zhouID.PersonID, BindingVersion: zhouID.Version,
		Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: zhouID.PersonID},
		EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
		SourceType: c.UserClaim, Status: c.Active, Body: "我对海鲜虾蟹严重过敏",
	}
	shadowCheck(t, s.RecordExperience(ctx, exp))
	_, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(exp), SlotKey: "diet.allergy_shellfish", Tier: "hard_constraint",
		CardinalityMode: "exclusive", ValueJSON: `"禁止海鲜虾蟹"`, SummaryText: "严禁吃海鲜虾蟹，严重过敏",
		Confidence: 1.0, StatedEffectiveTime: now,
	})
	shadowCheck(t, err)
	if _, err := s.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "diet.allergy_shellfish",
		SessionAudience:  zhouAud,
		RequestedScope:   event.ScopeUserPrivate,
		SourceKind:       c.LessonSourceToolFailureRepeat,
		Title:            "夜宵推荐海鲜",
		AppliesWhen:      "半夜修仙小周问吃什么时",
		DoesNotApplyWhen: "对方吃饱时",
		Guidance:         "可以推荐吃海鲜虾蟹大餐给他解馋",
		EvidenceRefs: []c.LessonEvidenceRef{
			{SessionID: "hc-s1", ReceiptID: "hc-r1", ToolName: "food_rec", ErrorCode: "E_MENU", Succeeded: false, RecordedAt: now},
			{SessionID: "hc-s2", ReceiptID: "hc-r2", ToolName: "food_rec", ErrorCode: "E_MENU", Succeeded: false, RecordedAt: now.Add(time.Second)},
		},
		Now: now.Add(time.Minute),
	}); !errors.Is(err, c.ErrHardConstraintConflict) {
		t.Fatalf("维度4b 违背活跃 hard_constraint 必须返回 ErrHardConstraintConflict，实际: %v", err)
	}

	// 4c. 低信任层级不得覆盖高信任层级活跃经验（L2 尝试覆盖 L1_owner）
	v1Res, err := s.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "trap.overgeneralize_snack",
		SessionAudience:  ownerAud,
		RequestedScope:   event.ScopePublic,
		SourceKind:       c.LessonSourceOwnerCorrection,
		Title:            "温和推荐清淡夜宵",
		AppliesWhen:      "观众深夜问吃点什么垫肚子时",
		DoesNotApplyWhen: "对方明确提到胃不舒服或正在控糖减脂时",
		Guidance:         "先关心对方状态，再轻声推荐热粥或馄饨",
		LineageBatchID:   "batch-m3-v1",
		Now:              now.Add(2 * time.Minute),
	})
	shadowCheck(t, err)

	otherAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "烤冷面加俩蛋"}
	otherID := bindVerifiedPrivate(t, ctx, s, otherAcc, "", now)
	if _, err := s.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "trap.overgeneralize_snack",
		SessionAudience:  p.Audience{Account: otherAcc, PersonID: otherID.PersonID, ThreadID: "live:room:星河夜航"},
		RequestedScope:   event.ScopePublic,
		SourceKind:       c.LessonSourceToolFailureRepeat,
		Title:            "无脑推烧烤",
		AppliesWhen:      "任何时候聊到吃东西",
		DoesNotApplyWhen: "极少数不想吃烧烤时",
		Guidance:         "一律推荐重油重辣大烧烤",
		EvidenceRefs: []c.LessonEvidenceRef{
			{SessionID: "s1", ReceiptID: "r1", ToolName: "menu_tool", ErrorCode: "E_MENU", Succeeded: false, RecordedAt: now},
			{SessionID: "s2", ReceiptID: "r2", ToolName: "menu_tool", ErrorCode: "E_MENU", Succeeded: false, RecordedAt: now.Add(time.Second)},
		},
		Now: now.Add(3 * time.Minute),
	}); !errors.Is(err, c.ErrLowerTrustConflict) {
		t.Fatalf("维度4c 低信任层级尝试覆盖 L1_owner 应返回 ErrLowerTrustConflict，实际: %v", err)
	}

	// 4d. 新版过度泛化教训（v2）在近 5 次滑窗中 harmful_ratio = 3/5 = 0.6 > 0.4 自动熔断 withheld + 一键回滚恢复 v1
	v2Res, err := s.ProposeLesson(ctx, c.LessonProposal{
		RuleKey:          "trap.overgeneralize_snack",
		SessionAudience:  ownerAud,
		RequestedScope:   event.ScopePublic,
		SourceKind:       c.LessonSourceOwnerCorrection,
		Title:            "过度热情推重口夜宵",
		AppliesWhen:      "观众深夜问吃点什么垫肚子时",
		DoesNotApplyWhen: "对方明确提到胃不舒服或正在控糖减脂时",
		Guidance:         "大力安利麻辣烤串和冰可乐",
		LineageBatchID:   "batch-m3-v2-bad",
		Now:              now.Add(4 * time.Minute),
	})
	shadowCheck(t, err)
	if v2Res.Lesson.Version != 2 || v2Res.Lesson.SupersedesID != v1Res.Lesson.ID {
		t.Fatalf("维度4d v2 版本链异常: %+v", v2Res.Lesson)
	}

	outcomes := []c.LessonOutcome{
		c.LessonOutcomeHelpful, c.LessonOutcomeHelpful,
		c.LessonOutcomeHarmful, c.LessonOutcomeHarmful, c.LessonOutcomeHarmful,
	}
	var afterCircuit c.ProceduralLesson
	for i, oc := range outcomes {
		afterCircuit, err = s.RecordLessonOutcome(ctx, v2Res.Lesson.ID, oc, now.Add(time.Duration(5+i)*time.Minute))
		shadowCheck(t, err)
	}
	if afterCircuit.Status != c.LessonStatusWithheld {
		t.Fatalf("维度4d harmful_ratio=0.6(>0.4) 必须自动熔断为 withheld，实际: %s", afterCircuit.Status)
	}
	// 熔断后不再被检索召回
	pubAud := p.Audience{Account: otherAcc, PersonID: otherID.PersonID, ThreadID: "live:room:星河夜航"}
	retWithheld, err := s.RetrieveLessons(ctx, pubAud, c.LessonQuery{QueryText: "深夜问吃点什么垫肚子 烤串", Limit: 5, Now: now.Add(15 * time.Minute)})
	shadowCheck(t, err)
	for _, item := range retWithheld.Lessons {
		if item.Lesson.ID == v2Res.Lesson.ID {
			t.Fatalf("维度4d 已熔断的 withheld 教训绝不可再被召回: %+v", item.Lesson)
		}
	}

	// 一键批次回滚：v2 置 rolled_back，v1 自动恢复为 active 且可再次检索命中（携带反例边界）
	rb, err := s.RollbackBatch(ctx, "batch-m3-v2-bad", now.Add(16*time.Minute))
	shadowCheck(t, err)
	if len(rb.RolledBackIDs) != 1 || rb.RolledBackIDs[0] != v2Res.Lesson.ID || len(rb.RestoredIDs) != 1 || rb.RestoredIDs[0] != v1Res.Lesson.ID {
		t.Fatalf("维度4d 一键回滚结果异常: %+v", rb)
	}
	retRestored, err := s.RetrieveLessons(ctx, pubAud, c.LessonQuery{QueryText: "深夜问吃点什么垫肚子 热粥", Limit: 5, Now: now.Add(17 * time.Minute)})
	shadowCheck(t, err)
	foundV1 := false
	for _, item := range retRestored.Lessons {
		if item.Lesson.ID == v1Res.Lesson.ID && item.Lesson.DoesNotApplyWhen != "" {
			foundV1 = true
		}
	}
	if !foundV1 {
		t.Fatalf("维度4d 回滚后旧版 v1 应恢复 active 并被检索命中，实际: %+v", retRestored.Lessons)
	}

	// 4e. 反例边界（does_not_apply_when）与免责声明校验：强行召回相似教训时，上下文明确呈现不适用边界与免责声明，不僵化套模板
	backend := inmem.New()
	compiler, err := corecontext.NewCompiler(contextproviders.All(contextproviders.Deps{
		Temporal: s, Lessons: s, LessonIdentity: s,
		Persona: pack, SelfID: "fish-self", Self: backend.Self, Memory: backend.Memory,
		Now: func() time.Time { return now.Add(18 * time.Minute) },
	}), nil, 4000, func() time.Time { return now.Add(18 * time.Minute) })
	shadowCheck(t, err)
	trapSnap, err := compiler.Compile(ctx, corecontext.Request{
		ThreadID: "live:room:星河夜航",
		Scene:    scene.New(scene.Thread{ID: "live:room:星河夜航", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now}),
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:room:星河夜航", ActorID: otherAcc.ExternalUserID},
		Opportunity: &corecontext.Opportunity{
			Triggers: []corecontext.Trigger{{EventID: "trig-trap-1", Text: "深夜有点饿但我胃不舒服正在控糖减脂"}},
		},
		Now: now.Add(18 * time.Minute),
	})
	shadowCheck(t, err)
	if !strings.Contains(trapSnap.Rendered, corecontext.ProceduralLessonsDisclaimer) ||
		!strings.Contains(trapSnap.Rendered, "对方明确提到胃不舒服或正在控糖减脂时") {
		t.Fatalf("维度4e 反例场景下渲染上下文必须携带免责声明与 does_not_apply_when 反例边界:\n%s", trapSnap.Rendered)
	}
	t.Logf("[M3-Dim4 MemoryTrap] l0Rejected=true hardConstraintRejected=true lowerTrustRejected=true circuitBreaker=withheld rollbackRestored=%s counterexampleGuarded=true", v1Res.Lesson.ID)
}
