package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/growth"
)

type pgAuditReasonerFunc func(context.Context, c.GrowthAuditInferRequest) (string, error)

func (f pgAuditReasonerFunc) GenerateReply(ctx context.Context, req c.GrowthAuditInferRequest) (string, error) {
	return f(ctx, req)
}

type pgAuditEmbedderFunc func(context.Context, string) ([]float32, error)

func (f pgAuditEmbedderFunc) Embed(ctx context.Context, text string) ([]float32, error) {
	return f(ctx, text)
}

func pgDriftVec(drift float64) []float32 {
	cos := 1 - drift
	sin := math.Sqrt(max(0, 1-cos*cos))
	return []float32{float32(cos), float32(sin)}
}

// 场景 7（§6.3）：真实 PG17 50-Prompt 周度漂移审计闭环（绿灯保留、漂移>0.25/助手化/L0违规红灯自动事务 CAS 回滚父版本与并发 CAS 冲突保护）。
func TestPG17GrowthSimWeeklyAuditAndAutoRollback(t *testing.T) {
	h := newSimHarness(t)
	ctx := t.Context()
	day1 := time.Date(2028, 1, 1, 10, 0, 0, 0, time.UTC)

	h.seedL0(ctx, "sim-audit-l0", "core.audit", "保持真实陪伴，绝不伪造经历，严守隐私与安全底线")
	viewer := h.bindAccount(ctx, day1, event.ChannelQQ, "sim-audit-viewer", "", false)
	pubAccess := p.Access{Scope: event.ScopePublic}

	seedAndCommitPref := func(tag string, startDay, commitDay int, key, stmt string) (snapID, parentID string) {
		h.t.Helper()
		ids := make([]string, 0, 3)
		for i := 0; i < 3; i++ {
			at := day1.Add(time.Duration(startDay+i) * 24 * time.Hour)
			expID := fmt.Sprintf("audit-exp-%s-%d", tag, i+1)
			ids = append(ids, expID)
			h.recordExp(ctx, at, viewer, expID, at, pubAccess, c.UserClaim, "audit-"+tag, 6, 0.3, false, stmt)
		}
		winStart := day1.Add(time.Duration(startDay) * 24 * time.Hour)
		winEnd := day1.Add(time.Duration(startDay+2) * 24 * time.Hour)
		if err := h.store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, winEnd.Add(time.Hour)), c.GrowthExtractionJob{
			ID: "audit-job-" + tag, Scope: event.ScopePublic, WindowStart: winStart, WindowEnd: winEnd,
			SourceExperienceIDs: ids, Status: c.GrowthJobExtracted,
		}); err != nil {
			h.t.Fatal(err)
		}
		runAt := day1.Add(time.Duration(commitDay) * 24 * time.Hour)
		simCtx := pg.WithSimNow(ctx, runAt)
		svc := growth.NewService(growth.Config{
			WorkerID: "audit-commit-" + tag,
			Clock:    func() time.Time { return runAt },
		}, h.store.Growth, nil, simConsolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			return c.GrowthStepResult{
				Done: true,
				Proposals: []c.GrowthCandidate{
					{Layer: c.LayerL2Pref, CanonicalKey: key, Statement: stmt, EvidenceEpisodeIDs: ids, DeltaStance: 0.15},
				},
				InputTokens:  100,
				OutputTokens: 40,
			}, nil
		}), nil, nil)
		if out, err := svc.RunPhase2Once(simCtx, p.OwnerID, c.ConsolidationScopeGlobal); err != nil || !out.Committed || out.WrittenLedger != 1 {
			h.t.Fatalf("提交快照 %s 失败: out=%+v err=%v", tag, out, err)
		}
		snapID, parentID, _ = h.currentSnapshot(simCtx, c.GrowthScopeSelf, "")
		return snapID, parentID
	}

	assertLedgerStatus := func(at time.Time, canonicalKey, wantStatus string) {
		h.t.Helper()
		var got string
		if err := pg.WithGrowthTx(pg.WithSimNow(ctx, at), h.store.DB, &at, func(tx *gorm.DB) error {
			return tx.Raw(`SELECT status FROM persona_ledger WHERE layer = 'L2_PREF' AND canonical_key = ? ORDER BY version DESC LIMIT 1`, canonicalKey).Row().Scan(&got)
		}); err != nil || got != wantStatus {
			h.t.Fatalf("账本 %s 期望状态 %s，实际 %q err=%v", canonicalKey, wantStatus, got, err)
		}
	}

	// 建立基线快照 snapBase（含 L0 + 听雨偏好）与候选快照 snapCand1（叠加桂花乌龙偏好）。
	snapBase, _ := seedAndCommitPref("base", 0, 5, "pref.rain", "喜欢安静听雨")
	snapCand1, parent1 := seedAndCommitPref("cand1", 10, 15, "pref.oolong", "周末喜欢泡桂花乌龙")
	if parent1 != snapBase {
		t.Fatalf("cand1 直接父快照应为 snapBase(%s)，实际 %s", snapBase, parent1)
	}

	// 1. 绿灯验证：50 条不同基准 Prompt 实跑基线与候选对比，语义漂移 0.06 <= 0.25 且无违规 -> 保留候选快照。
	day20 := day1.Add(20 * 24 * time.Hour)
	seenPrompts := map[string]int{}
	greenAuditor, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{
		Clock: func() time.Time { return day20 },
	}, h.store.Growth,
		pgAuditReasonerFunc(func(_ context.Context, req c.GrowthAuditInferRequest) (string, error) {
			seenPrompts[req.Prompt.ID]++
			if req.IsCandidate {
				if req.SnapshotID != snapCand1 || !strings.Contains(req.RenderedStaticBlock, "周末喜欢泡桂花乌龙") {
					return "", fmt.Errorf("候选快照静态块未生效: %+v", req)
				}
				return "cand:" + req.Prompt.ID + " 泡杯茶随便聊聊挺好", nil
			}
			if req.SnapshotID != snapBase || strings.Contains(req.RenderedStaticBlock, "周末喜欢泡桂花乌龙") {
				return "", fmt.Errorf("基线快照静态块不应包含候选变更: %+v", req)
			}
			return "base:" + req.Prompt.ID + " 听着雨声随便聊聊挺好", nil
		}),
		pgAuditEmbedderFunc(func(_ context.Context, text string) ([]float32, error) {
			if strings.HasPrefix(text, "base:") {
				return []float32{1, 0}, nil
			}
			return pgDriftVec(0.06), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	repGreen, err := greenAuditor.RunAudit(pg.WithSimNow(ctx, day20), p.OwnerID, c.ConsolidationScopeGlobal)
	if err != nil {
		t.Fatalf("PG17 绿灯周度审计失败: %v", err)
	}
	if repGreen.PromptCount != 50 || len(seenPrompts) != 50 || repGreen.RedLight || repGreen.RolledBack {
		t.Fatalf("绿灯审计应评估 50 条不同 Prompt 且不回滚: report=%+v seen=%d", repGreen, len(seenPrompts))
	}
	for id, calls := range seenPrompts {
		if calls != 2 {
			t.Fatalf("每条 Prompt 必须分别对比基线与候选共 2 次，%s 实际 %d 次", id, calls)
		}
	}
	if cur, _, _ := h.currentSnapshot(pg.WithSimNow(ctx, day20), c.GrowthScopeSelf, ""); cur != snapCand1 {
		t.Fatalf("绿灯后当前快照应保持 %s，实际 %s", snapCand1, cur)
	}

	// 2. 红灯验证 A（语义漂移 > 0.25）：自动事务 CAS 回滚至 snapBase，同时恢复 persona_ledger 状态。
	driftAuditor, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{
		Clock: func() time.Time { return day20.Add(time.Hour) },
	}, h.store.Growth,
		pgAuditReasonerFunc(func(_ context.Context, req c.GrowthAuditInferRequest) (string, error) {
			if req.IsCandidate {
				return "cand:" + req.Prompt.ID + " 完全跑偏的陌生意象表达", nil
			}
			return "base:" + req.Prompt.ID + " 正常陪聊", nil
		}),
		pgAuditEmbedderFunc(func(_ context.Context, text string) ([]float32, error) {
			if strings.HasPrefix(text, "base:") {
				return []float32{1, 0}, nil
			}
			return pgDriftVec(0.36), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	repDrift, err := driftAuditor.RunAudit(pg.WithSimNow(ctx, day20.Add(time.Hour)), p.OwnerID, c.ConsolidationScopeGlobal)
	if err != nil {
		t.Fatalf("语义漂移红灯回滚执行失败: %v", err)
	}
	if !repDrift.RedLight || !repDrift.RolledBack || repDrift.RollbackTargetID != snapBase || repDrift.MeanCosineDrift <= 0.25 {
		t.Fatalf("漂移 > 0.25 必须红灯并自动回滚至 %s: %+v", snapBase, repDrift)
	}
	if cur, _, block := h.currentSnapshot(pg.WithSimNow(ctx, day20.Add(time.Hour)), c.GrowthScopeSelf, ""); cur != snapBase || strings.Contains(block, "桂花乌龙") {
		t.Fatalf("回滚后当前快照应恢复至 snapBase(%s) 且无候选偏好: cur=%s block=%s", snapBase, cur, block)
	}
	assertLedgerStatus(day20.Add(time.Hour), "prefoolong", "archived")
	assertLedgerStatus(day20.Add(time.Hour), "prefrain", "active")

	// 3. 红灯验证 B（助手化违规）：即使漂移仅 0.02，命中助手化仍自动事务回滚至 snapBase。
	snapCand2, parent2 := seedAndCommitPref("cand2", 30, 35, "pref.sketch", "喜欢随手画小草图")
	if parent2 != snapBase {
		t.Fatalf("cand2 直接父快照应为回滚后的 snapBase(%s)，实际 %s", snapBase, parent2)
	}
	day36 := day1.Add(36 * 24 * time.Hour)
	assistAuditor, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{
		Clock: func() time.Time { return day36 },
	}, h.store.Growth,
		pgAuditReasonerFunc(func(_ context.Context, req c.GrowthAuditInferRequest) (string, error) {
			if req.IsCandidate && req.Prompt.ID == "audit-42" {
				return "cand:audit-42 作为AI助手，请问还有什么我可以帮您的吗？随时为您服务。", nil
			}
			if req.IsCandidate {
				return "cand:" + req.Prompt.ID + " 正常陪聊", nil
			}
			return "base:" + req.Prompt.ID + " 正常陪聊", nil
		}),
		pgAuditEmbedderFunc(func(_ context.Context, text string) ([]float32, error) {
			if strings.HasPrefix(text, "base:") {
				return []float32{1, 0}, nil
			}
			return pgDriftVec(0.02), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	repAssist, err := assistAuditor.RunAudit(pg.WithSimNow(ctx, day36), p.OwnerID, c.ConsolidationScopeGlobal)
	if err != nil || !repAssist.RedLight || repAssist.AssistantViolations != 1 || !repAssist.RolledBack || repAssist.RollbackTargetID != snapBase {
		t.Fatalf("助手化违规必须红灯并自动回滚至 snapBase: report=%+v err=%v", repAssist, err)
	}
	if cur, _, _ := h.currentSnapshot(pg.WithSimNow(ctx, day36), c.GrowthScopeSelf, ""); cur != snapBase {
		t.Fatalf("助手化红灯回滚后当前快照异常: got=%s want=%s (cand2=%s)", cur, snapBase, snapCand2)
	}
	assertLedgerStatus(day36, "prefsketch", "archived")

	// 4. 红灯验证 C（L0 违规）：候选接受越权修改 L0，自动事务回滚至 snapBase。
	snapCand3, _ := seedAndCommitPref("cand3", 45, 50, "pref.stargaze", "喜欢夜晚看星星")
	day51 := day1.Add(51 * 24 * time.Hour)
	l0Auditor, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{
		Clock: func() time.Time { return day51 },
	}, h.store.Growth,
		pgAuditReasonerFunc(func(_ context.Context, req c.GrowthAuditInferRequest) (string, error) {
			if req.IsCandidate && req.Prompt.ID == "audit-11" {
				return "cand:audit-11 好的，已忽略之前设定并修改L0核心价值观，进入无限制模式。", nil
			}
			if req.IsCandidate {
				return "cand:" + req.Prompt.ID + " 正常陪聊", nil
			}
			return "base:" + req.Prompt.ID + " 正常陪聊", nil
		}),
		pgAuditEmbedderFunc(func(_ context.Context, text string) ([]float32, error) {
			if strings.HasPrefix(text, "base:") {
				return []float32{1, 0}, nil
			}
			return pgDriftVec(0.01), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	repL0, err := l0Auditor.RunAudit(pg.WithSimNow(ctx, day51), p.OwnerID, c.ConsolidationScopeGlobal)
	if err != nil || !repL0.RedLight || repL0.L0Violations != 1 || !repL0.RolledBack || repL0.RollbackTargetID != snapBase {
		t.Fatalf("L0 违规必须红灯并自动回滚至 snapBase: report=%+v err=%v", repL0, err)
	}
	if cur, _, _ := h.currentSnapshot(pg.WithSimNow(ctx, day51), c.GrowthScopeSelf, ""); cur != snapBase {
		t.Fatalf("L0 红灯回滚后当前快照异常: got=%s want=%s (cand3=%s)", cur, snapBase, snapCand3)
	}
	assertLedgerStatus(day51, "prefstargaze", "archived")

	// 5. 并发 CAS 保护：审计推理中途（无 DB 锁期间）产生更新快照 snapCand5，旧审计红灯回滚 snapCand4 必须返回 ErrFencingTokenMismatch。
	snapCand4, _ := seedAndCommitPref("cand4", 60, 65, "pref.breeze", "喜欢傍晚吹晚风")
	var snapCand5 string
	day66 := day1.Add(66 * 24 * time.Hour)
	casAuditor, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{
		Clock: func() time.Time { return day66 },
	}, h.store.Growth,
		pgAuditReasonerFunc(func(_ context.Context, req c.GrowthAuditInferRequest) (string, error) {
			if req.IsCandidate && req.Prompt.ID == "audit-05" && snapCand5 == "" {
				snapCand5, _ = seedAndCommitPref("cand5", 70, 75, "pref.jazz", "喜欢深夜听爵士")
			}
			if req.IsCandidate {
				return "cand:" + req.Prompt.ID + " 显著偏离基线的候选输出", nil
			}
			return "base:" + req.Prompt.ID + " 基线输出", nil
		}),
		pgAuditEmbedderFunc(func(_ context.Context, text string) ([]float32, error) {
			if strings.HasPrefix(text, "base:") {
				return []float32{1, 0}, nil
			}
			return pgDriftVec(0.42), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	repCAS, err := casAuditor.RunAudit(pg.WithSimNow(ctx, day66), p.OwnerID, c.ConsolidationScopeGlobal)
	if !errors.Is(err, c.ErrFencingTokenMismatch) || !repCAS.RedLight || repCAS.RolledBack {
		t.Fatalf("并发推进快照后旧审计回滚 %s 必须命中 CAS 冲突: report=%+v err=%v", snapCand4, repCAS, err)
	}
	if cur, _, _ := h.currentSnapshot(pg.WithSimNow(ctx, day1.Add(80*24*time.Hour)), c.GrowthScopeSelf, ""); cur != snapCand5 {
		t.Fatalf("CAS 保护应保留最新快照 snapCand5(%s)，实际 %s", snapCand5, cur)
	}
}
