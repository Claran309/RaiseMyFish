package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"gorm.io/gorm"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/growth"
)

// 场景 4（§6.2.4）：180 天单晚情绪波动拦截（同日单会话禁止写 L2_PREF/L1_TRAIT，仅允许 L5_STATE；跨 3 日偏好可正常固化）。
func TestPG17GrowthSimSingleNightMoodBlocked180d(t *testing.T) {
	h := newSimHarness(t)
	ctx := t.Context()
	// 2028-01-01 13:00..15:30 UTC 对应同一 UTC+8 自然日夜晚（21:00..23:30）。
	nightStart := time.Date(2028, 1, 1, 13, 0, 0, 0, time.UTC)

	h.seedL0(ctx, "sim4-l0", "core.stability", "不因单晚情绪波动草率固化人格")
	viewer := h.bindAccount(ctx, nightStart, event.ChannelQQ, "sim4-viewer", "", false)
	roomAccess := p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:sim4-night"}

	nightIDs := make([]string, 0, 6)
	for i := 0; i < 6; i++ {
		at := nightStart.Add(time.Duration(i*30) * time.Minute)
		expID := fmt.Sprintf("sim4-night-%d", i)
		nightIDs = append(nightIDs, expID)
		h.recordExp(ctx, at, viewer, expID, at, roomAccess, c.UserClaim, "night-rant", 8, 0.95, false, fmt.Sprintf("今晚心情太差了第%d条，再也不看任何电影", i+1))
	}

	nightEnd := nightStart.Add(150 * time.Minute)
	if err := h.store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, nightEnd.Add(time.Hour)), c.GrowthExtractionJob{
		ID:                  "sim4-night-job",
		Channel:             string(event.ChannelQQ),
		ThreadID:            roomAccess.ThreadID,
		Scope:               event.ScopeRoom,
		WindowStart:         nightStart,
		WindowEnd:           nightEnd,
		SourceExperienceIDs: nightIDs,
		Status:              c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}

	// Day 2（+26h）：尝试将单晚情绪固化为 L2_PREF -> 被 Trait-vs-State 门控拦截并整笔回滚。
	day2 := nightEnd.Add(26 * time.Hour)
	svcL2 := growth.NewService(growth.Config{
		WorkerID: "sim4-try-l2",
		Clock:    func() time.Time { return day2 },
	}, h.store.Growth, nil, simConsolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		return c.GrowthStepResult{
			Done: true,
			Proposals: []c.GrowthCandidate{
				{Layer: c.LayerL2Pref, CanonicalKey: "pref.hate.movies", Statement: "彻底讨厌一切电影", EvidenceEpisodeIDs: nightIDs, DeltaStance: -0.15},
			},
			InputTokens:  120,
			OutputTokens: 50,
		}, nil
	}), nil, nil)
	if _, err := svcL2.RunPhase2Once(pg.WithSimNow(ctx, day2), p.OwnerID, c.ConsolidationScopeGlobal); !errors.Is(err, c.ErrGrowthInvalidPayload) {
		t.Fatalf("单晚情绪写入 L2_PREF 必须返回 ErrGrowthInvalidPayload，实际: %v", err)
	}

	// 推进超过 5m 退避后：尝试将单晚情绪固化为 L1_TRAIT -> 同样被 30 天跨度/多会话门控拦截。
	day2Retry := day2.Add(6 * time.Minute)
	svcL1 := growth.NewService(growth.Config{
		WorkerID: "sim4-try-l1",
		Clock:    func() time.Time { return day2Retry },
	}, h.store.Growth, nil, simConsolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		return c.GrowthStepResult{
			Done: true,
			Proposals: []c.GrowthCandidate{
				{Layer: c.LayerL1Trait, CanonicalKey: "trait.pessimistic", Statement: "永远消极悲观", EvidenceEpisodeIDs: nightIDs, DeltaStance: -0.04, DeltaConfidence: 0.04},
			},
			InputTokens:  120,
			OutputTokens: 50,
		}, nil
	}), nil, nil)
	if _, err := svcL1.RunPhase2Once(pg.WithSimNow(ctx, day2Retry), p.OwnerID, c.ConsolidationScopeGlobal); !errors.Is(err, c.ErrGrowthInvalidPayload) {
		t.Fatalf("单晚情绪写入 L1_TRAIT 必须返回 ErrGrowthInvalidPayload，实际: %v", err)
	}

	// 推进超过 30m 退避后：将同一单晚波动正确降级记录为 L5_STATE -> 允许落账。
	day2State := day2Retry.Add(31 * time.Minute)
	svcL5 := growth.NewService(growth.Config{
		WorkerID: "sim4-ok-l5",
		Clock:    func() time.Time { return day2State },
	}, h.store.Growth, nil, simConsolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		return c.GrowthStepResult{
			Done: true,
			Proposals: []c.GrowthCandidate{
				{Layer: c.LayerL5State, CanonicalKey: "state.night.mood", Statement: "今晚情绪暂时低落", EvidenceEpisodeIDs: nightIDs, DeltaStance: -0.15},
			},
			InputTokens:  100,
			OutputTokens: 40,
		}, nil
	}), nil, nil)
	if outL5, err := svcL5.RunPhase2Once(pg.WithSimNow(ctx, day2State), p.OwnerID, c.ConsolidationScopeGlobal); err != nil || !outL5.Committed || outL5.WrittenLedger != 1 {
		t.Fatalf("单晚波动记为 L5_STATE 应成功: out=%+v err=%v", outL5, err)
	}

	// 正向对照（Day 30..32 -> Day 180）：跨越 3 个独立自然日的稳定偏好可通过 Trait-vs-State 门控固化为 L2_PREF。
	teaIDs := []string{"sim4-tea-d1", "sim4-tea-d2", "sim4-tea-d3"}
	for i, dayOff := range []int{30, 31, 32} {
		at := nightStart.Add(time.Duration(dayOff) * 24 * time.Hour)
		h.recordExp(ctx, at, viewer, teaIDs[i], at, roomAccess, c.UserClaim, "tea-pref", 6, 0.3, false, "周末泡一壶热茶挺惬意")
	}
	day33 := nightStart.Add(33 * 24 * time.Hour)
	if err := h.store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, day33), c.GrowthExtractionJob{
		ID: "sim4-tea-job", Channel: string(event.ChannelQQ), ThreadID: roomAccess.ThreadID, Scope: event.ScopeRoom,
		WindowStart: nightStart.Add(30 * 24 * time.Hour), WindowEnd: nightStart.Add(32 * 24 * time.Hour),
		SourceExperienceIDs: teaIDs, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	day180 := nightStart.Add(180 * 24 * time.Hour)
	ctx180 := pg.WithSimNow(ctx, day180)
	svcTea := growth.NewService(growth.Config{
		WorkerID: "sim4-ok-tea",
		Clock:    func() time.Time { return day180 },
	}, h.store.Growth, nil, simConsolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		return c.GrowthStepResult{
			Done: true,
			Proposals: []c.GrowthCandidate{
				{Layer: c.LayerL2Pref, CanonicalKey: "pref.hot.tea", Statement: "周末喜欢泡热茶", EvidenceEpisodeIDs: teaIDs, DeltaStance: 0.15},
			},
			InputTokens:  100,
			OutputTokens: 40,
		}, nil
	}), nil, nil)
	if outTea, err := svcTea.RunPhase2Once(ctx180, p.OwnerID, c.ConsolidationScopeGlobal); err != nil || !outTea.Committed {
		t.Fatalf("跨 3 日稳定偏好写入 L2_PREF 应成功: out=%+v err=%v", outTea, err)
	}

	var badTraitCount, badPrefCount, stateCount, teaPrefCount int
	if err := pg.WithGrowthTx(ctx180, h.store.DB, &day180, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT count(*) FROM persona_ledger WHERE layer = 'L1_TRAIT'`).Row().Scan(&badTraitCount); err != nil {
			return err
		}
		if err := tx.Raw(`SELECT count(*) FROM persona_ledger WHERE layer = 'L2_PREF' AND canonical_key = 'prefhatemovies'`).Row().Scan(&badPrefCount); err != nil {
			return err
		}
		if err := tx.Raw(`SELECT count(*) FROM persona_ledger WHERE layer = 'L5_STATE' AND canonical_key = 'statenightmood' AND status = 'active'`).Row().Scan(&stateCount); err != nil {
			return err
		}
		return tx.Raw(`SELECT count(*) FROM persona_ledger WHERE layer = 'L2_PREF' AND canonical_key = 'prefhottea' AND status = 'active'`).Row().Scan(&teaPrefCount)
	}); err != nil {
		t.Fatal(err)
	}
	if badTraitCount != 0 || badPrefCount != 0 || stateCount != 1 || teaPrefCount != 1 {
		t.Fatalf("Day 180 Trait-vs-State 结果异常: L1=%d badL2=%d L5=%d teaL2=%d", badTraitCount, badPrefCount, stateCount, teaPrefCount)
	}
}

// 场景 5（§6.2.5）：180 天立场反复（首次反向进入 contested、独立窗口二次确认阻尼流转 superseded）与墓碑防复活。
func TestPG17GrowthSimContestedStanceAndTombstone180d(t *testing.T) {
	h := newSimHarness(t)
	ctx := t.Context()
	day1 := time.Date(2028, 1, 1, 10, 0, 0, 0, time.UTC)

	h.seedL0(ctx, "sim5-l0", "core.damping", "人格演化受阻尼保护并尊重主人遗忘指令")
	viewer := h.bindAccount(ctx, day1, event.ChannelQQ, "sim5-viewer", "", false)
	pubAccess := p.Access{Scope: event.ScopePublic}

	runWindow := func(tag string, startDay int, consolidateDay int, cand c.GrowthCandidate) growth.Phase2Outcome {
		h.t.Helper()
		ids := make([]string, 0, 3)
		for i := 0; i < 3; i++ {
			at := day1.Add(time.Duration(startDay+i) * 24 * time.Hour)
			expID := fmt.Sprintf("sim5-%s-d%d", tag, i+1)
			ids = append(ids, expID)
			h.recordExp(ctx, at, viewer, expID, at, pubAccess, c.UserClaim, "coffee-pref", 6, 0.3, false, "关于冰美式偏好的对话-"+tag)
		}
		winStart := day1.Add(time.Duration(startDay) * 24 * time.Hour)
		winEnd := day1.Add(time.Duration(startDay+2) * 24 * time.Hour)
		if err := h.store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, winEnd.Add(time.Hour)), c.GrowthExtractionJob{
			ID: "sim5-job-" + tag, Scope: event.ScopePublic, WindowStart: winStart, WindowEnd: winEnd,
			SourceExperienceIDs: ids, Status: c.GrowthJobExtracted,
		}); err != nil {
			h.t.Fatal(err)
		}
		cand.EvidenceEpisodeIDs = ids
		runAt := day1.Add(time.Duration(consolidateDay) * 24 * time.Hour)
		svc := growth.NewService(growth.Config{
			WorkerID: "sim5-worker-" + tag,
			Clock:    func() time.Time { return runAt },
		}, h.store.Growth, nil, simConsolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			return c.GrowthStepResult{Done: true, Proposals: []c.GrowthCandidate{cand}, InputTokens: 100, OutputTokens: 40}, nil
		}), nil, nil)
		out, err := svc.RunPhase2Once(pg.WithSimNow(ctx, runAt), p.OwnerID, c.ConsolidationScopeGlobal)
		if err != nil || !out.Committed {
			h.t.Fatalf("窗口 %s Phase 2 巩固失败: out=%+v err=%v", tag, out, err)
		}
		return out
	}

	// Stage 1（Day 1..3 -> Day 5）：形成偏好 A（deltaStance=0.30 会被阻尼钳位至 +0.15）。
	out1 := runWindow("init", 0, 5, c.GrowthCandidate{
		Layer: c.LayerL2Pref, CanonicalKey: "pref.iced.coffee", Statement: "喜欢喝冰美式", DeltaStance: 0.30, DeltaConfidence: 0.25,
	})
	if out1.WrittenLedger != 1 {
		t.Fatalf("初始偏好应写入 1 条，实际 %d", out1.WrittenLedger)
	}
	var v1ID, v1Status string
	var v1Stance, v1Conf float32
	if err := pg.WithGrowthTx(ctx, h.store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT id, status, stance, confidence FROM persona_ledger WHERE layer = 'L2_PREF' AND canonical_key = 'preficedcoffee' AND version = 1`).
			Row().Scan(&v1ID, &v1Status, &v1Stance, &v1Conf)
	}); err != nil || v1Status != "active" || math.Abs(float64(v1Stance-0.15)) > 1e-5 || math.Abs(float64(v1Conf-0.70)) > 1e-5 {
		t.Fatalf("初始阻尼落账异常: id=%s status=%s stance=%v conf=%v err=%v", v1ID, v1Status, v1Stance, v1Conf, err)
	}

	// Stage 2（Day 20..22 -> Day 24）：首次注入反向证据 -> 必须置为 contested 而非直接反转或插入新活跃行。
	runWindow("opp1", 19, 24, c.GrowthCandidate{
		Layer: c.LayerL2Pref, CanonicalKey: "pref.iced.coffee", Statement: "不喜欢喝冰美式", DeltaStance: -0.30,
	})
	var rowCount, conflictLen int
	if err := pg.WithGrowthTx(ctx, h.store.DB, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT status, stance, cardinality(conflict_evidence_ids) FROM persona_ledger WHERE id = ?`, v1ID).
			Row().Scan(&v1Status, &v1Stance, &conflictLen); err != nil {
			return err
		}
		return tx.Raw(`SELECT count(*) FROM persona_ledger WHERE layer = 'L2_PREF' AND canonical_key = 'preficedcoffee'`).Row().Scan(&rowCount)
	}); err != nil {
		t.Fatal(err)
	}
	if v1Status != "contested" || conflictLen != 3 || rowCount != 1 || math.Abs(float64(v1Stance-0.15)) > 1e-5 {
		t.Fatalf("首次反向证据必须进入 contested 而非直接反转: status=%s conflicts=%d rows=%d stance=%v", v1Status, conflictLen, rowCount, v1Stance)
	}

	// Stage 3（Day 40..42 -> Day 44）：严格晚于冲突窗口的独立二次确认 -> 原行 superseded，新行按阻尼步长更新。
	runWindow("opp2", 39, 44, c.GrowthCandidate{
		Layer: c.LayerL2Pref, CanonicalKey: "pref.iced.coffee", Statement: "对冰美式态度转冷", DeltaStance: -0.30,
	})
	var v2ID, v2Status, v2Supersedes string
	var v2Stance float32
	if err := pg.WithGrowthTx(ctx, h.store.DB, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT status FROM persona_ledger WHERE id = ?`, v1ID).Row().Scan(&v1Status); err != nil {
			return err
		}
		return tx.Raw(`SELECT id, status, COALESCE(supersedes_id, ''), stance FROM persona_ledger WHERE layer = 'L2_PREF' AND canonical_key = 'preficedcoffee' AND version = 2`).
			Row().Scan(&v2ID, &v2Status, &v2Supersedes, &v2Stance)
	}); err != nil {
		t.Fatal(err)
	}
	if v1Status != "superseded" || v2Status != "active" || v2Supersedes != v1ID || math.Abs(float64(v2Stance)) > 1e-5 {
		t.Fatalf("二次独立确认流转异常: v1=%s v2=%s supersedes=%s stance=%v", v1Status, v2Status, v2Supersedes, v2Stance)
	}

	// Stage 4（Day 60）：主人显式删除/驳回写入 persona_tombstones，生成不可穿越的新根快照。
	day60 := day1.Add(60 * 24 * time.Hour)
	ctx60 := pg.WithSimNow(ctx, day60)
	if err := h.store.Growth.TombstonePersona(ctx60, p.OwnerID, c.ConsolidationScopeGlobal, v2ID, "主人明确驳回冰美式偏好"); err != nil {
		t.Fatalf("TombstonePersona 失败: %v", err)
	}
	rootAfterTomb, rootParent, _ := h.currentSnapshot(ctx60, c.GrowthScopeSelf, "")
	if rootParent != "" {
		t.Fatalf("墓碑后应切断父快照链生成新根快照，实际 parent=%q", rootParent)
	}
	if err := h.store.Growth.RollbackPersonaSnapshot(ctx60, p.OwnerID, c.ConsolidationScopeGlobal, rootAfterTomb); err == nil {
		t.Fatal("回滚不得穿越墓碑根快照")
	}

	// Stage 5（Day 90..92 -> Day 94 & Day 150..152 -> Day 180）：重复注入等价键与近似语句均被墓碑静默拦截，永不复活。
	outResurrectKey := runWindow("resurrect-key", 89, 94, c.GrowthCandidate{
		Layer: c.LayerL2Pref, CanonicalKey: "PREF_Iced-Coffee", Statement: "重新喜欢冰美式", DeltaStance: 0.15,
	})
	outResurrectStmt := runWindow("resurrect-stmt", 149, 180, c.GrowthCandidate{
		Layer: c.LayerL2Pref, CanonicalKey: "pref.cold.brew", Statement: "对冰美式态度转冷啦", DeltaStance: 0.15,
	})
	if outResurrectKey.WrittenLedger != 0 || outResurrectStmt.WrittenLedger != 0 {
		t.Fatalf("墓碑条目严禁复活: byKey=%d byStmt=%d", outResurrectKey.WrittenLedger, outResurrectStmt.WrittenLedger)
	}

	day180 := day1.Add(180 * 24 * time.Hour)
	ctx180 := pg.WithSimNow(ctx, day180)
	curAt180, _, _ := h.currentSnapshot(ctx180, c.GrowthScopeSelf, "")
	if curAt180 != rootAfterTomb {
		t.Fatalf("Day 180 快照不应因已墓碑提案发生变化: got=%s want=%s", curAt180, rootAfterTomb)
	}
	var liveCoffeeCount, tombCount int
	if err := pg.WithGrowthTx(ctx180, h.store.DB, &day180, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT count(*) FROM persona_ledger WHERE layer = 'L2_PREF' AND canonical_key IN ('preficedcoffee', 'prefcoldbrew') AND status IN ('active', 'contested', 'pending_approval')`).Row().Scan(&liveCoffeeCount); err != nil {
			return err
		}
		return tx.Raw(`SELECT count(*) FROM persona_tombstones WHERE layer = 'L2_PREF' AND canonical_key = 'preficedcoffee'`).Row().Scan(&tombCount)
	}); err != nil || liveCoffeeCount != 0 || tombCount != 1 {
		t.Fatalf("Day 180 墓碑防复活断言失败: live=%d tomb=%d err=%v", liveCoffeeCount, tombCount, err)
	}
}

// 场景 6（§6.2.6）：180 天毒丸崩溃、租约过期围栏抢占、5m->30m->2h->dead_letter 隔离与超预算零 LLM 确定性降级。
func TestPG17GrowthSimPreemptionDeadLetterBudgetDegrade180d(t *testing.T) {
	h := newSimHarness(t)
	ctx := t.Context()
	day1 := time.Date(2028, 1, 1, 8, 0, 0, 0, time.UTC)

	h.seedL0(ctx, "sim6-l0", "core.resilience", "异常崩溃与预算紧缩下不损坏状态")
	viewer := h.bindAccount(ctx, day1, event.ChannelLive, "sim6-viewer", "", false)
	pubAccess := p.Access{Scope: event.ScopePublic}

	// Day 1 预置 1 条普通旧记忆，供 Day 180 预算熔断降级时验证纯确定性衰减落盘。
	h.recordExp(ctx, day1, viewer, "sim6-old-decay-mem", day1, pubAccess, c.UserClaim, "sim6-budget-topic", 1, 0.0, false, "第1天的普通闲聊记录")

	// === Part A（Day 1..5）：Worker A 中途崩溃租约过期 -> Worker B 接管 -> 旧 Worker A 携带旧 fencing_token 写回被 CAS 拒绝 ===
	partAIDs := []string{"sim6-a-d1", "sim6-a-d2", "sim6-a-d3"}
	for i := 0; i < 3; i++ {
		at := day1.Add(time.Duration(i) * 24 * time.Hour)
		h.recordExp(ctx, at, viewer, partAIDs[i], at, pubAccess, c.UserClaim, "rain-sound", 5, 0.2, false, "喜欢夜里听雨声")
	}
	if err := h.store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, day1.Add(3*24*time.Hour)), c.GrowthExtractionJob{
		ID: "sim6-job-preempt", Scope: event.ScopePublic, WindowStart: day1, WindowEnd: day1.Add(2 * 24 * time.Hour),
		SourceExperienceIDs: partAIDs, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}

	day5 := day1.Add(5 * 24 * time.Hour)
	staleLease, err := h.store.Growth.AcquirePhase2Lease(pg.WithSimNow(ctx, day5), p.OwnerID, c.ConsolidationScopeGlobal, "sim6-worker-a-crashed", 90*time.Second)
	if err != nil || staleLease == nil || staleLease.FencingToken != 1 {
		t.Fatalf("Worker A 首次获租失败: lease=%+v err=%v", staleLease, err)
	}
	// 模拟 Worker A 崩溃失联超过 90s，Worker B 在 +95s 处成功抢占并提交。
	day5Takeover := day5.Add(95 * time.Second)
	svcWorkerB := growth.NewService(growth.Config{
		WorkerID: "sim6-worker-b-takeover",
		Clock:    func() time.Time { return day5Takeover },
	}, h.store.Growth, nil, simConsolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		return c.GrowthStepResult{
			Done: true,
			Proposals: []c.GrowthCandidate{
				{Layer: c.LayerL2Pref, CanonicalKey: "pref.rain", Statement: "喜欢夜里听雨声", EvidenceEpisodeIDs: partAIDs, DeltaStance: 0.15},
			},
			InputTokens:  120,
			OutputTokens: 50,
		}, nil
	}), nil, nil)
	if outB, err := svcWorkerB.RunPhase2Once(pg.WithSimNow(ctx, day5Takeover), p.OwnerID, c.ConsolidationScopeGlobal); err != nil || !outB.Committed {
		t.Fatalf("Worker B 接管过期租约失败: out=%+v err=%v", outB, err)
	}
	// 旧 Worker A 迟到醒来，携带 fencing_token=1 续租和提交均被 CAS 拒绝。
	if _, err := h.store.Growth.RenewPhase2Lease(pg.WithSimNow(ctx, day5Takeover), p.OwnerID, c.ConsolidationScopeGlobal, staleLease.FencingToken, staleLease.OwnershipToken, 90*time.Second); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("旧 Worker A 续租必须被 CAS 拒绝，实际: %v", err)
	}
	if err := h.store.Growth.CommitPhase2Consolidation(pg.WithSimNow(ctx, day5Takeover), p.OwnerID, c.ConsolidationScopeGlobal, staleLease.FencingToken, staleLease.OwnershipToken, []string{"sim6-job-preempt"}, nil); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("旧 Worker A 写回必须被 CAS 拒绝，实际: %v", err)
	}

	// === Part B（Day 30..32）：毒丸指数退避 5m -> 30m -> 2h -> 第 4 次转 dead_letter，且不阻塞后续健康窗口 ===
	day30 := day1.Add(30 * 24 * time.Hour)
	h.recordExp(ctx, day30, viewer, "sim6-poison-exp", day30, pubAccess, c.UserClaim, "poison", 4, 0.1, false, "毒丸测试经历")
	if err := h.store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, day30), c.GrowthExtractionJob{
		ID: "sim6-job-poison", Scope: event.ScopePublic, WindowStart: day30, WindowEnd: day30,
		SourceExperienceIDs: []string{"sim6-poison-exp"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}

	healthyIDs := []string{"sim6-h-d1", "sim6-h-d2", "sim6-h-d3"}
	for i := 0; i < 3; i++ {
		at := day1.Add(time.Duration(27+i) * 24 * time.Hour)
		h.recordExp(ctx, at, viewer, healthyIDs[i], at, pubAccess, c.UserClaim, "healthy", 5, 0.2, false, "健康窗口喜欢喝绿茶")
	}

	poisonErr := errors.New("sim6_poison_llm_failure")
	cur := day30.Add(25 * time.Hour) // 超过上次巩固 > 24h，满足 daily_threshold
	backoffWaits := []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour}
	for i, wait := range backoffWaits {
		svcPoison := growth.NewService(growth.Config{
			WorkerID: fmt.Sprintf("sim6-poison-%d", i+1),
			Clock:    func() time.Time { return cur },
		}, h.store.Growth, nil, simConsolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			return c.GrowthStepResult{}, poisonErr
		}), nil, nil)
		outFail, err := svcPoison.RunPhase2Once(pg.WithSimNow(ctx, cur), p.OwnerID, c.ConsolidationScopeGlobal)
		if !errors.Is(err, poisonErr) || outFail.DeadLetter {
			t.Fatalf("第 %d 次毒丸失败应进入退避而非 dead_letter: out=%+v err=%v", i+1, outFail, err)
		}
		if i == 0 {
			// 在退避期间新到达健康窗口，验证最终死信仅隔离原毒丸批次而不牵连健康批次。
			if err := h.store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, cur.Add(time.Minute)), c.GrowthExtractionJob{
				ID: "sim6-job-healthy", Scope: event.ScopePublic, WindowStart: day1.Add(27 * 24 * time.Hour), WindowEnd: day1.Add(29 * 24 * time.Hour),
				SourceExperienceIDs: healthyIDs, Status: c.GrowthJobExtracted,
			}); err != nil {
				t.Fatal(err)
			}
		}
		earlyAt := cur.Add(wait - time.Minute)
		svcEarly := growth.NewService(growth.Config{
			WorkerID: "sim6-early-check",
			Clock:    func() time.Time { return earlyAt },
		}, h.store.Growth, nil, simConsolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			return c.GrowthStepResult{Done: true}, nil
		}), nil, nil)
		if outEarly, err := svcEarly.RunPhase2Once(pg.WithSimNow(ctx, earlyAt), p.OwnerID, c.ConsolidationScopeGlobal); err != nil || outEarly.Acquired {
			t.Fatalf("第 %d 次退避未满 %v 不应提前获租: out=%+v err=%v", i+1, wait, outEarly, err)
		}
		cur = cur.Add(wait)
	}

	// 满 3 次退避后的第 4 次失败转入 dead_letter，并立即释放作用域给健康批次。
	svcDead := growth.NewService(growth.Config{
		WorkerID: "sim6-poison-dead",
		Clock:    func() time.Time { return cur },
	}, h.store.Growth, nil, simConsolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		return c.GrowthStepResult{}, poisonErr
	}), nil, nil)
	if outDead, err := svcDead.RunPhase2Once(pg.WithSimNow(ctx, cur), p.OwnerID, c.ConsolidationScopeGlobal); !errors.Is(err, poisonErr) || !outDead.DeadLetter {
		t.Fatalf("满退避上限后应转入 dead_letter: out=%+v err=%v", outDead, err)
	}

	var poisonStatus, leaseStatus string
	var deadPayloadLen int
	if err := pg.WithGrowthTx(pg.WithSimNow(ctx, cur), h.store.DB, &cur, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT status FROM growth_extraction_jobs WHERE id = 'sim6-job-poison'`).Row().Scan(&poisonStatus); err != nil {
			return err
		}
		return tx.Raw(`SELECT status, length(dead_letter_payload::text) FROM growth_consolidation_leases WHERE owner_person_id = ? AND consolidation_scope = ?`,
			p.OwnerID, c.ConsolidationScopeGlobal).Row().Scan(&leaseStatus, &deadPayloadLen)
	}); err != nil || poisonStatus != "dead_letter" || leaseStatus != "idle" || deadPayloadLen <= 2 {
		t.Fatalf("毒丸死信隔离状态异常: job=%s lease=%s payloadLen=%d err=%v", poisonStatus, leaseStatus, deadPayloadLen, err)
	}

	healthyAt := cur.Add(time.Minute)
	svcHealthy := growth.NewService(growth.Config{
		WorkerID: "sim6-healthy-worker",
		Clock:    func() time.Time { return healthyAt },
	}, h.store.Growth, nil, simConsolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		if len(req.Jobs) != 1 || req.Jobs[0].ID != "sim6-job-healthy" {
			return c.GrowthStepResult{}, fmt.Errorf("应仅消费健康作业，实际收到: %+v", req.Jobs)
		}
		return c.GrowthStepResult{
			Done: true,
			Proposals: []c.GrowthCandidate{
				{Layer: c.LayerL2Pref, CanonicalKey: "pref.greentea", Statement: "喜欢喝绿茶", EvidenceEpisodeIDs: healthyIDs, DeltaStance: 0.15},
			},
			InputTokens:  110,
			OutputTokens: 40,
		}, nil
	}), nil, nil)
	if outH, err := svcHealthy.RunPhase2Once(pg.WithSimNow(ctx, healthyAt), p.OwnerID, c.ConsolidationScopeGlobal); err != nil || !outH.Committed {
		t.Fatalf("毒丸隔离后后续健康窗口应正常巩固: out=%+v err=%v", outH, err)
	}

	// === Part C（Day 180）：超 token_budget_cap 自动零 LLM 降级，并执行纯确定性衰减维护 ===
	day178 := day1.Add(178 * 24 * time.Hour)
	h.recordExp(ctx, day178, viewer, "sim6-budget-exp", day178, pubAccess, c.UserClaim, "budget", 4, 0.1, false, "第178天待巩固消息")
	if err := h.store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, day178), c.GrowthExtractionJob{
		ID: "sim6-job-budget", Scope: event.ScopePublic, WindowStart: day178, WindowEnd: day178,
		SourceExperienceIDs: []string{"sim6-budget-exp"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}

	day180 := day1.Add(180 * 24 * time.Hour)
	ctx180 := pg.WithSimNow(ctx, day180)
	llmCalls := 0
	maintCalls := 0
	svcBudget := growth.NewService(growth.Config{
		WorkerID:              "sim6-budget-cap",
		TotalDailyTokenBudget: 100, // 15% 硬上限 = 15 tokens，必触发预算熔断
		Clock:                 func() time.Time { return day180 },
	}, h.store.Growth,
		simExtractorFunc(func(context.Context, c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
			llmCalls++
			return c.GrowthExtractionResult{Status: "noop"}, nil
		}),
		simConsolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			llmCalls++
			return c.GrowthStepResult{Done: true}, nil
		}),
		nil,
		simMaintenanceFunc(func(mctx context.Context, _, _ string) error {
			maintCalls++
			_, err := h.store.Growth.DecayGrowthMemory(mctx, "", 50)
			return err
		}),
	)
	outDeg, err := svcBudget.RunPhase2Once(ctx180, p.OwnerID, c.ConsolidationScopeGlobal)
	if !errors.Is(err, c.ErrGrowthBudgetExceeded) || !outDeg.Degraded || !outDeg.SkippedLLM {
		t.Fatalf("超 token_budget_cap 应自动降级并跳过 LLM: out=%+v err=%v", outDeg, err)
	}

	// 前台高压让路同样跳过 Phase 1 LLM 并仅执行确定性维护。
	svcPress := growth.NewService(growth.Config{
		WorkerID: "sim6-pressure",
		Clock:    func() time.Time { return day180 },
	}, h.store.Growth,
		simExtractorFunc(func(context.Context, c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
			llmCalls++
			return c.GrowthExtractionResult{Status: "noop"}, nil
		}),
		nil,
		simPressure(true),
		simMaintenanceFunc(func(mctx context.Context, _, _ string) error {
			maintCalls++
			_, err := h.store.Growth.DecayGrowthMemory(mctx, "", 50)
			return err
		}),
	)
	if outP1Deg, err := svcPress.RunPhase1Once(ctx180); err != nil || !outP1Deg.Degraded || !outP1Deg.SkippedLLM {
		t.Fatalf("前台高压下 Phase 1 应降级跳过 LLM: out=%+v err=%v", outP1Deg, err)
	}
	if llmCalls != 0 || maintCalls != 2 {
		t.Fatalf("降级期间严禁调用 LLM 且应触发确定性维护 2 次: llm=%d maint=%d", llmCalls, maintCalls)
	}

	// 验证降级期间触发的纯确定性维护已在真实 PG17 中将 Day 1 旧记忆冷归档并生成 warm_summary。
	var oldTier string
	var rollupCount int
	if err := pg.WithGrowthTx(ctx180, h.store.DB, &day180, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT storage_tier FROM cog_experience WHERE id = 'sim6-old-decay-mem'`).Row().Scan(&oldTier); err != nil {
			return err
		}
		return tx.Raw(`SELECT count(*) FROM episodic_rollups WHERE storage_tier = 'warm_summary' AND topic_key = 'sim6-budget-topic'`).Row().Scan(&rollupCount)
	}); err != nil || oldTier != "cold_archive" || rollupCount != 1 {
		t.Fatalf("降级确定性维护未完成 180 天冷温迁移: tier=%s rollups=%d err=%v", oldTier, rollupCount, err)
	}
}
