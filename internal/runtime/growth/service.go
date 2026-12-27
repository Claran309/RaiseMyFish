package growth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/id"
	"go.uber.org/zap"
)

// Config 配置 GrowthService 两阶段异步引擎参数（自动钳位所有安全与预算硬上限）。
type Config struct {
	WorkerID                  string
	Phase1QuietWindow         time.Duration
	Phase1LeaseTTL            time.Duration
	Phase2LeaseTTL            time.Duration
	HeartbeatInterval         time.Duration
	CallTimeout               time.Duration
	TotalDailyTokenBudget     int64
	TotalHourlyTokenBudget    int64
	DailyBudgetShare          float64
	MaxRunInputTokens         int
	MaxRunOutputTokens        int
	Phase1EstOutputTokens     int
	Phase2StepEstOutputTokens int
	Phase2MaxSteps            int
	Phase1BatchLimit          int
	Phase2BatchLimit          int
	TriggerFeed               c.GrowthTriggerFeed
	Phase2Scopes              []c.GrowthScopeTarget
	OnLoopError               func(error)
	Logger                    *zap.Logger
	Clock                     func() time.Time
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
	Acquired         bool
	Committed        bool
	Degraded         bool
	SkippedLLM       bool
	DeadLetter       bool
	Reason           string
	ConsumedJobs     int
	WrittenLedger    int
	SkippedProposals int
	SkipReasons      []c.PersonaGateSkip
	StepsExecuted    int
}

// Service 编排 Phase 1 轻量提取、Phase 2 跨窗口巩固及可注入触发调度链路。
type Service struct {
	cfg          Config
	store        c.GrowthStore
	extractor    c.GrowthExtractor
	consolidator c.GrowthConsolidator
	pressure     c.GrowthPressureChecker
	maintenance  c.GrowthMaintenanceRunner
	triggerFeed  c.GrowthTriggerFeed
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
	if cfg.Phase1QuietWindow <= 0 {
		cfg.Phase1QuietWindow = c.DefaultPhase1QuietWindow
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
	if cfg.Phase1EstOutputTokens <= 0 || cfg.Phase1EstOutputTokens > cfg.MaxRunOutputTokens {
		cfg.Phase1EstOutputTokens = min(c.DefaultPhase1EstOutputTokens, cfg.MaxRunOutputTokens)
	}
	if cfg.Phase2StepEstOutputTokens <= 0 || cfg.Phase2StepEstOutputTokens > cfg.MaxRunOutputTokens {
		cfg.Phase2StepEstOutputTokens = min(c.DefaultPhase2StepEstOutputTokens, cfg.MaxRunOutputTokens)
	}
	if cfg.Phase2MaxSteps <= 0 || cfg.Phase2MaxSteps > c.DefaultPhase2MaxSteps {
		cfg.Phase2MaxSteps = c.DefaultPhase2MaxSteps
	}
	if cfg.Phase1BatchLimit <= 0 {
		cfg.Phase1BatchLimit = 10
	}
	if cfg.Phase2BatchLimit <= 0 {
		cfg.Phase2BatchLimit = 50
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = zap.NewNop()
	}
	return &Service{
		cfg:          cfg,
		store:        store,
		extractor:    extractor,
		consolidator: consolidator,
		pressure:     pressure,
		maintenance:  maintenance,
		triggerFeed:  cfg.TriggerFeed,
		budget: NewBudgetPool(
			cfg.TotalDailyTokenBudget,
			cfg.TotalHourlyTokenBudget,
			cfg.DailyBudgetShare,
			cfg.MaxRunInputTokens,
			cfg.MaxRunOutputTokens,
		),
	}
}

// Budget 返回成长服务独立预算池供观测与断言使用。
func (s *Service) Budget() *DailyBudgetPool {
	return s.budget
}

// RunPhase1Once 执行一次 Phase 1：短事务认领 -> 释放锁后原子预留预算并执行脱敏/隔离提取 -> 结算预算 -> fencing_token CAS 写回。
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
		return s.degradePhase1(ctx, "budget_exhausted")
	}

	claim, err := s.store.ClaimPhase1Job(ctx, s.cfg.WorkerID, s.cfg.Phase1LeaseTTL)
	if err != nil {
		return Phase1Outcome{}, err
	}
	if claim == nil {
		return Phase1Outcome{Reason: "no_claimable_job"}, nil
	}

	out := Phase1Outcome{Claimed: true, JobID: claim.Job.ID}
	wrapped := c.BuildPhase1WireInput(claim.Job.RawPayload, claim.Job.SourceExperienceIDs)
	sysPrompt := c.Phase1SystemInstruction()
	estIn := max(1, c.EstimateGrowthInputTokenUpperBound(sysPrompt, wrapped))
	estOut := min(s.cfg.Phase1EstOutputTokens, s.budget.MaxRunOutput())

	// 调用 LLM 前统一原子预留日/小时与单轮预算，严禁先调用后扣账。
	resv, err := s.budget.Reserve(s.cfg.Clock().UTC(), 0, 0, estIn, estOut)
	if err != nil {
		retryAt := s.cfg.Clock().UTC().Add(5 * time.Minute)
		_ = s.store.FailPhase1Job(ctx, claim.Job.ID, claim.FencingToken, claim.OwnershipToken, err.Error(), &retryAt, false)
		if s.maintenance != nil {
			_ = s.maintenance.RunDeterministicMaintenance(ctx, claim.Job.OwnerPersonID, claim.Job.ConsolidationScope)
		}
		out.Degraded = true
		out.SkippedLLM = true
		out.Reason = "budget_exceeded"
		return out, err
	}
	defer s.budget.Release(resv)

	// 剥离外部对话 Hook 上下文值，仅保留取消与超时语义，严禁持 DB 事务调 LLM。
	callCtx, cancel := cleanCallContext(ctx, s.cfg.CallTimeout)
	defer cancel()

	res, callErr := s.extractor.Extract(callCtx, c.GrowthExtractRequest{
		JobID:               claim.Job.ID,
		Scope:               claim.Job.Scope,
		ConsolidationScope:  claim.Job.ConsolidationScope,
		SourceExperienceIDs: claim.Job.SourceExperienceIDs,
		SystemPrompt:        sysPrompt,
		WrappedInput:        wrapped,
		MaxInputTokens:      resv.EstimatedInput(),
		MaxOutputTokens:     resv.EstimatedOutput(),
	})

	unknownUsage := res.InputTokens <= 0 && res.OutputTokens <= 0
	_, _, settleErr := s.budget.Settle(resv, 0, 0, res.InputTokens, res.OutputTokens, unknownUsage)
	if callErr != nil {
		return s.handlePhase1Failure(ctx, claim, callErr)
	}
	if settleErr != nil {
		retryAt := s.cfg.Clock().UTC().Add(5 * time.Minute)
		_ = s.store.FailPhase1Job(ctx, claim.Job.ID, claim.FencingToken, claim.OwnershipToken, settleErr.Error(), &retryAt, false)
		if s.maintenance != nil {
			_ = s.maintenance.RunDeterministicMaintenance(ctx, claim.Job.OwnerPersonID, claim.Job.ConsolidationScope)
		}
		out.Degraded = true
		out.SkippedLLM = true
		out.Reason = "budget_exceeded"
		return out, settleErr
	}

	normalized, err := normalizeExtractionResult(res)
	if err != nil {
		return s.handlePhase1Failure(ctx, claim, err)
	}
	if err := c.ValidatePhase1EvidenceIDs(normalized, claim.Job.SourceExperienceIDs); err != nil {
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
	safeCode := safePersistedErrorCode(cause)
	failErr := s.store.FailPhase1Job(ctx, claim.Job.ID, claim.FencingToken, claim.OwnershipToken, safeCode, retryAt, dead)
	out := Phase1Outcome{Claimed: true, JobID: claim.Job.ID, Status: c.GrowthJobFailed, Reason: safeCode}
	if dead {
		out.Status = c.GrowthJobDeadLetter
	}
	if errors.Is(failErr, c.ErrFencingTokenMismatch) {
		return out, failErr
	}
	return out, cause
}

// safePersistedErrorCode 将运行时错误收敛为闭集安全错误码再落库，严禁透传上游自定义 code、未知字段名或响应原文。
func safePersistedErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, c.ErrGrowthL0Immutable):
		return "l0_immutable"
	case errors.Is(err, c.ErrGrowthScopeViolation):
		return "scope_violation"
	case errors.Is(err, c.ErrGrowthInvalidPayload):
		return "invalid_payload"
	case errors.Is(err, c.ErrGrowthOutputTruncated):
		return "output_truncated"
	case errors.Is(err, c.ErrGrowthBudgetExceeded):
		return "budget_exceeded"
	case errors.Is(err, c.ErrGrowthStepLimitExceeded):
		return "step_limit_exceeded"
	case errors.Is(err, c.ErrFencingTokenMismatch):
		return "fencing_token_mismatch"
	case errors.Is(err, c.ErrGrowthConsumeMismatch):
		return "consume_mismatch"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "rate limited") || strings.Contains(msg, "http 429"):
		return "rate_limited"
	case strings.Contains(msg, "timeout"):
		return "timeout"
	case strings.Contains(msg, "http error") || strings.Contains(msg, "http "):
		return "http_error"
	case strings.Contains(msg, "provider error"):
		return "provider_error"
	case strings.Contains(msg, "network error"):
		return "network_error"
	default:
		return "growth_execution_failed"
	}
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
