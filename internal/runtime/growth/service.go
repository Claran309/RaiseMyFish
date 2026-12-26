package growth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	tokens "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/id"
)

// Config 配置 GrowthService 两阶段异步引擎参数（自动钳位所有安全与预算硬上限）。
type Config struct {
	WorkerID              string
	Phase1LeaseTTL        time.Duration
	Phase2LeaseTTL        time.Duration
	HeartbeatInterval     time.Duration
	CallTimeout           time.Duration
	TotalDailyTokenBudget int64
	DailyBudgetShare      float64
	MaxRunInputTokens     int
	MaxRunOutputTokens    int
	Phase2MaxSteps        int
	Phase2BatchLimit      int
	Clock                 func() time.Time
}

// Phase1Outcome 描述单次 Phase 1 调度结果。
type Phase1Outcome struct {
	Claimed    bool
	JobID      string
	Status     c.GrowthJobStatus
	Degraded   bool
	SkippedLLM bool
	Reason     string
}

// Phase2Outcome 描述单次 Phase 2 巩固调度结果。
type Phase2Outcome struct {
	Acquired      bool
	Committed     bool
	Degraded      bool
	SkippedLLM    bool
	DeadLetter    bool
	Reason        string
	ConsumedJobs  int
	WrittenLedger int
	StepsExecuted int
}

// Service 编排 Phase 1 轻量提取与 Phase 2 跨窗口巩固。
type Service struct {
	cfg          Config
	store        c.GrowthStore
	extractor    c.GrowthExtractor
	consolidator c.GrowthConsolidator
	pressure     c.GrowthPressureChecker
	maintenance  c.GrowthMaintenanceRunner
	budget       *DailyBudgetPool
}

// NewService 构造 GrowthService 并强制收敛租约、步数与预算边界。
func NewService(
	cfg Config,
	store c.GrowthStore,
	extractor c.GrowthExtractor,
	consolidator c.GrowthConsolidator,
	pressure c.GrowthPressureChecker,
	maintenance c.GrowthMaintenanceRunner,
) *Service {
	if strings.TrimSpace(cfg.WorkerID) == "" {
		cfg.WorkerID = id.New("growth-worker")
	}
	if cfg.Phase1LeaseTTL <= 0 {
		cfg.Phase1LeaseTTL = c.DefaultPhase1LeaseTTL
	}
	if cfg.Phase2LeaseTTL <= 0 {
		cfg.Phase2LeaseTTL = c.DefaultPhase2LeaseTTL
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = c.DefaultPhase2HeartbeatInterval
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = 60 * time.Second
	}
	if cfg.TotalDailyTokenBudget <= 0 {
		cfg.TotalDailyTokenBudget = 1_000_000
	}
	if cfg.DailyBudgetShare <= 0 || cfg.DailyBudgetShare > c.DefaultGrowthDailyBudgetShare {
		cfg.DailyBudgetShare = c.DefaultGrowthDailyBudgetShare
	}
	if cfg.MaxRunInputTokens <= 0 || cfg.MaxRunInputTokens > c.DefaultPhase2MaxInputTokens {
		cfg.MaxRunInputTokens = c.DefaultPhase2MaxInputTokens
	}
	if cfg.MaxRunOutputTokens <= 0 || cfg.MaxRunOutputTokens > c.DefaultPhase2MaxOutputTokens {
		cfg.MaxRunOutputTokens = c.DefaultPhase2MaxOutputTokens
	}
	if cfg.Phase2MaxSteps <= 0 || cfg.Phase2MaxSteps > c.DefaultPhase2MaxSteps {
		cfg.Phase2MaxSteps = c.DefaultPhase2MaxSteps
	}
	if cfg.Phase2BatchLimit <= 0 {
		cfg.Phase2BatchLimit = 50
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	return &Service{
		cfg:          cfg,
		store:        store,
		extractor:    extractor,
		consolidator: consolidator,
		pressure:     pressure,
		maintenance:  maintenance,
		budget:       NewDailyBudgetPool(cfg.TotalDailyTokenBudget, cfg.DailyBudgetShare, cfg.MaxRunInputTokens, cfg.MaxRunOutputTokens),
	}
}

// Budget 返回成长服务独立预算池供观测与断言使用。
func (s *Service) Budget() *DailyBudgetPool {
	return s.budget
}

// RunPhase1Once 执行一次 Phase 1：短事务认领 -> 释放锁后执行脱敏/隔离提取 -> fencing_token CAS 写回。
func (s *Service) RunPhase1Once(ctx context.Context) (Phase1Outcome, error) {
	if s.store == nil || s.extractor == nil {
		return Phase1Outcome{}, errors.New("growth phase1 依赖未初始化")
	}
	if s.pressure != nil {
		if degrade, reason := s.pressure.ShouldDegrade(ctx); degrade {
			return s.degradePhase1(ctx, reason)
		}
	}
	now := s.cfg.Clock().UTC()
	if s.budget.Remaining(now) <= 0 {
		return s.degradePhase1(ctx, "daily_budget_exhausted")
	}

	claim, err := s.store.ClaimPhase1Job(ctx, s.cfg.WorkerID, s.cfg.Phase1LeaseTTL)
	if err != nil {
		return Phase1Outcome{}, err
	}
	if claim == nil {
		return Phase1Outcome{Reason: "no_claimable_job"}, nil
	}

	out := Phase1Outcome{Claimed: true, JobID: claim.Job.ID}
	wrapped := c.WrapUntrustedGrowthData(claim.Job.RawPayload)
	sysPrompt := c.Phase1SystemInstruction()
	estIn := tokens.EstimateTokens(sysPrompt + "\n" + wrapped)
	if err := s.budget.AllowRun(now, estIn, 0); err != nil {
		retryAt := s.cfg.Clock().UTC().Add(5 * time.Minute)
		_ = s.store.FailPhase1Job(ctx, claim.Job.ID, claim.FencingToken, claim.OwnershipToken, err.Error(), &retryAt, false)
		out.Degraded = true
		out.SkippedLLM = true
		out.Reason = "budget_exceeded"
		return out, err
	}

	// 剥离外部对话 Hook 上下文值，仅保留取消与超时语义，严禁持 DB 事务调 LLM。
	callCtx, cancel := cleanCallContext(ctx, s.cfg.CallTimeout)
	defer cancel()

	res, callErr := s.extractor.Extract(callCtx, c.GrowthExtractRequest{
		JobID:              claim.Job.ID,
		Scope:              claim.Job.Scope,
		ConsolidationScope: claim.Job.ConsolidationScope,
		SystemPrompt:       sysPrompt,
		WrappedInput:       wrapped,
		MaxInputTokens:     s.budget.MaxRunInput(),
		MaxOutputTokens:    s.budget.MaxRunOutput(),
	})
	if callErr != nil {
		return s.handlePhase1Failure(ctx, claim, callErr)
	}

	if err := s.budget.Consume(s.cfg.Clock().UTC(), res.InputTokens, res.OutputTokens, res.InputTokens, res.OutputTokens); err != nil {
		return s.handlePhase1Failure(ctx, claim, err)
	}

	normalized, err := normalizeExtractionResult(res)
	if err != nil {
		return s.handlePhase1Failure(ctx, claim, err)
	}

	if err := s.store.CompletePhase1Job(ctx, claim.Job.ID, claim.FencingToken, claim.OwnershipToken, normalized); err != nil {
		return out, err
	}
	if normalized.Status == "noop" {
		out.Status = c.GrowthJobNoop
		out.Reason = normalized.Reason
	} else {
		out.Status = c.GrowthJobExtracted
	}
	return out, nil
}

func (s *Service) degradePhase1(ctx context.Context, reason string) (Phase1Outcome, error) {
	if s.maintenance != nil {
		_ = s.maintenance.RunDeterministicMaintenance(ctx, "", c.ConsolidationScopeGlobal)
	}
	return Phase1Outcome{Degraded: true, SkippedLLM: true, Reason: reason}, nil
}

func (s *Service) handlePhase1Failure(ctx context.Context, claim *c.GrowthJobClaim, cause error) (Phase1Outcome, error) {
	delay, dead := c.NextPoisonBackoff(claim.Job.Attempts)
	var retryAt *time.Time
	if !dead {
		t := s.cfg.Clock().UTC().Add(delay)
		retryAt = &t
	}
	failErr := s.store.FailPhase1Job(ctx, claim.Job.ID, claim.FencingToken, claim.OwnershipToken, cause.Error(), retryAt, dead)
	out := Phase1Outcome{Claimed: true, JobID: claim.Job.ID, Status: c.GrowthJobFailed, Reason: cause.Error()}
	if dead {
		out.Status = c.GrowthJobDeadLetter
	}
	if errors.Is(failErr, c.ErrFencingTokenMismatch) {
		return out, failErr
	}
	return out, cause
}

// cleanCallContext 构造剥离全部父级 Context Value（外部对话 Hook/回调）的干净调用上下文，同时透传取消与超时。
func cleanCallContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	clean, cancel := context.WithTimeout(context.Background(), timeout)
	stop := context.AfterFunc(parent, cancel)
	return clean, func() {
		stop()
		cancel()
	}
}

func normalizeExtractionResult(res c.GrowthExtractionResult) (c.GrowthExtractionResult, error) {
	raw, err := json.Marshal(res)
	if err != nil {
		return c.GrowthExtractionResult{}, err
	}
	parsed, err := c.ParsePhase1ExtractionJSON(string(raw))
	if err != nil {
		return c.GrowthExtractionResult{}, err
	}
	parsed.InputTokens = res.InputTokens
	parsed.OutputTokens = res.OutputTokens
	return parsed, nil
}
