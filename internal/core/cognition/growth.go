package cognition

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

// GrowthScopeSelf 表示非服务用户的自主经历作用域（与 0022_growth_service.sql 对齐）。
const GrowthScopeSelf event.Scope = "self"

// GrowthActor 是成长服务在数据库事务局部 GUC app.actor 中使用的固定标识。
const GrowthActor = "growth_service"

// ConsolidationScopeGlobal 表示全局自我巩固作用域。
const ConsolidationScopeGlobal = "global_self"

// ConsolidationGlobalOwner 是 global_self 单行租约的唯一规范主体标识（防不同 owner 并发获取多条全局租约）。
const ConsolidationGlobalOwner = "person:owner"

// ConsolidationScopePrivatePrefix 是私密 DM 巩固作用域的固定前缀。
const ConsolidationScopePrivatePrefix = "private_dm:"

// Phase 1/2 异步巩固引擎默认参数与硬性上限。
const (
	DefaultPhase1QuietWindow          = 6 * time.Hour
	DefaultPhase1LeaseTTL             = 90 * time.Second
	DefaultPhase2LeaseTTL             = 90 * time.Second
	DefaultPhase2HeartbeatInterval    = 30 * time.Second
	DefaultPhase2Cooldown             = 6 * time.Hour
	DefaultPhase2BatchMinCount        = 5
	DefaultPhase2BatchMinAge          = 30 * time.Minute
	DefaultPhase2MaxWaitAge           = 24 * time.Hour
	DefaultPhase2MaxSteps             = 3
	DefaultGrowthDailyBudgetShare     = 0.15
	DefaultPhase2MaxInputTokens       = 40000
	DefaultPhase2MaxOutputTokens      = 8000
	DefaultPhase1EstOutputTokens      = 2048
	DefaultPhase2StepEstOutputTokens  = 4096
	DefaultPhase2ActiveRelationsLimit = 32
)

// GrowthService 领域哨兵错误。
var (
	ErrFencingTokenMismatch    = errors.New("growth fencing token mismatch")
	ErrGrowthScopeViolation    = errors.New("growth scope isolation violation")
	ErrGrowthBudgetExceeded    = errors.New("growth token budget exceeded")
	ErrGrowthStepLimitExceeded = errors.New("growth reasoning step limit exceeded")
	ErrGrowthL0Immutable       = errors.New("L0_CORE is immutable for growth_service")
	ErrGrowthInvalidPayload    = errors.New("growth extraction payload invalid")
	ErrGrowthOutputTruncated   = errors.New("growth llm output truncated")
	ErrGrowthConsumeMismatch   = errors.New("growth consumed extraction count mismatch")
	ErrGrowthDuplicateJob      = errors.New("growth extraction job already exists")
)

// PersonaLayer 表示六层人格账本（L0-L5）的层级枚举。
type PersonaLayer string

// PersonaLayer 合法取值集合。
const (
	LayerL0Core     PersonaLayer = "L0_CORE"
	LayerL1Trait    PersonaLayer = "L1_TRAIT"
	LayerL2Pref     PersonaLayer = "L2_PREF"
	LayerL3Relation PersonaLayer = "L3_RELATION"
	LayerL4Habit    PersonaLayer = "L4_HABIT"
	LayerL5State    PersonaLayer = "L5_STATE"
)

// Valid 校验人格层级枚举是否合法。
func (l PersonaLayer) Valid() bool {
	switch l {
	case LayerL0Core, LayerL1Trait, LayerL2Pref, LayerL3Relation, LayerL4Habit, LayerL5State:
		return true
	default:
		return false
	}
}

// GrowthJobStatus 表示 Phase 1 提取任务状态。
type GrowthJobStatus string

// GrowthJobStatus 合法取值集合。
const (
	GrowthJobPending      GrowthJobStatus = "pending"
	GrowthJobRunning      GrowthJobStatus = "running"
	GrowthJobExtracted    GrowthJobStatus = "extracted"
	GrowthJobNoop         GrowthJobStatus = "noop"
	GrowthJobConsolidated GrowthJobStatus = "consolidated"
	GrowthJobFailed       GrowthJobStatus = "failed"
	GrowthJobDeadLetter   GrowthJobStatus = "dead_letter"
)

// GrowthLeaseStatus 表示 Phase 2 按作用域租约状态。
type GrowthLeaseStatus string

// GrowthLeaseStatus 合法取值集合。
const (
	GrowthLeaseIdle       GrowthLeaseStatus = "idle"
	GrowthLeaseRunning    GrowthLeaseStatus = "running"
	GrowthLeaseBackoff    GrowthLeaseStatus = "backoff"
	GrowthLeaseDeadLetter GrowthLeaseStatus = "dead_letter"
)

// ValidGrowthScope 校验成长服务表允许的作用域集合（含 self）。
func ValidGrowthScope(scope event.Scope) bool {
	if scope == GrowthScopeSelf {
		return true
	}
	return scope.Valid()
}

// PrivateDMScope 构造私密 DM 专属巩固作用域键。
func PrivateDMScope(personID string) string {
	return ConsolidationScopePrivatePrefix + strings.TrimSpace(personID)
}

// IsPrivateDMScope 判断巩固作用域是否为私密 DM 分区。
func IsPrivateDMScope(consolidationScope string) bool {
	return strings.HasPrefix(consolidationScope, ConsolidationScopePrivatePrefix) &&
		len(consolidationScope) > len(ConsolidationScopePrivatePrefix)
}

// DeriveConsolidationScope 按经历作用域派生 Phase 2 隔离巩固作用域。
// 按 §1.2 仅允许 public/room/self 进入 global_self 与 user_private 进入 private_dm:<owner_person_id>，
// 严禁将 system 内部经历纳入全局巩固链路。
func DeriveConsolidationScope(scope event.Scope, ownerPersonID string) (string, error) {
	switch scope {
	case event.ScopePublic, event.ScopeRoom, GrowthScopeSelf:
		return ConsolidationScopeGlobal, nil
	case event.ScopeUserPrivate:
		owner := strings.TrimSpace(ownerPersonID)
		if owner == "" {
			return "", ErrGrowthScopeViolation
		}
		return PrivateDMScope(owner), nil
	default:
		return "", ErrGrowthScopeViolation
	}
}

// CanonicalizePhase2Scope 规范化并校验 Phase 2 租约主体与巩固作用域：
// global_self 统一归一至唯一全局主体 ConsolidationGlobalOwner；
// private_dm:<person_id> 强制校验 ownerPersonID 与后缀严格一致。
func CanonicalizePhase2Scope(ownerPersonID, consolidationScope string) (string, string, error) {
	cs := strings.TrimSpace(consolidationScope)
	owner := strings.TrimSpace(ownerPersonID)
	if cs == ConsolidationScopeGlobal {
		return ConsolidationGlobalOwner, ConsolidationScopeGlobal, nil
	}
	if IsPrivateDMScope(cs) {
		expected := strings.TrimSpace(strings.TrimPrefix(cs, ConsolidationScopePrivatePrefix))
		if expected == "" || owner != expected {
			return "", "", ErrGrowthScopeViolation
		}
		return expected, PrivateDMScope(expected), nil
	}
	return "", "", ErrGrowthScopeViolation
}

// GrowthTriggerSource 表示驱动 Phase 1 提取入队的触发来源。
type GrowthTriggerSource string

// GrowthTriggerSource 合法取值集合。
const (
	GrowthTriggerQuietWindow    GrowthTriggerSource = "quiet_window"
	GrowthTriggerSessionSettled GrowthTriggerSource = "session_settled"
	GrowthTriggerL2Signal       GrowthTriggerSource = "l2_trigger_signal"
	GrowthTriggerConsolidation  GrowthTriggerSource = "consolidation_commit"
)

// GrowthTriggerEvent 封装静默窗口、会话显式结算、0014 L2 触发信号或既有巩固提交的触发输入。
type GrowthTriggerEvent struct {
	Source              GrowthTriggerSource
	SignalKey           string
	OwnerPersonID       string
	Channel             event.Channel
	ThreadID            string
	Scope               event.Scope
	WindowStart         time.Time
	WindowEnd           time.Time
	LastActivityAt      time.Time
	SourceExperienceIDs []string
	TriggerSignalKeys   []string
	RawPayload          string
	TriggerKind         TriggerKind
}

// GrowthScopeTarget 描述存在待巩固 Phase 1 产物的 Phase 2 目标作用域。
type GrowthScopeTarget struct {
	OwnerPersonID      string
	ConsolidationScope string
}

// GrowthTriggerFeed 提供可注入的触发信号拉取端口（对接静默窗口与 0014 L2 触发状态表）。
type GrowthTriggerFeed interface {
	PollGrowthTriggers(ctx context.Context, now time.Time, quietWindow time.Duration, limit int) ([]GrowthTriggerEvent, error)
}

// GrowthExtractionJob 描述 Phase 1 提取队列记录。
type GrowthExtractionJob struct {
	ID                  string
	OwnerPersonID       string
	Channel             string
	ThreadID            string
	Scope               event.Scope
	ConsolidationScope  string
	WindowStart         time.Time
	WindowEnd           time.Time
	SourceExperienceIDs []string
	TriggerSignalKeys   []string
	RawPayload          string
	Status              GrowthJobStatus
	FencingToken        int64
	OwnershipToken      string
	LeaseUntil          *time.Time
	Attempts            int
	NextRetryAt         *time.Time
	LastError           string
	ExtractedJSON       json.RawMessage
	NoopReason          string
	InputTokens         int
	OutputTokens        int
	ExtractedAt         *time.Time
	ConsolidatedAt      *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// GrowthJobClaim 表示一次 Phase 1 毫秒级认领结果（事务已提交，不持有 DB 锁）。
type GrowthJobClaim struct {
	Job            GrowthExtractionJob
	FencingToken   int64
	OwnershipToken string
	LeaseUntil     time.Time
}

// GrowthCandidate 表示 Phase 1/2 产出的单条候选人格变更。
type GrowthCandidate struct {
	Layer              PersonaLayer `json:"layer"`
	CanonicalKey       string       `json:"canonical_key"`
	TargetPersonID     string       `json:"target_person_id,omitempty"`
	TargetLedgerID     string       `json:"target_ledger_id,omitempty"`
	Operation          string       `json:"operation,omitempty"`
	Statement          string       `json:"statement"`
	EvidenceEpisodeIDs []string     `json:"evidence_episode_ids,omitempty"`
	DeltaStance        float32      `json:"delta_stance,omitempty"`
	DeltaConfidence    float32      `json:"delta_confidence,omitempty"`
	CuriosityValence   float32      `json:"curiosity_valence,omitempty"`
}

// ActiveRelationSummary 描述严格同作用域内已存在的活跃 L3_RELATION 脱敏摘要（供 Phase 2 去重更新/强化）。
type ActiveRelationSummary struct {
	ID             string `json:"id"`
	CanonicalKey   string `json:"canonical_key"`
	TargetPersonID string `json:"target_person_id,omitempty"`
	Summary        string `json:"summary"`
}

// GrowthProposal 表示 Phase 2 巩固器产出的结构化人格演进提案（必引实际批次存在的 evidence_episode_ids）。
type GrowthProposal = GrowthCandidate

// GrowthPhase2Response 表示 Phase 2 单步结构化 JSON 输出契约。
type GrowthPhase2Response struct {
	SkippedGlobalRelations int              `json:"-"` // 仅供门控统计，模型不可指定。
	Done                   bool             `json:"done"`
	Reason                 string           `json:"reason,omitempty"`
	Proposals              []GrowthProposal `json:"proposals,omitempty"`
}

// GrowthExtractionResult 表示 Phase 1 的 No-Op-First 结构化提取结果。
type GrowthExtractionResult struct {
	Status       string            `json:"status"`
	Reason       string            `json:"reason,omitempty"`
	Summary      string            `json:"summary,omitempty"`
	Candidates   []GrowthCandidate `json:"candidates,omitempty"`
	InputTokens  int               `json:"-"`
	OutputTokens int               `json:"-"`
}

// GrowthConsolidationLease 表示 Phase 2 按 (owner_person_id, consolidation_scope) 隔离的单行租约。
type GrowthConsolidationLease struct {
	OwnerPersonID       string
	ConsolidationScope  string
	Channel             string
	ThreadID            string
	Scope               event.Scope
	Status              GrowthLeaseStatus
	FencingToken        int64
	OwnershipToken      string
	LeaseUntil          *time.Time
	HeartbeatAt         *time.Time
	LastConsolidatedAt  *time.Time
	ConsecutiveFailures int
	NextRetryAt         *time.Time
	LastError           string
	DeadLetterPayload   json.RawMessage
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// GrowthLeaseClaim 表示 Phase 2 单行租约认领结果。
type GrowthLeaseClaim struct {
	Lease          GrowthConsolidationLease
	FencingToken   int64
	OwnershipToken string
	LeaseUntil     time.Time
}

// PersonaLedgerEntry 描述 persona_ledger 账本条目。
type PersonaLedgerEntry struct {
	ID                  string
	OwnerPersonID       string
	Channel             string
	ThreadID            string
	Scope               event.Scope
	Layer               PersonaLayer
	CanonicalKey        string
	TargetPersonID      string
	TargetLedgerID      string
	Statement           string
	Stance              float32
	Confidence          float32
	CuriosityValence    float32
	Status              string
	EvidenceEpisodeIDs  []string
	ConflictEvidenceIDs []string
	SupersedesID        string
	Version             int
	LastActedAt         *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// GrowthExtractRequest 封装 Phase 1 干净、已脱敏且带边界包裹的提取请求。
type GrowthExtractRequest struct {
	JobID               string
	Scope               event.Scope
	ConsolidationScope  string
	SourceExperienceIDs []string
	SystemPrompt        string
	WrappedInput        string
	MaxInputTokens      int
	MaxOutputTokens     int
}

// GrowthConsolidateStepRequest 封装 Phase 2 单步推理请求（不含外部对话 Hook）。
type GrowthConsolidateStepRequest struct {
	OwnerPersonID      string
	ConsolidationScope string
	Step               int
	MaxSteps           int
	Jobs               []GrowthExtractionJob
	History            []GrowthCandidate // 只读历史提取物，不参与本批消费。
	PriorCandidates    []GrowthCandidate
	ExistingRelations  []ActiveRelationSummary
	MaxInputTokens     int
	MaxOutputTokens    int
}

// Phase2CommitResult 描述一次 Phase 2 提交后的实际写入条数与提案级确定性门控脱敏跳过原因。
type Phase2CommitResult struct {
	Written int
	Skips   []PersonaGateSkip
}

// GrowthActiveRelationReader 读取严格同作用域的活跃 L3_RELATION 摘要供 Phase 2 复用与去重。
type GrowthActiveRelationReader interface {
	ListActiveRelationsForConsolidation(ctx context.Context, ownerPersonID, consolidationScope string, limit int) ([]ActiveRelationSummary, error)
}

// GrowthStepResult 表示 Phase 2 单步推理输出。
type GrowthStepResult struct {
	SkippedGlobalRelations int
	Done                   bool
	Proposals              []GrowthCandidate
	InputTokens            int
	OutputTokens           int
}

// GrowthStore 定义两阶段异步成长服务的持久化端口（由 PG17 仓储或内存桩实现）。
type GrowthStore interface {
	EnqueueExtractionJob(ctx context.Context, job GrowthExtractionJob) error
	ClaimPhase1Job(ctx context.Context, ownerToken string, leaseTTL time.Duration) (*GrowthJobClaim, error)
	CompletePhase1Job(ctx context.Context, jobID string, fencingToken int64, ownerToken string, res GrowthExtractionResult) error
	FailPhase1Job(ctx context.Context, jobID string, fencingToken int64, ownerToken string, errMsg string, nextRetryAt *time.Time, deadLetter bool) error

	AcquirePhase2Lease(ctx context.Context, ownerPersonID, consolidationScope, ownerToken string, leaseTTL time.Duration) (*GrowthLeaseClaim, error)
	RenewPhase2Lease(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, leaseTTL time.Duration) (time.Time, error)
	ListPendingExtractions(ctx context.Context, ownerPersonID, consolidationScope string, limit int) ([]GrowthExtractionJob, error)
	ListPendingExtractionsByIDs(ctx context.Context, ownerPersonID, consolidationScope string, jobIDs []string) ([]GrowthExtractionJob, error)
	ListReadyPhase2Scopes(ctx context.Context, limit int) ([]GrowthScopeTarget, error)
	CommitPhase2Consolidation(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []PersonaLedgerEntry) error
	FailPhase2Lease(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, errMsg string, nextRetryAt *time.Time, deadLetter bool, failedJobIDs []string, deadPayload json.RawMessage) error
	ResetPhase2LeaseFailures(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string) error
	ReleasePhase2Lease(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string) error
}

// GrowthExtractor 定义 Phase 1 无状态提取推理接口。
type GrowthExtractor interface {
	Extract(ctx context.Context, req GrowthExtractRequest) (GrowthExtractionResult, error)
}

// GrowthConsolidator 定义 Phase 2 有界多步巩固推理接口。
type GrowthConsolidator interface {
	ConsolidateStep(ctx context.Context, req GrowthConsolidateStepRequest) (GrowthStepResult, error)
}

// GrowthPressureChecker 检查前台负载或额度水位，决定是否跳过后台 LLM 合成。
type GrowthPressureChecker interface {
	ShouldDegrade(ctx context.Context) (degrade bool, reason string)
}

// GrowthMaintenanceRunner 在降级模式或周期维护时执行纯确定性维护（零 LLM 调用）。
type GrowthMaintenanceRunner interface {
	RunDeterministicMaintenance(ctx context.Context, ownerPersonID, consolidationScope string) error
}
