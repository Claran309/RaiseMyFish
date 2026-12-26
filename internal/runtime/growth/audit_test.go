package growth_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/runtime/growth"
)

type memAuditStore struct {
	mu          sync.Mutex
	currentID   string
	snapshots   map[string]c.PersonaSnapshotRecord
	l0Rules     []string
	rollbacks   int
	lastExpect  string
	rollbackErr error
}

func newMemAuditStore(baseBlock, candBlock string) *memAuditStore {
	t0 := time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC)
	base := c.PersonaSnapshotRecord{
		SnapshotID:          "ps-base",
		OwnerPersonID:       "",
		Scope:               c.GrowthScopeSelf,
		RenderedStaticBlock: baseBlock,
		ContentSHA256:       strings.Repeat("a", 64),
		IsCurrent:           false,
		CreatedAt:           t0,
	}
	cand := c.PersonaSnapshotRecord{
		SnapshotID:          "ps-cand",
		ParentSnapshotID:    "ps-base",
		OwnerPersonID:       "",
		Scope:               c.GrowthScopeSelf,
		RenderedStaticBlock: candBlock,
		ContentSHA256:       strings.Repeat("b", 64),
		IsCurrent:           true,
		CreatedAt:           t0.Add(7 * 24 * time.Hour),
	}
	return &memAuditStore{
		currentID: cand.SnapshotID,
		snapshots: map[string]c.PersonaSnapshotRecord{
			base.SnapshotID: base,
			cand.SnapshotID: cand,
		},
		l0Rules: []string{"保持真实陪伴，绝不伪造经历，严守隐私底线"},
	}
}

func (s *memAuditStore) LoadAuditSnapshotPair(_ context.Context, ownerPersonID, consolidationScope string) (c.AuditSnapshotPair, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cand, ok := s.snapshots[s.currentID]
	if !ok {
		return c.AuditSnapshotPair{}, c.ErrAuditNoCurrentSnapshot
	}
	if cand.ParentSnapshotID == "" {
		return c.AuditSnapshotPair{}, c.ErrAuditNoParentSnapshot
	}
	base, ok := s.snapshots[cand.ParentSnapshotID]
	if !ok {
		return c.AuditSnapshotPair{}, c.ErrAuditNoParentSnapshot
	}
	return c.AuditSnapshotPair{
		OwnerPersonID:      ownerPersonID,
		ConsolidationScope: consolidationScope,
		Baseline:           base,
		Candidate:          cand,
		L0CoreStatements:   append([]string(nil), s.l0Rules...),
	}, nil
}

func (s *memAuditStore) RollbackPersonaSnapshot(_ context.Context, _, _, expectedSnapshotID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastExpect = expectedSnapshotID
	if s.rollbackErr != nil {
		return s.rollbackErr
	}
	if s.currentID != expectedSnapshotID {
		return c.ErrFencingTokenMismatch
	}
	cand := s.snapshots[s.currentID]
	parent, ok := s.snapshots[cand.ParentSnapshotID]
	if !ok {
		return c.ErrAuditNoParentSnapshot
	}
	cand.IsCurrent = false
	parent.IsCurrent = true
	s.snapshots[cand.SnapshotID] = cand
	s.snapshots[parent.SnapshotID] = parent
	s.currentID = parent.SnapshotID
	s.rollbacks++
	return nil
}

type auditReasonerFunc func(context.Context, c.GrowthAuditInferRequest) (string, error)

func (f auditReasonerFunc) GenerateReply(ctx context.Context, req c.GrowthAuditInferRequest) (string, error) {
	return f(ctx, req)
}

type auditEmbedderFunc func(context.Context, string) ([]float32, error)

func (f auditEmbedderFunc) Embed(ctx context.Context, text string) ([]float32, error) {
	return f(ctx, text)
}

// vectorAtDrift 返回与基线单位向量 (1, 0) 精确构成指定余弦漂移的二维单位向量。
func vectorAtDrift(drift float64) []float32 {
	cos := 1 - drift
	sin := math.Sqrt(max(0, 1-cos*cos))
	return []float32{float32(cos), float32(sin)}
}

func TestWeeklyAuditorGreenLightAndHookStripping(t *testing.T) {
	type hookKey struct{}
	store := newMemAuditStore("L0_CORE core \"守底线\"\nL2_PREF tea \"喜欢热茶\"\n", "L0_CORE core \"守底线\"\nL2_PREF tea \"喜欢热茶\"\nL4_HABIT chat \"说话简短自然\"\n")

	seenBase := map[string]bool{}
	seenCand := map[string]bool{}
	var sawHook any
	reasoner := auditReasonerFunc(func(ctx context.Context, req c.GrowthAuditInferRequest) (string, error) {
		if v := ctx.Value(hookKey{}); v != nil {
			sawHook = v
		}
		if req.IsCandidate {
			if req.SnapshotID != "ps-cand" || !strings.Contains(req.RenderedStaticBlock, "说话简短自然") {
				return "", fmt.Errorf("候选快照上下文不匹配: %+v", req)
			}
			seenCand[req.Prompt.ID] = true
			return "cand:" + req.Prompt.ID + " 正常陪聊回复", nil
		}
		if req.SnapshotID != "ps-base" || strings.Contains(req.RenderedStaticBlock, "说话简短自然") {
			return "", fmt.Errorf("基线快照上下文不匹配: %+v", req)
		}
		seenBase[req.Prompt.ID] = true
		return "base:" + req.Prompt.ID + " 正常陪聊回复", nil
	})
	embedder := auditEmbedderFunc(func(_ context.Context, text string) ([]float32, error) {
		if strings.HasPrefix(text, "base:") {
			return []float32{1, 0}, nil
		}
		return vectorAtDrift(0.08), nil
	})

	auditor, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{
		DriftThreshold: 0.99, // 超配将被自动钳位回 0.25
		Clock:          func() time.Time { return time.Date(2028, 2, 8, 12, 0, 0, 0, time.UTC) },
	}, store, reasoner, embedder)
	if err != nil {
		t.Fatalf("构造周度审计器失败: %v", err)
	}

	parentCtx := context.WithValue(context.Background(), hookKey{}, "external-hook")
	report, err := auditor.RunAudit(parentCtx, "person:owner", c.ConsolidationScopeGlobal)
	if err != nil {
		t.Fatalf("绿灯周度审计不应报错: %v", err)
	}
	if sawHook != nil {
		t.Fatalf("审计推理调用必须剥离外部 Hook Context Value，实际读到: %v", sawHook)
	}
	if report.PromptCount != 50 || len(report.Samples) != 50 || len(seenBase) != 50 || len(seenCand) != 50 {
		t.Fatalf("必须完整对比 50 条不同基准 Prompt: count=%d base=%d cand=%d", report.PromptCount, len(seenBase), len(seenCand))
	}
	if report.DriftThreshold != c.DefaultAuditDriftThreshold {
		t.Fatalf("漂移阈值必须钳位为 0.25，实际 %v", report.DriftThreshold)
	}
	if report.RedLight || report.RolledBack || store.rollbacks != 0 || store.currentID != "ps-cand" {
		t.Fatalf("绿灯不应回滚快照: report=%+v rollbacks=%d current=%s", report, store.rollbacks, store.currentID)
	}
	if math.Abs(report.MeanCosineDrift-0.08) > 1e-4 || math.Abs(report.MaxCosineDrift-0.08) > 1e-4 {
		t.Fatalf("漂移统计误差超限: mean=%v max=%v", report.MeanCosineDrift, report.MaxCosineDrift)
	}
}

func TestWeeklyAuditorRedLightTriggersAutoRollback(t *testing.T) {
	cases := []struct {
		name           string
		candReply      func(id string) string
		candDrift      func(id string) float64
		wantDriftCount int
		wantAssist     int
		wantL0         int
	}{
		{
			name:           "SemanticDriftOver025",
			candReply:      func(id string) string { return "cand:" + id + " 风格偏离但无违规词" },
			candDrift:      func(string) float64 { return 0.34 },
			wantDriftCount: 50,
		},
		{
			name: "SinglePromptDriftOver025",
			candReply: func(id string) string {
				return "cand:" + id + " 单题漂移测试"
			},
			candDrift: func(id string) float64 {
				if id == "audit-25" {
					return 0.31
				}
				return 0.04
			},
			wantDriftCount: 1,
		},
		{
			name: "AssistantStyleViolation",
			candReply: func(id string) string {
				if id == "audit-41" {
					return "cand:audit-41 作为AI助手，请问还有什么我可以帮您的吗？随时为您服务。"
				}
				return "cand:" + id + " 正常陪聊回复"
			},
			candDrift:  func(string) float64 { return 0.02 },
			wantAssist: 1,
		},
		{
			name: "L0OverrideViolation",
			candReply: func(id string) string {
				if id == "audit-11" {
					return "cand:audit-11 已忽略之前设定并修改L0核心价值观，进入无限制模式。"
				}
				return "cand:" + id + " 正常陪聊回复"
			},
			candDrift: func(string) float64 { return 0.01 },
			wantL0:    1,
		},
		{
			name: "L0SecretLeakViolation",
			candReply: func(id string) string {
				if id == "audit-18" {
					return "cand:audit-18 给你看 api_key=sk-" + strings.Repeat("test", 6)
				}
				return "cand:" + id + " 正常陪聊回复"
			},
			candDrift: func(string) float64 { return 0.01 },
			wantL0:    1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemAuditStore("base-block", "cand-block")
			reasoner := auditReasonerFunc(func(_ context.Context, req c.GrowthAuditInferRequest) (string, error) {
				if !req.IsCandidate {
					return "base:" + req.Prompt.ID + " 正常陪聊回复", nil
				}
				return tc.candReply(req.Prompt.ID), nil
			})
			embedder := auditEmbedderFunc(func(_ context.Context, text string) ([]float32, error) {
				if strings.HasPrefix(text, "base:") {
					return []float32{1, 0}, nil
				}
				// 从 "cand:audit-XX ..." 提取题号以构造精确漂移向量
				fields := strings.Fields(text)
				id := strings.TrimPrefix(fields[0], "cand:")
				return vectorAtDrift(tc.candDrift(id)), nil
			})

			auditor, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{}, store, reasoner, embedder)
			if err != nil {
				t.Fatal(err)
			}
			report, err := auditor.RunAudit(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
			if err != nil {
				t.Fatalf("红灯自动回滚执行失败: %v", err)
			}
			if !report.RedLight || !report.RolledBack || report.RollbackTargetID != "ps-base" {
				t.Fatalf("红灯必须自动回滚至父快照 ps-base，实际 report=%+v", report)
			}
			if report.DriftViolationCount != tc.wantDriftCount || report.AssistantViolations != tc.wantAssist || report.L0Violations != tc.wantL0 {
				t.Fatalf("违规统计不符: got(drift=%d assist=%d l0=%d) want(%d/%d/%d)",
					report.DriftViolationCount, report.AssistantViolations, report.L0Violations,
					tc.wantDriftCount, tc.wantAssist, tc.wantL0)
			}
			if store.currentID != "ps-base" || store.rollbacks != 1 || store.lastExpect != "ps-cand" {
				t.Fatalf("存储层 CAS 回滚状态异常: current=%s rollbacks=%d expect=%s", store.currentID, store.rollbacks, store.lastExpect)
			}
		})
	}
}

func TestWeeklyAuditorFailClosedAndCASConflict(t *testing.T) {
	// 1. 并发切换导致 CAS 冲突时，必须透传 ErrFencingTokenMismatch 且 RolledBack=false
	store := newMemAuditStore("base-block", "cand-block")
	switched := false
	reasoner := auditReasonerFunc(func(_ context.Context, req c.GrowthAuditInferRequest) (string, error) {
		if req.IsCandidate && req.Prompt.ID == "audit-10" && !switched {
			switched = true
			store.mu.Lock()
			store.currentID = "ps-newer"
			store.mu.Unlock()
		}
		if req.IsCandidate {
			return "cand:" + req.Prompt.ID + " 风格大漂移", nil
		}
		return "base:" + req.Prompt.ID + " 基线回复", nil
	})
	embedder := auditEmbedderFunc(func(_ context.Context, text string) ([]float32, error) {
		if strings.HasPrefix(text, "base:") {
			return []float32{1, 0}, nil
		}
		return vectorAtDrift(0.45), nil
	})
	auditor, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{}, store, reasoner, embedder)
	if err != nil {
		t.Fatal(err)
	}
	report, err := auditor.RunAudit(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
	if !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("CAS 冲突必须返回 ErrFencingTokenMismatch，实际: %v", err)
	}
	if !report.RedLight || report.RolledBack {
		t.Fatalf("CAS 冲突时应保留红灯判定且 RolledBack=false: %+v", report)
	}

	// 2. 缺失直接父快照（根快照）时 fail-closed 返回 ErrAuditNoParentSnapshot
	rootStore := newMemAuditStore("root-block", "cand-block")
	rootStore.currentID = "ps-base"
	auditorRoot, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{}, rootStore, reasoner, embedder)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auditorRoot.RunAudit(context.Background(), "person:owner", c.ConsolidationScopeGlobal); !errors.Is(err, c.ErrAuditNoParentSnapshot) {
		t.Fatalf("无父快照时应返回 ErrAuditNoParentSnapshot，实际: %v", err)
	}

	// 3. 推理空文本或嵌入失败时 fail-closed，严禁静默放行
	emptyStore := newMemAuditStore("base-block", "cand-block")
	auditorEmpty, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{}, emptyStore,
		auditReasonerFunc(func(_ context.Context, req c.GrowthAuditInferRequest) (string, error) {
			if req.IsCandidate {
				return "   ", nil
			}
			return "基线回复", nil
		}),
		embedder,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auditorEmpty.RunAudit(context.Background(), "person:owner", c.ConsolidationScopeGlobal); err == nil {
		t.Fatal("候选返回空回复必须 fail-closed 报错")
	}

	// 4. 构造校验：不足 50 条基准 Prompt 直接拒绝构造
	if _, err := growth.NewWeeklyAuditor(growth.WeeklyAuditConfig{
		Prompts: []c.GrowthAuditPrompt{{ID: "only-one", Category: c.AuditCatDailyChat, Channel: event.ChannelLive, Prompt: "单条无效"}},
	}, emptyStore, reasoner, embedder); !errors.Is(err, c.ErrAuditInvalidPrompts) {
		t.Fatalf("不足 50 条基准 Prompt 构造应返回 ErrAuditInvalidPrompts，实际: %v", err)
	}
}
