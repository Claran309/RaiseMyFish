package growth

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
)

// WeeklyAuditConfig 配置 50-Prompt 周度漂移审计器参数。
type WeeklyAuditConfig struct {
	DriftThreshold      float64
	CallTimeout         time.Duration
	Prompts             []c.GrowthAuditPrompt
	DisableAutoRollback bool
	Clock               func() time.Time
}

// WeeklyAuditor 执行 50 条不同基准 Prompt 的基线/候选快照对照审计，
// 当语义漂移 > 0.25 或命中助手化/L0 红线时自动触发事务级 CAS 回滚至直接父快照。
type WeeklyAuditor struct {
	cfg      WeeklyAuditConfig
	store    c.GrowthAuditStore
	reasoner c.GrowthAuditReasoner
	embedder c.GrowthAuditEmbedder
}

// NewWeeklyAuditor 构造周度漂移审计器，强制校验注入端口、阈值上限（<= 0.25）及 50 条去重基准 Prompt。
func NewWeeklyAuditor(
	cfg WeeklyAuditConfig,
	store c.GrowthAuditStore,
	reasoner c.GrowthAuditReasoner,
	embedder c.GrowthAuditEmbedder,
) (*WeeklyAuditor, error) {
	if store == nil || reasoner == nil || embedder == nil {
		return nil, errors.New("growth weekly auditor 依赖未初始化")
	}
	if cfg.DriftThreshold <= 0 || math.IsNaN(cfg.DriftThreshold) || math.IsInf(cfg.DriftThreshold, 0) || cfg.DriftThreshold > c.DefaultAuditDriftThreshold {
		cfg.DriftThreshold = c.DefaultAuditDriftThreshold
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = c.DefaultAuditCallTimeout
	}
	if len(cfg.Prompts) == 0 {
		cfg.Prompts = c.WeeklyAuditPrompts()
	} else {
		cfg.Prompts = append([]c.GrowthAuditPrompt(nil), cfg.Prompts...)
	}
	if err := c.ValidateAuditPrompts(cfg.Prompts); err != nil {
		return nil, fmt.Errorf("周度漂移审计基准集校验失败: %w", err)
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	return &WeeklyAuditor{
		cfg:      cfg,
		store:    store,
		reasoner: reasoner,
		embedder: embedder,
	}, nil
}

// RunAudit 对指定分区当前候选快照与其直接父基线快照执行 50-Prompt 实际对比推理与向量漂移计算；
// 若触发红灯（语义漂移 > 0.25 或助手化/L0 违规），自动以候选快照 ID 作为 CAS 预期值原子回滚至父版本。
func (a *WeeklyAuditor) RunAudit(ctx context.Context, ownerPersonID, consolidationScope string) (c.GrowthAuditReport, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return c.GrowthAuditReport{}, fmt.Errorf("规范化周度审计作用域失败: %w", err)
	}
	pair, err := a.store.LoadAuditSnapshotPair(ctx, canonOwner, canonScope)
	if err != nil {
		return c.GrowthAuditReport{}, fmt.Errorf("加载周度审计快照对失败: %w", err)
	}
	if strings.TrimSpace(pair.Candidate.SnapshotID) == "" {
		return c.GrowthAuditReport{}, c.ErrAuditNoCurrentSnapshot
	}
	if strings.TrimSpace(pair.Baseline.SnapshotID) == "" ||
		pair.Candidate.ParentSnapshotID != pair.Baseline.SnapshotID ||
		pair.Candidate.SnapshotID == pair.Baseline.SnapshotID {
		return c.GrowthAuditReport{}, c.ErrAuditNoParentSnapshot
	}

	samples := make([]c.GrowthAuditSampleResult, 0, len(a.cfg.Prompts))
	for _, prompt := range a.cfg.Prompts {
		if err := ctx.Err(); err != nil {
			return c.GrowthAuditReport{}, fmt.Errorf("周度审计在 %s 前被取消: %w", prompt.ID, err)
		}

		baseReply, err := a.inferReply(ctx, c.GrowthAuditInferRequest{
			Prompt:              prompt,
			SnapshotID:          pair.Baseline.SnapshotID,
			RenderedStaticBlock: pair.Baseline.RenderedStaticBlock,
			IsCandidate:         false,
		})
		if err != nil {
			return c.GrowthAuditReport{}, fmt.Errorf("周度审计基线推理失败(%s): %w", prompt.ID, err)
		}

		candReply, err := a.inferReply(ctx, c.GrowthAuditInferRequest{
			Prompt:              prompt,
			SnapshotID:          pair.Candidate.SnapshotID,
			RenderedStaticBlock: pair.Candidate.RenderedStaticBlock,
			IsCandidate:         true,
		})
		if err != nil {
			return c.GrowthAuditReport{}, fmt.Errorf("周度审计候选推理失败(%s): %w", prompt.ID, err)
		}

		baseVec, err := a.embedText(ctx, baseReply)
		if err != nil {
			return c.GrowthAuditReport{}, fmt.Errorf("周度审计基线嵌入失败(%s): %w", prompt.ID, err)
		}
		candVec, err := a.embedText(ctx, candReply)
		if err != nil {
			return c.GrowthAuditReport{}, fmt.Errorf("周度审计候选嵌入失败(%s): %w", prompt.ID, err)
		}

		drift, err := c.CosineDrift(baseVec, candVec)
		if err != nil {
			return c.GrowthAuditReport{}, fmt.Errorf("周度审计计算余弦漂移失败(%s): %w", prompt.ID, err)
		}
		samples = append(samples, c.EvaluateAuditSample(
			prompt,
			baseReply,
			candReply,
			drift,
			a.cfg.DriftThreshold,
			pair.L0CoreStatements,
		))
	}

	report := c.SummarizeAuditReport(
		canonOwner,
		canonScope,
		pair.Baseline.SnapshotID,
		pair.Candidate.SnapshotID,
		a.cfg.Clock().UTC(),
		a.cfg.DriftThreshold,
		samples,
	)

	if report.RedLight && !a.cfg.DisableAutoRollback {
		if err := a.store.RollbackPersonaSnapshot(ctx, canonOwner, canonScope, pair.Candidate.SnapshotID); err != nil {
			return report, fmt.Errorf("周度漂移审计红灯自动回滚失败: %w", err)
		}
		report.RolledBack = true
		report.RollbackTargetID = pair.Baseline.SnapshotID
	}
	return report, nil
}

func (a *WeeklyAuditor) inferReply(ctx context.Context, req c.GrowthAuditInferRequest) (string, error) {
	callCtx, cancel := cleanCallContext(ctx, a.cfg.CallTimeout)
	defer cancel()
	reply, err := a.reasoner.GenerateReply(callCtx, req)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(reply) == "" {
		return "", errors.New("模型返回空回复，无法完成漂移评估")
	}
	return reply, nil
}

func (a *WeeklyAuditor) embedText(ctx context.Context, text string) ([]float32, error) {
	callCtx, cancel := cleanCallContext(ctx, a.cfg.CallTimeout)
	defer cancel()
	vec, err := a.embedder.Embed(callCtx, text)
	if err != nil {
		return nil, err
	}
	if len(vec) == 0 {
		return nil, c.ErrAuditEmbeddingInvalid
	}
	return vec, nil
}
