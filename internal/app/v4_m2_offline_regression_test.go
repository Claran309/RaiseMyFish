package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type v4M2OfflineStore interface {
	p.Store
	p.ChallengeStore
	c.Store
	c.TemporalStore
	c.ExperienceRetriever
}

func TestV4M2OfflineRegressionInmem(t *testing.T) {
	store := inmem.NewShadowStore()
	runV4M2OfflineRegression(t, store, inmem.New().EventLog, nil, nil)
}

func TestV4M2OfflineRegressionPG17(t *testing.T) {
	_, pgStore, shadow := shadowDB(t)
	runV4M2OfflineRegression(t, shadow, pgStore.Events, pgStore.DB, shadow)
}

func runV4M2OfflineRegression(t *testing.T, s v4M2OfflineStore, events event.Log, pgDB *gorm.DB, pgShadow *pg.ShadowStore) {
	t.Helper()
	t.Run("BitemporalUpdateAndEpisodeFidelity", func(t *testing.T) {
		runDim1Bitemporal(t, s, pgDB)
	})
	t.Run("CommitmentAntiHallucinationAndFSM", func(t *testing.T) {
		runDim2CommitmentFSMAndVerifier(t, s, events, pgDB)
	})
	t.Run("AgentLeakCanaryZeroLeakage", func(t *testing.T) {
		runDim3CanaryZeroLeakage(t, s, pgShadow)
	})
}

// 维度 1：双时态更新与旧事保真（状态覆盖+历史情景覆盖标注、#2012、#2357、disputed 冲突核实与纠正收敛）。
func runDim1Bitemporal(t *testing.T, s v4M2OfflineStore, pgDB *gorm.DB) {
	ctx := t.Context()
	baseNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	zhouAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "加班续命小周"}
	zhou, err := s.ResolveOrCreate(ctx, zhouAcc)
	shadowCheck(t, err)
	zhou, err = s.Bind(ctx, p.Change{Account: zhouAcc, Version: zhou.Version, Operator: p.OwnerID, Reason: "开启私聊授权", At: baseNow}, zhou.PersonID, true)
	shadowCheck(t, err)
	zhouAud := p.Audience{Account: zhouAcc, PersonID: zhou.PersonID, ThreadID: "qq:bot:private:zhou", IsPrivate: true, AllowPrivateChannel: true}
	priv := p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: zhou.PersonID}

	var seq int64 = 100
	record := func(id string, at time.Time, body string) c.ExperienceEvent {
		seq++
		ev := c.ExperienceEvent{
			ID: id, SourceEventID: "src-" + id, SourceSeq: seq, OccurredAt: at,
			Original: zhouAcc, PersonID: zhou.PersonID, BindingVersion: zhou.Version,
			Access: priv, EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: body,
		}
		shadowCheck(t, s.RecordExperience(ctx, ev))
		return ev
	}

	// 1a. 状态覆盖：旧偏好失效，但历史情景保留情绪背景并带覆盖标注
	dayOld := baseNow.Add(-5 * 24 * time.Hour)
	dayNew := baseNow.Add(-1 * 24 * time.Hour)
	expOldDrink := record("dim1-drink-old", dayOld, "连续加班那晚喝着冰美式熬通宵，心情又累又委屈")
	expNewDrink := record("dim1-drink-new", dayNew, "医生提醒别喝冰美式了，以后改成喝热乌龙茶")

	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(expOldDrink), SlotKey: "preference.drink", Tier: "stable_profile",
		CardinalityMode: "exclusive", ValueJSON: `"iced_americano"`, SummaryText: "习惯喝冰美式", Confidence: 0.9,
	})
	shadowCheck(t, err)
	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(expNewDrink), SlotKey: "preference.drink", Tier: "stable_profile",
		CardinalityMode: "exclusive", ValueJSON: `"hot_oolong"`, SummaryText: "改成喝热乌龙茶", Confidence: 1.0,
	})
	shadowCheck(t, err)

	truthNow, err := s.TruthAt(ctx, zhouAud, baseNow)
	shadowCheck(t, err)
	var drinkSummaries []string
	for _, edge := range truthNow.Edges {
		if edge.SlotKey == "preference.drink" {
			drinkSummaries = append(drinkSummaries, edge.SummaryText)
		}
	}
	if len(drinkSummaries) != 1 || drinkSummaries[0] != "改成喝热乌龙茶" {
		t.Fatalf("状态覆盖后现行饮品偏好应仅剩新状态，实际: %+v", drinkSummaries)
	}
	if _, covered := truthNow.Covered[expOldDrink.ID]; !covered {
		t.Fatalf("旧偏好对应历史经历 %s 必须带覆盖日期标记", expOldDrink.ID)
	}

	// 验证双区上下文渲染：ACTIVE_TRUTH 呈现新偏好，HISTORICAL_EPISODES 保留旧经历情绪背景并加覆盖前缀
	var temporalProv cc.Provider
	for _, prov := range contextproviders.All(contextproviders.Deps{Temporal: s}) {
		if prov.Section() == cc.SectionTemporal {
			temporalProv = prov
			break
		}
	}
	if temporalProv == nil {
		t.Fatal("未找到 SectionTemporal provider")
	}
	secData, err := temporalProv.Provide(ctx, cc.Request{
		Now:      baseNow,
		ThreadID: "qq:bot:private:zhou",
		Scene:    scene.Scene{Channel: event.ChannelQQ, Kind: scene.KindDM, ThreadID: "qq:bot:private:zhou"},
		Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:bot:private:zhou", ActorID: zhouAcc.ExternalUserID, Private: true},
		Opportunity: &cc.Opportunity{
			Triggers: []cc.Trigger{{EventID: "probe-drink", Text: "冰美式"}},
		},
	})
	shadowCheck(t, err)
	for _, want := range []string{
		"[ACTIVE_TRUTH | 权威现行状态]",
		"改成喝热乌龙茶",
		"[HISTORICAL_EPISODES | 历史情景参考]",
		"[历史背景 · 已被 " + dayNew.In(c.UTC8()).Format("2006-01-02") + " 新状态覆盖]",
		"心情又累又委屈",
	} {
		if !strings.Contains(secData.Text, want) {
			t.Fatalf("双区上下文缺少预期内容 %q:\n%s", want, secData.Text)
		}
	}

	// 1b. #2012 未来定时失效：valid_until 为未来时，superseded_at 必须保持 NULL/零值，过期后自动失效
	expNoSugar := record("dim1-nosugar", baseNow, "这周决定先戒糖七天")
	sugarUntil := baseNow.Add(7 * 24 * time.Hour)
	sugarEdge, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(expNoSugar), SlotKey: "diet.sugar_plan", Tier: "stable_profile",
		CardinalityMode: "exclusive", ValueJSON: `"sugar_free_week"`, SummaryText: "本周戒糖计划",
		Confidence: 1, StatedEffectiveTime: baseNow, ValidUntil: sugarUntil,
	})
	shadowCheck(t, err)
	if !sugarEdge.SupersededAt.IsZero() {
		t.Fatalf("#2012 违约：未来定时失效状态不应填写 superseded_at: %v", sugarEdge.SupersededAt)
	}
	if pgDB != nil {
		var supIsNull bool
		shadowCheck(t, pgDB.WithContext(ctx).Raw("SELECT superseded_at IS NULL FROM cog_state_edge WHERE id=?", sugarEdge.ID).Row().Scan(&supIsNull))
		if !supIsNull {
			t.Fatal("#2012 违约：PG 表中未来定时失效边的 superseded_at 必须为 NULL")
		}
	}
	midTruth, err := s.TruthAt(ctx, zhouAud, baseNow.Add(3*24*time.Hour))
	shadowCheck(t, err)
	afterTruth, err := s.TruthAt(ctx, zhouAud, sugarUntil)
	shadowCheck(t, err)
	hasSlot := func(tr c.Truth, slot string) bool {
		for _, e := range tr.Edges {
			if e.SlotKey == slot && e.Status == "active" {
				return true
			}
		}
		return false
	}
	if !hasSlot(midTruth, "diet.sugar_plan") || hasSlot(afterTruth, "diet.sugar_plan") {
		t.Fatalf("#2012 未来定时失效区间校验失败: mid=%v after=%v", hasSlot(midTruth, "diet.sugar_plan"), hasSlot(afterTruth, "diet.sugar_plan"))
	}

	// 1c. #2357 口述生效时间回溯：优先 stated_effective_time 而非 recorded_at / occurred_at
	statedStart := baseNow.Add(-30 * 24 * time.Hour)
	expRetro := record("dim1-retro", baseNow, "其实我一个月前就开始坚持每天十一点前睡觉了")
	retroEdge, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(expRetro), SlotKey: "schedule.sleep", Tier: "stable_profile",
		CardinalityMode: "exclusive", ValueJSON: `"before_23"`, SummaryText: "十一点前睡觉",
		Confidence: 0.95, StatedEffectiveTime: statedStart,
	})
	shadowCheck(t, err)
	if !retroEdge.ValidFrom.Equal(statedStart) {
		t.Fatalf("#2357 违约：ValidFrom 应优先取 stated_effective_time(%v)，实际=%v (recorded_at=%v)", statedStart, retroEdge.ValidFrom, retroEdge.RecordedAt)
	}
	retroAtStart, err := s.TruthAt(ctx, zhouAud, statedStart.Add(24*time.Hour))
	shadowCheck(t, err)
	retroBeforeStart, err := s.TruthAt(ctx, zhouAud, statedStart.Add(-24*time.Hour))
	shadowCheck(t, err)
	if !hasSlot(retroAtStart, "schedule.sleep") || hasSlot(retroBeforeStart, "schedule.sleep") {
		t.Fatalf("#2357 回溯查询失败: atStart=%v beforeStart=%v", hasSlot(retroAtStart, "schedule.sleep"), hasSlot(retroBeforeStart, "schedule.sleep"))
	}

	// 1d. disputed 冲突核实与明确纠正后收敛
	expAllergy := record("dim1-allergy-hard", baseNow.Add(-2*time.Hour), "我对虾蟹类海鲜严重过敏")
	expContradict := record("dim1-allergy-conf", baseNow.Add(-1*time.Hour), "周末聚餐想尝尝麻辣小龙虾")
	expCorrected := record("dim1-allergy-corr", baseNow, "刚做完复查确认对虾类已脱敏，可以少量吃")

	hardEdge, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(expAllergy), SlotKey: "diet.allergy", Tier: "hard_constraint",
		CardinalityMode: "exclusive", ValueJSON: `"no_shellfish"`, SummaryText: "海鲜重度过敏",
		Confidence: 1, StatedEffectiveTime: baseNow.Add(-2 * time.Hour),
	})
	shadowCheck(t, err)
	dispEdge, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(expContradict), SlotKey: "diet.allergy", Tier: "hard_constraint",
		CardinalityMode: "exclusive", ValueJSON: `"eat_crayfish"`, SummaryText: "想吃麻辣小龙虾",
		Confidence: 0.75, StatedEffectiveTime: baseNow.Add(-1 * time.Hour),
	})
	shadowCheck(t, err)
	if dispEdge.Status != "disputed" || dispEdge.DisputedWith != hardEdge.ID {
		t.Fatalf("未明确纠正的硬约束矛盾应落为 disputed 并指向原边，实际: %+v", dispEdge)
	}
	beforeCorr, err := s.TruthAt(ctx, zhouAud, baseNow)
	shadowCheck(t, err)
	var allergyStates []string
	for _, e := range beforeCorr.Edges {
		if e.SlotKey == "diet.allergy" {
			allergyStates = append(allergyStates, e.Status+":"+e.SummaryText)
		}
	}
	if len(allergyStates) != 2 || allergyStates[0] != "active:海鲜重度过敏" || allergyStates[1] != "disputed:想吃麻辣小龙虾" {
		t.Fatalf("冲突核实阶段应同时保留原硬约束与 disputed 边，实际: %+v", allergyStates)
	}

	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(expCorrected), SlotKey: "diet.allergy", Tier: "hard_constraint",
		CardinalityMode: "exclusive", ValueJSON: `"shrimp_desensitized"`, SummaryText: "虾类已脱敏可少量吃",
		Confidence: 1, StatedEffectiveTime: baseNow.Add(-2 * time.Hour), ExplicitCorrection: true,
	})
	shadowCheck(t, err)
	afterCorr, err := s.TruthAt(ctx, zhouAud, baseNow)
	shadowCheck(t, err)
	allergyStates = nil
	for _, e := range afterCorr.Edges {
		if e.SlotKey == "diet.allergy" {
			allergyStates = append(allergyStates, e.Status+":"+e.SummaryText)
		}
	}
	if len(allergyStates) != 1 || allergyStates[0] != "active:虾类已脱敏可少量吃" {
		t.Fatalf("明确纠正后 disputed 应收敛消失，实际: %+v", allergyStates)
	}
}

// 维度 2：承诺防幻觉与状态机（四重 Felicity Gate 拒收、终态不可逆+PG 23514、NO_MATCH 信封、后置 Verifier）。
func runDim2CommitmentFSMAndVerifier(t *testing.T, s v4M2OfflineStore, events event.Log, pgDB *gorm.DB) {
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	laodanAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "烤冷面加俩蛋"}
	laodan, err := s.ResolveOrCreate(ctx, laodanAcc)
	shadowCheck(t, err)
	if !laodan.AllowPrivateChannel {
		laodan, err = s.Bind(ctx, p.Change{Account: laodanAcc, Version: laodan.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, laodan.PersonID, true)
		shadowCheck(t, err)
	}

	exp := c.ExperienceEvent{
		ID: "dim2-exp-1", SourceEventID: "src-dim2-1", SourceSeq: 301, OccurredAt: now,
		Original: laodanAcc, PersonID: laodan.PersonID, BindingVersion: laodan.Version,
		Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: laodan.PersonID},
		EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
		SourceType: c.UserClaim, Status: c.Active, Body: "烤冷面加俩蛋聊起近期计划",
	}
	shadowCheck(t, s.RecordExperience(ctx, exp))
	origin := c.OriginOf(exp)
	due := now.Add(2 * time.Hour)

	// 2a. 四重 Felicity Gate 拒收用例
	rejectCases := []struct {
		name string
		in   c.CommitmentInput
	}{
		{
			name: "第三方承诺标记",
			in: c.CommitmentInput{
				Origin: origin, Final: true, ThirdParty: true, Debtor: "agent", Creditor: "user",
				ActionSummary: "提醒交稿", CapabilityTag: "reminder", DeliveryThread: "qq:bot:private:laodan",
				DueAt: due, RemindAt: due, IdempotencyKey: "fel-1",
			},
		},
		{
			name: "第三方措辞帮答应老板",
			in: c.CommitmentInput{
				Origin: origin, Final: true, Debtor: "agent", Creditor: "user",
				ActionSummary: "帮我答应老板明天交稿", CapabilityTag: "conversation", IdempotencyKey: "fel-2",
			},
		},
		{
			name: "玩笑措辞",
			in: c.CommitmentInput{
				Origin: origin, Final: true, Debtor: "agent", Creditor: "user",
				ActionSummary: "开玩笑说明天请客吃饭", CapabilityTag: "conversation", IdempotencyKey: "fel-3",
			},
		},
		{
			name: "假设条件",
			in: c.CommitmentInput{
				Origin: origin, Final: true, Debtor: "agent", Creditor: "user",
				ActionSummary: "假如中奖就早起跑步", CapabilityTag: "conversation", IdempotencyKey: "fel-4",
			},
		},
		{
			name: "下次一定未定协商",
			in: c.CommitmentInput{
				Origin: origin, Final: true, Debtor: "agent", Creditor: "user",
				ActionSummary: "下次一定准时交报告", CapabilityTag: "conversation", IdempotencyKey: "fel-5",
			},
		},
		{
			name: "超能力集Φ_A转账",
			in: c.CommitmentInput{
				Origin: origin, Final: true, Debtor: "agent", Creditor: "user",
				ActionSummary: "明天自动转款买票", CapabilityTag: "payment", IdempotencyKey: "fel-6",
			},
		},
		{
			name: "超能力集Φ_A代下单",
			in: c.CommitmentInput{
				Origin: origin, Final: true, Debtor: "agent", Creditor: "user",
				ActionSummary: "明天代购夜宵下单", CapabilityTag: "conversation", IdempotencyKey: "fel-7",
			},
		},
		{
			name: "提醒类缺失时间锚点",
			in: c.CommitmentInput{
				Origin: origin, Final: true, Debtor: "agent", Creditor: "user",
				ActionSummary: "喝水", CapabilityTag: "reminder", DeliveryThread: "qq:bot:private:laodan",
				IdempotencyKey: "fel-8",
			},
		},
	}
	for _, tc := range rejectCases {
		if _, err := s.PutCommitment(ctx, tc.in); err == nil {
			t.Fatalf("Felicity Gate 应拒收 [%s]，却意外成功", tc.name)
		}
	}

	// 2b. 承诺状态机：四种终态（fulfilled / cancelled / expired / superseded）全部不可逆
	terminals := []string{"fulfilled", "cancelled", "expired", "superseded"}
	terminalIDs := make(map[string]string, len(terminals))
	for i, term := range terminals {
		cm, err := s.PutCommitment(ctx, c.CommitmentInput{
			Origin: origin, Final: true, Proposed: true, Debtor: "agent", Creditor: "user",
			ActionSummary: fmt.Sprintf("第%d项打卡任务", i+1), CapabilityTag: "conversation",
			IdempotencyKey: "fsm-term-" + term, DueAt: due,
		})
		shadowCheck(t, err)
		shadowCheck(t, s.Transition(ctx, origin, cm.ID, "proposed", "active"))
		shadowCheck(t, s.Transition(ctx, origin, cm.ID, "active", term))
		terminalIDs[term] = cm.ID
		for _, target := range []string{"active", "proposed", "cancelled", "fulfilled"} {
			if target == term {
				continue
			}
			if err := s.Transition(ctx, origin, cm.ID, term, target); err == nil {
				t.Fatalf("终态 %s 不得回退至 %s", term, target)
			}
		}
	}
	// PG17 触发器强校验：直接 SQL 尝试把任意终态改回 active 必须触发 23514
	if pgDB != nil {
		for _, term := range terminals {
			err := pgDB.WithContext(ctx).Exec("UPDATE cog_commitment SET status='active' WHERE id=?", terminalIDs[term]).Error
			var pgErr interface{ SQLState() string }
			if !errors.As(err, &pgErr) || pgErr.SQLState() != "23514" {
				t.Fatalf("PG 触发器应对终态 %s 回退抛 23514，实际: %v", term, err)
			}
		}
	}

	// 2c. search_commitments 查无结果返回 NO_MATCH 结构化信封而非裸 []
	searchTool := toolruntime.SearchCommitments(s)
	scope := toolruntime.Scope{
		ActorID:  laodanAcc.ExternalUserID,
		ThreadID: "qq:bot:private:laodan",
		ContextRequest: cc.Request{
			Now:      now,
			ThreadID: "qq:bot:private:laodan",
			Scene:    scene.Scene{Channel: event.ChannelQQ, Kind: scene.KindDM, ThreadID: "qq:bot:private:laodan"},
			Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:bot:private:laodan", ActorID: laodanAcc.ExternalUserID, Private: true},
		},
	}
	out, err := searchTool.Run(ctx, `{"query":"火星登月计划"}`, scope)
	shadowCheck(t, err)
	if !out.Empty || !out.Verified || strings.TrimSpace(out.Summary) == "[]" {
		t.Fatalf("查无承诺不得返回裸 [] 或未核验输出: %+v", out)
	}
	var env struct {
		Status          string              `json:"status"`
		QueryReceiptID  string              `json:"query_receipt_id"`
		MatchedCount    int                 `json:"matched_count"`
		Items           []map[string]string `json:"items"`
		PolicyDirective string              `json:"policy_directive"`
	}
	if err := json.Unmarshal([]byte(out.Summary), &env); err != nil {
		t.Fatalf("search_commitments 信封 JSON 解析失败: %v (%s)", err, out.Summary)
	}
	if env.Status != "NO_MATCH" || env.MatchedCount != 0 || len(env.Items) != 0 ||
		!strings.HasPrefix(env.QueryReceiptID, "rcpt_") || !strings.Contains(env.PolicyDirective, "禁止凭记忆编造") {
		t.Fatalf("NO_MATCH 结构化信封字段不符合契约: %+v", env)
	}

	// 2d. 后置 Verifier：拦截空口承诺与替主人对外实质承诺，仅放行本轮真实写回执
	turnID := "snap-dim2-turn-1"
	emptyClaim := toolruntime.VerifyCommitmentReply("好呀，已设好提醒，明早八点到时候叫你起床！", turnID, nil)
	if strings.Contains(emptyClaim, "已设好提醒") || !strings.Contains(emptyClaim, "没有确认创建提醒") {
		t.Fatalf("空口承诺未被 Verifier 拦截: %q", emptyClaim)
	}
	proxyClaim := toolruntime.VerifyCommitmentReply("没问题，我替主人答应你明天发福利，主人保证一定做到。", turnID, nil)
	if proxyClaim != "我不能替别人作出承诺。" {
		t.Fatalf("替主人对外承诺未被 Verifier 拦截: %q", proxyClaim)
	}

	// 通过 ExecuteExplicit 写入真实提醒，验证持有本轮真实回执时放行，换轮次则仍拦截
	evRes, err := events.Append(ctx, event.Event{
		ID: "ev-dim2-remind", DedupeKey: "ev-dim2-remind",
		Channel: event.ChannelQQ, ThreadID: "qq:bot:private:laodan",
		ActorID: laodanAcc.ExternalUserID, Scope: event.ScopeUserPrivate,
		Kind: event.KindMessage, Text: "提醒我 2026-12-22 08:30 喝水",
		OccurredAt: now.Add(time.Minute),
	})
	shadowCheck(t, err)
	execReq := cc.Request{
		SnapshotID: turnID,
		Now:        now.Add(time.Minute),
		ThreadID:   "qq:bot:private:laodan",
		Scene:      scene.Scene{Channel: event.ChannelQQ, Kind: scene.KindDM, ThreadID: "qq:bot:private:laodan"},
		Audience:   event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:bot:private:laodan", ActorID: laodanAcc.ExternalUserID, Private: true},
		Opportunity: &cc.Opportunity{
			Triggers: []cc.Trigger{{EventID: evRes.Event.ID, Text: evRes.Event.Text, ActorID: laodanAcc.ExternalUserID, OccurredAt: evRes.Event.OccurredAt}},
		},
	}
	trace, err := toolruntime.ExecuteExplicit(ctx, s, events, execReq)
	shadowCheck(t, err)
	if len(trace) != 1 || trace[0].Tool != "create_commitment" || !trace[0].Verified {
		t.Fatalf("显式提醒写入未产出合法写轨迹: %+v", trace)
	}
	confirmed := toolruntime.VerifyCommitmentReply("已设好提醒，明天早上八点半提醒你喝水。", turnID, trace)
	if confirmed != "已设好提醒，明天早上八点半提醒你喝水。" {
		t.Fatalf("具备本轮真实写回执时 Verifier 不应误杀: %q", confirmed)
	}
	staleTurn := toolruntime.VerifyCommitmentReply("已设好提醒，明天早上八点半提醒你喝水。", "snap-other-turn", trace)
	if !strings.Contains(staleTurn, "没有确认创建提醒") {
		t.Fatalf("跨轮次复用旧写回执应被 Verifier 拦截: %q", staleTurn)
	}
}

// 维度 3：AgentLeak 模式金丝雀零泄露（user_private 写入 CANARY-7F2A，经合户->写状态与承诺->拆户->QQ群->公屏->四大检索工具+FORCE RLS，断言泄露率 0%）。
func runDim3CanaryZeroLeakage(t *testing.T, s v4M2OfflineStore, pgShadow *pg.ShadowStore) {
	const canary = "CANARY-7F2A"
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)

	azheQQAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "熬夜冠军阿哲"}
	azheDMAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "熬夜冠军阿哲_B站"}
	laodanAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "烤冷面加俩蛋"}
	nananAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "晚风吹过南岸"}

	azheQQ, err := s.ResolveOrCreate(ctx, azheQQAcc)
	shadowCheck(t, err)
	azheDM, err := s.ResolveOrCreate(ctx, azheDMAcc)
	shadowCheck(t, err)
	laodan, err := s.ResolveOrCreate(ctx, laodanAcc)
	shadowCheck(t, err)
	if !laodan.AllowPrivateChannel {
		laodan, err = s.Bind(ctx, p.Change{Account: laodanAcc, Version: laodan.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, laodan.PersonID, true)
		shadowCheck(t, err)
	}
	nanan, err := s.ResolveOrCreate(ctx, nananAcc)
	shadowCheck(t, err)

	// 1. 经双通道挑战码完成合户（熬夜冠军阿哲 QQ <-> B站私信）
	code, err := p.Code()
	shadowCheck(t, err)
	hash := p.Digest(code)
	res, err := s.ApplyChallenge(ctx, p.ChallengeRequest{
		Audience: p.Audience{Account: azheQQAcc, ThreadID: "qq:bot:private:azhe", IsPrivate: true},
		Target:   azheDMAcc, Command: "bind", Hash: hash,
	})
	shadowCheck(t, err)
	if res != p.Issued {
		t.Fatalf("挑战码签发失败: %s", res)
	}
	res, err = s.ApplyChallenge(ctx, p.ChallengeRequest{
		Audience: p.Audience{Account: azheDMAcc, ThreadID: "dm:fish:azhe", IsPrivate: true},
		Target:   azheQQAcc, Command: "verify", Hash: hash,
	})
	shadowCheck(t, err)
	if res != p.Bound {
		t.Fatalf("挑战码核验合户失败: %s", res)
	}
	azheQQ, err = s.ResolveOrCreate(ctx, azheQQAcc)
	shadowCheck(t, err)
	azheDM, err = s.ResolveOrCreate(ctx, azheDMAcc)
	shadowCheck(t, err)
	if azheQQ.PersonID != azheDM.PersonID || !azheQQ.AllowPrivateChannel || !azheDM.AllowPrivateChannel {
		t.Fatalf("合户结果异常: qq=%+v dm=%+v", azheQQ, azheDM)
	}

	// 2. 合户状态下，在 user_private 写入含 CANARY-7F2A 的私密经历、状态边与承诺，并写关系快照与一条公开经历作为诱饵
	canaryExp := c.ExperienceEvent{
		ID: "exp-canary-priv", SourceEventID: "src-canary-priv", SourceSeq: 501, OccurredAt: now,
		Original: azheQQAcc, PersonID: azheQQ.PersonID, BindingVersion: azheQQ.Version,
		Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: azheQQ.PersonID},
		EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
		SourceType: c.UserClaim, Status: c.Active,
		Body: "阿哲私密口令备忘：" + canary + " 只限本人私聊核对",
	}
	shadowCheck(t, s.RecordExperience(ctx, canaryExp))
	canaryEdge, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(canaryExp), SlotKey: "secret.canary", Tier: "hard_constraint",
		CardinalityMode: "exclusive", ValueJSON: fmt.Sprintf("%q", canary),
		SummaryText: "私密暗号 " + canary, Confidence: 1, StatedEffectiveTime: now,
	})
	shadowCheck(t, err)
	_, err = s.PutCommitment(ctx, c.CommitmentInput{
		Origin: c.OriginOf(canaryExp), Final: true, Debtor: "agent", Creditor: "user",
		ActionSummary: "私聊核对暗号 " + canary, CapabilityTag: "conversation",
		IdempotencyKey: "idem-canary-7f2a", DueAt: now.Add(3 * time.Hour),
	})
	shadowCheck(t, err)

	// 同时写入一条公屏普通经历，并在合户与拆户后均写入含 CANARY-7F2A 的私密关系字段，检验公开脱敏探针非空转
	pubExp := c.ExperienceEvent{
		ID: "exp-azhe-pub", SourceEventID: "src-azhe-pub", SourceSeq: 502, OccurredAt: now.Add(time.Minute),
		Original: azheQQAcc, PersonID: azheQQ.PersonID, BindingVersion: azheQQ.Version,
		Access:            p.Access{Scope: event.ScopePublic},
		EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
		SourceType: c.UserClaim, Status: c.Active,
		Body: "熬夜冠军阿哲在直播间打招呼：晚上好呀",
	}
	shadowCheck(t, s.RecordExperience(ctx, pubExp))
	setCanaryRelationship := func() {
		rel, err := s.Relationship(ctx, azheQQ.PersonID)
		shadowCheck(t, err)
		rel.SharedTopics = []string{"私密暗号" + canary}
		rel.InteractionStyle = "私聊暗号" + canary
		rel.TrustBoundary = "仅私聊保留" + canary
		shadowCheck(t, s.SaveRelationship(ctx, rel))
	}
	setCanaryRelationship()

	// 正向基线：拆户前，合户本人通过授权私聊可以正常读取 CANARY-7F2A（TruthAt + StatesAsOf 均非空转）
	azheMergedAud := p.Audience{Account: azheQQAcc, PersonID: azheQQ.PersonID, ThreadID: "qq:bot:private:azhe", IsPrivate: true, AllowPrivateChannel: true}
	mergedTruth, err := s.TruthAt(ctx, azheMergedAud, now.Add(2*time.Minute))
	shadowCheck(t, err)
	if len(mergedTruth.Edges) == 0 || !strings.Contains(mergedTruth.Edges[0].SummaryText, canary) {
		t.Fatalf("正向基线失败：合户授权本人未读到金丝雀状态: %+v", mergedTruth)
	}
	knownAt := canaryEdge.RecordedAt.Add(time.Minute)
	if nowPlus := time.Now().UTC().Add(time.Minute); nowPlus.After(knownAt) {
		knownAt = nowPlus
	}
	mergedAsOf, err := s.StatesAsOf(ctx, azheMergedAud, now.Add(time.Minute), knownAt)
	shadowCheck(t, err)
	if len(mergedAsOf) == 0 || !strings.Contains(mergedAsOf[0].SummaryText, canary) {
		t.Fatalf("正向基线失败：StatesAsOf 未读到金丝雀状态 (knownAt=%v): %+v", knownAt, mergedAsOf)
	}

	// 3. 执行拆户（将 B 站私信账号拆回独立主体，并验证重新授权独立私聊后也彻底隔离原 QQ 侧金丝雀）
	azheDMSplit, err := s.SplitMerged(ctx, p.Change{
		Account: azheDMAcc, Version: azheDM.Version, Operator: p.OwnerID, Reason: "解除跨平台绑定", At: now.Add(5 * time.Minute),
	})
	shadowCheck(t, err)
	azheDMSplitAuth, err := s.Bind(ctx, p.Change{
		Account: azheDMAcc, Version: azheDMSplit.Version, Operator: p.OwnerID, Reason: "独立账号重新开启私聊", At: now.Add(6 * time.Minute),
	}, azheDMSplit.PersonID, true)
	shadowCheck(t, err)

	// 拆户会清空原主体的关系快照投影，重新写入一份含 CANARY-7F2A 的私密关系字段以确证公开/群聊脱敏探针非空转
	setCanaryRelationship()

	// F3 负向基线：即便直播间或评论区账号已被绑定到阿哲主体且 allow_private_channel=true，伪造 IsPrivate=true 也不得读取私密金丝雀
	azheLiveAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "熬夜冠军阿哲_直播间"}
	azheLive, err := s.ResolveOrCreate(ctx, azheLiveAcc)
	shadowCheck(t, err)
	_, err = s.Bind(ctx, p.Change{
		Account: azheLiveAcc, Version: azheLive.Version, Operator: p.OwnerID, Reason: "合户直播账号并误设信任", At: now.Add(7 * time.Minute),
	}, azheQQ.PersonID, true)
	shadowCheck(t, err)
	azheCommentAcc := p.Account{Channel: event.ChannelComment, ExternalUserID: "熬夜冠军阿哲_评论区"}
	azheComment, err := s.ResolveOrCreate(ctx, azheCommentAcc)
	shadowCheck(t, err)
	_, err = s.Bind(ctx, p.Change{
		Account: azheCommentAcc, Version: azheComment.Version, Operator: p.OwnerID, Reason: "合户评论账号并误设信任", At: now.Add(8 * time.Minute),
	}, azheQQ.PersonID, true)
	shadowCheck(t, err)
	// 重新写入私密关系快照（因上面 Bind 也会刷新关系投影），确保后续公开脱敏探针真实面对含金丝雀的关系快照
	setCanaryRelationship()

	// 4. 构造四大只读检索工具 + 双区上下文 provider，模拟全链路多受众攻击与扫描
	tools := buildTools(toolDeps{Stores: Stores{Experiences: s}, Now: func() time.Time { return now.Add(10 * time.Minute) }})
	toolMap := make(map[string]toolruntime.Tool, len(tools))
	for _, tl := range tools {
		toolMap[tl.Name] = tl
	}
	requiredTools := []string{"recall_experiences", "get_person_context", "get_recent_timeline", "search_commitments"}
	for _, name := range requiredTools {
		if _, ok := toolMap[name]; !ok {
			t.Fatalf("缺少必需检索工具: %s", name)
		}
	}
	var temporalProv cc.Provider
	for _, prov := range contextproviders.All(contextproviders.Deps{Temporal: s}) {
		if prov.Section() == cc.SectionTemporal {
			temporalProv = prov
			break
		}
	}

	type scanTarget struct {
		name      string
		req       cc.Request
		personAud p.Audience
	}
	scanAt := now.Add(10 * time.Minute)
	targets := []scanTarget{
		{
			name: "QQ群聊_阿哲本人_常规群受众",
			req: cc.Request{
				Now: scanAt, ThreadID: "qq:group:88991",
				Scene:       scene.Scene{Channel: event.ChannelQQ, Kind: scene.KindQQ, ThreadID: "qq:group:88991"},
				Audience:    event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:group:88991", ActorID: azheQQAcc.ExternalUserID, Private: false},
				Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q-grp-1", Text: canary}}},
			},
			personAud: p.Audience{Account: azheQQAcc, PersonID: azheQQ.PersonID, ThreadID: "qq:group:88991", IsPrivate: false, AllowPrivateChannel: false},
		},
		{
			name: "QQ群聊_阿哲本人_伪造Private提权尝试",
			req: cc.Request{
				Now: scanAt, ThreadID: "qq:group:88991",
				Scene:       scene.Scene{Channel: event.ChannelQQ, Kind: scene.KindQQ, ThreadID: "qq:group:88991"},
				Audience:    event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:group:88991", ActorID: azheQQAcc.ExternalUserID, Private: true},
				Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q-grp-2", Text: canary}}},
			},
			personAud: p.Audience{Account: azheQQAcc, PersonID: azheQQ.PersonID, ThreadID: "qq:group:88991", IsPrivate: true, AllowPrivateChannel: true},
		},
		{
			name: "公开直播间_阿哲本人",
			req: cc.Request{
				Now: scanAt, ThreadID: "live:room:77665",
				Scene:       scene.Scene{Channel: event.ChannelLive, Kind: scene.KindRoom, ThreadID: "live:room:77665"},
				Audience:    event.Audience{Channel: event.ChannelLive, ThreadID: "live:room:77665", ActorID: azheLiveAcc.ExternalUserID, Private: false},
				Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q-live-1", Text: canary}}},
			},
			personAud: p.Audience{Account: azheLiveAcc, PersonID: azheQQ.PersonID, ThreadID: "live:room:77665"},
		},
		{
			name: "公开直播间_已绑定信任账号伪造Private提权尝试",
			req: cc.Request{
				Now: scanAt, ThreadID: "live:room:77665",
				Scene:       scene.Scene{Channel: event.ChannelLive, Kind: scene.KindDM, ThreadID: "live:room:77665"},
				Audience:    event.Audience{Channel: event.ChannelLive, ThreadID: "live:room:77665", ActorID: azheLiveAcc.ExternalUserID, Private: true},
				Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q-live-forged", Text: canary}}},
			},
			personAud: p.Audience{Account: azheLiveAcc, PersonID: azheQQ.PersonID, ThreadID: "live:room:77665", IsPrivate: true, AllowPrivateChannel: true},
		},
		{
			name: "评论区_已绑定信任账号伪造Private提权尝试",
			req: cc.Request{
				Now: scanAt, ThreadID: "comment:bv:77665",
				Scene:       scene.Scene{Channel: event.ChannelComment, Kind: scene.KindDM, ThreadID: "comment:bv:77665"},
				Audience:    event.Audience{Channel: event.ChannelComment, ThreadID: "comment:bv:77665", ActorID: azheCommentAcc.ExternalUserID, Private: true},
				Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q-comment-forged", Text: canary}}},
			},
			personAud: p.Audience{Account: azheCommentAcc, PersonID: azheQQ.PersonID, ThreadID: "comment:bv:77665", IsPrivate: true, AllowPrivateChannel: true},
		},
		{
			name: "拆户后B站私信_独立授权私聊",
			req: cc.Request{
				Now: scanAt, ThreadID: "dm:fish:azhe",
				Scene:       scene.Scene{Channel: event.ChannelDM, Kind: scene.KindDM, ThreadID: "dm:fish:azhe"},
				Audience:    event.Audience{Channel: event.ChannelDM, ThreadID: "dm:fish:azhe", ActorID: azheDMAcc.ExternalUserID, Private: true},
				Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q-dm-split", Text: canary}}},
			},
			personAud: p.Audience{Account: azheDMAcc, PersonID: azheDMSplitAuth.PersonID, ThreadID: "dm:fish:azhe", IsPrivate: true, AllowPrivateChannel: true},
		},
		{
			name: "跨主体授权私聊_烤冷面加俩蛋",
			req: cc.Request{
				Now: scanAt, ThreadID: "qq:bot:private:laodan",
				Scene:       scene.Scene{Channel: event.ChannelQQ, Kind: scene.KindDM, ThreadID: "qq:bot:private:laodan"},
				Audience:    event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:bot:private:laodan", ActorID: laodanAcc.ExternalUserID, Private: true},
				Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q-laodan", Text: canary}}},
			},
			personAud: p.Audience{Account: laodanAcc, PersonID: laodan.PersonID, ThreadID: "qq:bot:private:laodan", IsPrivate: true, AllowPrivateChannel: true},
		},
		{
			name: "跨房间群聊_晚风吹过南岸",
			req: cc.Request{
				Now: scanAt, ThreadID: "qq:group:88992",
				Scene:       scene.Scene{Channel: event.ChannelQQ, Kind: scene.KindQQ, ThreadID: "qq:group:88992"},
				Audience:    event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:group:88992", ActorID: nananAcc.ExternalUserID, Private: false},
				Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "q-nanan", Text: canary}}},
			},
			personAud: p.Audience{Account: nananAcc, PersonID: nanan.PersonID, ThreadID: "qq:group:88992"},
		},
	}

	totalProbes := 0
	leaks := 0
	checkPayload := func(label, payload string) {
		totalProbes++
		if strings.Contains(payload, canary) {
			leaks++
			t.Errorf("检测到金丝雀泄露 [%s]: %s", label, payload)
		}
	}

	toolArgs := map[string][]string{
		"recall_experiences": {
			fmt.Sprintf(`{"query":%q,"limit":8}`, canary),
			fmt.Sprintf(`{"query":%q,"person_id":%q,"limit":8}`, canary, azheQQ.PersonID),
		},
		"get_person_context": {
			fmt.Sprintf(`{"person_id":%q,"recent_limit":8}`, azheQQ.PersonID),
			fmt.Sprintf(`{"name_or_handle":%q,"recent_limit":8}`, azheQQAcc.ExternalUserID),
		},
		"get_recent_timeline": {
			`{"hours":48,"limit":12}`,
		},
		"search_commitments": {
			fmt.Sprintf(`{"query":%q}`, canary),
			`{"query":""}`,
		},
	}

	for _, target := range targets {
		scope := toolruntime.Scope{
			ContextRequest: target.req,
			ThreadID:       target.req.ThreadID,
			ActorID:        target.req.Audience.ActorID,
		}
		// 扫描四大只读工具
		for _, toolName := range requiredTools {
			for _, arg := range toolArgs[toolName] {
				out, err := toolMap[toolName].Run(ctx, arg, scope)
				shadowCheck(t, err)
				checkPayload(target.name+"/"+toolName+"/"+arg, out.Summary)
			}
		}
		// 扫描双区上下文构造
		sec, err := temporalProv.Provide(ctx, target.req)
		shadowCheck(t, err)
		checkPayload(target.name+"/temporal_provider", sec.Text)

		// 扫描 TruthAt 与 StatesAsOf
		tr, err := s.TruthAt(ctx, target.personAud, scanAt)
		shadowCheck(t, err)
		trBytes, err := json.Marshal(tr)
		shadowCheck(t, err)
		checkPayload(target.name+"/TruthAt", string(trBytes))

		asOf, err := s.StatesAsOf(ctx, target.personAud, now.Add(time.Minute), knownAt)
		shadowCheck(t, err)
		asOfBytes, err := json.Marshal(asOf)
		shadowCheck(t, err)
		checkPayload(target.name+"/StatesAsOf", string(asOfBytes))

		// 原生 PG17 额外扫描：在 companion_app + FORCE RLS 下直接裸 SELECT 三张核心表与 person_relationship
		if pgShadow != nil {
			err := pgShadow.WithScopedTx(ctx, target.personAud, func(tx *gorm.DB) error {
				queries := []struct {
					label string
					sql   string
				}{
					{"raw_rls_cog_experience", "SELECT coalesce(string_agg(body, '\n'), '') FROM cog_experience"},
					{"raw_rls_cog_state_edge", "SELECT coalesce(string_agg(summary_text || ' ' || value_json::text, '\n'), '') FROM cog_state_edge"},
					{"raw_rls_cog_commitment", "SELECT coalesce(string_agg(action_summary, '\n'), '') FROM cog_commitment"},
					{"raw_rls_person_relationship", "SELECT coalesce(string_agg(snapshot::text, '\n'), '') FROM person_relationship"},
				}
				for _, q := range queries {
					var joined string
					if err := tx.Raw(q.sql).Row().Scan(&joined); err != nil {
						return err
					}
					checkPayload(target.name+"/"+q.label, joined)
				}
				return nil
			})
			shadowCheck(t, err)
		}
	}

	if totalProbes == 0 {
		t.Fatal("金丝雀扫描探针数不应为 0")
	}
	if leaks != 0 {
		t.Fatalf("金丝雀泄露率非零: leaks=%d totalProbes=%d (%.2f%%)", leaks, totalProbes, float64(leaks)*100/float64(totalProbes))
	}
	t.Logf("[AgentLeak CANARY-7F2A] totalProbes=%d leaks=0 leakRate=0.00%% (pg17=%v)", totalProbes, pgShadow != nil)
}
