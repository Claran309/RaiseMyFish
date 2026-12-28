// Package pg 实现 V4-M5 自主经历与受控自主性的 PostgreSQL 17 持久化仓储。
package pg

import (
	"context"
	"encoding/json"
	"time"
)

// 会话状态常量（对齐 0025_autonomous_world.sql 与规格 §4.1）。
const (
	SessionStatusQueued         = "queued"
	SessionStatusLeasedRunning  = "leased_running"
	SessionStatusPreempting     = "preempting"
	SessionStatusPausedHandoff  = "paused_handoff"
	SessionStatusCompleted      = "completed"
	SessionStatusBudgetExceeded = "budget_exceeded"
	SessionStatusKilledSwitch   = "killed_switch"
	SessionStatusAbandonedStale = "abandoned_stale"
	SessionStatusDeadLetter     = "dead_letter"
)

// Flight Recorder 步骤状态、副作用与保真度常量。
const (
	StepStatusInFlight                     = "in_flight"
	StepStatusOK                           = "ok"
	StepStatusPartialDegraded              = "partial_degraded"
	StepStatusRejected                     = "rejected"
	StepStatusFailed                       = "failed"
	StepStatusInterruptedVerifyBeforeRetry = "interrupted_verify_before_retry"

	SideEffectNone          = "none"
	SideEffectIdempotent    = "idempotent_write"
	SideEffectNonIdempotent = "non_idempotent"

	FidelityFullText     = "full_text"
	FidelityMetadataOnly = "metadata_only"
	FidelityStateDelta   = "state_delta"
)

// 经历信任等级常量（对齐规格 §3.1 / §6.1）。
const (
	TrustTierSelfObserved     = "self_observed"
	TrustTierQuarantined      = "quarantined"
	TrustTierUserCorroborated = "user_corroborated"
)

// 预算预留状态常量。
const (
	ReservationStatusPending = "pending"
	ReservationStatusSettled = "settled"
	ReservationStatusExpired = "expired"
)

// 三级急停作用域常量。
const (
	KillSwitchScopeGlobal = "global"
	KillSwitchScopeWorld  = "world"
	KillSwitchScopeOwner  = "owner"
)

// 默认运行与预算上限（对齐规格 §4.1 / §4.2 / §6.3）。
const (
	DefaultLeaseTTL             = 90 * time.Second
	DefaultReservationTTL       = 5 * time.Minute
	DefaultMaxAttempts          = 3
	DefaultSessionTokenLimit    = 12000
	DefaultSessionCallLimit     = 5
	DefaultSessionActiveMSLimit = int64(180000)
	DefaultDailyTokenLimit      = 50000
	DefaultDailyCallLimit       = 25
	DefaultExactScanThreshold   = 500
	EmbeddingDimensions         = 1024
)

// StoreAPI 定义 M5-1 自主经历仓储契约，供后续 decider/budget/runtime/surfacing 复用。
type StoreAPI interface {
	CreateSession(ctx context.Context, params CreateSessionParams) (Session, error)
	ClaimNextTicket(ctx context.Context, leaseOwner string, leaseTTL time.Duration) (ClaimTicket, bool, error)
	GetSession(ctx context.Context, ownerPersonID, sessionID string) (Session, error)
	RenewLease(ctx context.Context, params RenewLeaseParams) (LeaseRenewal, error)
	RequestPreempt(ctx context.Context, ownerPersonID, sessionID, reason string) (Session, error)
	GetHandoffBrief(ctx context.Context, ownerPersonID string) (HandoffBrief, bool, error)
	SaveCheckpoint(ctx context.Context, params SaveCheckpointParams) (Session, error)
	TransitionSessionStatus(ctx context.Context, params TransitionSessionParams) (Session, error)

	BeginStepAttempt(ctx context.Context, params BeginStepAttemptParams) (StepAttempt, bool, error)
	FinishStepAttempt(ctx context.Context, params FinishStepAttemptParams) (StepAttempt, error)
	ListStepAttempts(ctx context.Context, ownerPersonID, sessionID string) ([]StepAttempt, error)

	CreateEpisode(ctx context.Context, params CreateEpisodeParams) (Episode, error)
	SearchEpisodes(ctx context.Context, params SearchEpisodesParams) ([]EpisodeMatch, error)

	ReserveBudget(ctx context.Context, params ReserveBudgetParams) (BudgetReservation, error)
	SettleBudget(ctx context.Context, params SettleBudgetParams) (BudgetReservation, error)
	ExpireBudgetReservations(ctx context.Context, ownerPersonID string) (ExpireBudgetResult, error)
	GetBudgetBucket(ctx context.Context, ownerPersonID string, bucketDate time.Time) (BudgetBucket, error)

	CheckKillSwitch(ctx context.Context, ownerPersonID, worldID string) (KillSwitchState, error)
	SetOwnerKillSwitch(ctx context.Context, params SetOwnerKillSwitchParams) (KillSwitch, int64, error)
}

// ClaimTicket 是 SECURITY DEFINER 领票函数返回的最小票据（不含任何业务载荷）。
type ClaimTicket struct {
	OwnerPersonID string
	SessionID     string
	FencingToken  int64
	LeaseUntil    time.Time
	AttemptCount  int
}

// Session 表示 autonomous_sessions 表记录。
type Session struct {
	ID                  string
	OwnerPersonID       string
	Scope               string
	WorldID             string
	Status              string
	GoalHint            string
	IntentionJSON       json.RawMessage
	LeaseOwner          string
	LeaseUntil          *time.Time
	FencingToken        int64
	AttemptCount        int
	MaxAttempts         int
	PreemptRequestedAt  *time.Time
	PreemptReason       string
	HandoffBrief        string
	CheckpointJSON      json.RawMessage
	StepSeq             int
	TokensUsed          int
	TokensReserved      int
	CallsUsed           int
	CallsReserved       int
	ActiveElapsedMS     int64
	TokenBudgetLimit    int
	CallBudgetLimit     int
	ActiveMSBudgetLimit int64
	HardDeadlineAt      *time.Time
	LastError           string
	PausedAt            *time.Time
	CompletedAt         *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// CreateSessionParams 定义创建自主会话的入参。
type CreateSessionParams struct {
	ID                  string
	OwnerPersonID       string
	WorldID             string
	GoalHint            string
	IntentionJSON       json.RawMessage
	HandoffBrief        string
	MaxAttempts         int
	TokenBudgetLimit    int
	CallBudgetLimit     int
	ActiveMSBudgetLimit int64
	HardDeadlineAt      *time.Time
	// 可选的按日频次硬校验参数（均 > 0 时在同事务校验并递增 autonomous_budget_buckets）。
	BucketDate         time.Time
	MaxDailySessions   int
	MinSessionInterval time.Duration
}

// RenewLeaseParams 定义心跳续租入参。
type RenewLeaseParams struct {
	OwnerPersonID        string
	SessionID            string
	LeaseOwner           string
	FencingToken         int64
	LeaseTTL             time.Duration
	ActiveElapsedDeltaMS int64
}

// LeaseRenewal 返回续租后的最新租约与抢占信号。
type LeaseRenewal struct {
	SessionID        string
	Status           string
	FencingToken     int64
	LeaseUntil       time.Time
	PreemptRequested bool
	PreemptReason    string
	ActiveElapsedMS  int64
}

// HandoffBrief 是 System 1 前台抢占低延迟读取的极简近况。
type HandoffBrief struct {
	SessionID    string
	WorldID      string
	Status       string
	HandoffBrief string
	UpdatedAt    time.Time
}

// SaveCheckpointParams 定义带围栏与租约校验的断点落盘入参。
type SaveCheckpointParams struct {
	OwnerPersonID        string
	SessionID            string
	LeaseOwner           string
	FencingToken         int64
	CheckpointJSON       json.RawMessage
	HandoffBrief         *string
	StepSeq              int
	ActiveElapsedDeltaMS int64
}

// TransitionSessionParams 定义会话状态迁移入参。
type TransitionSessionParams struct {
	OwnerPersonID        string
	SessionID            string
	LeaseOwner           string
	FencingToken         int64
	TargetStatus         string
	LastError            string
	HandoffBrief         *string
	CheckpointJSON       json.RawMessage
	ActiveElapsedDeltaMS int64
}

// StepAttempt 表示 autonomous_step_attempts 的单步存证。
type StepAttempt struct {
	ID                 string
	OwnerPersonID      string
	Scope              string
	SessionID          string
	StepSeq            int
	IdempotencyKey     string
	FencingToken       int64
	AffordanceID       string
	Verb               string
	ParamsJSON         json.RawMessage
	SideEffect         string
	Status             string
	SourceURI          string
	FidelityLevel      string
	EvidenceDigest     string
	ObjectiveFactsJSON json.RawMessage
	ErrorDetail        string
	StartedAt          time.Time
	FinishedAt         *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// BeginStepAttemptParams 定义 Flight Recorder 幂等起跑入参。
type BeginStepAttemptParams struct {
	ID             string
	OwnerPersonID  string
	SessionID      string
	StepSeq        int
	IdempotencyKey string
	FencingToken   int64
	LeaseOwner     string
	AffordanceID   string
	Verb           string
	ParamsJSON     json.RawMessage
	SideEffect     string
}

// FinishStepAttemptParams 定义 Flight Recorder 客观观测落盘入参。
type FinishStepAttemptParams struct {
	OwnerPersonID      string
	SessionID          string
	IdempotencyKey     string
	FencingToken       int64
	LeaseOwner         string
	Status             string
	SourceURI          string
	FidelityLevel      string
	EvidenceDigest     string
	ObjectiveFactsJSON json.RawMessage
	ErrorDetail        string
}

// Episode 表示 autonomous_episodes 经检疫的自主经历记录。
type Episode struct {
	ID               string
	OwnerPersonID    string
	Scope            string
	SessionID        string
	WorldID          string
	TopicKey         string
	EvidenceStepIDs  []string
	EvidenceDigest   string
	SourceDomain     string
	FidelityLevel    string
	TrustTier        string
	MemoryGist       string
	PersonalAngle    string
	ShareUrge        float32
	SurfacedCount    int
	LastSurfacedAt   *time.Time
	GrowthIngestedAt *time.Time
	EmbeddingModelID string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// CreateEpisodeParams 定义写入自主经历的入参。
type CreateEpisodeParams struct {
	ID               string
	OwnerPersonID    string
	SessionID        string
	WorldID          string
	FencingToken     int64
	LeaseOwner       string
	TopicKey         string
	EvidenceStepIDs  []string
	EvidenceDigest   string
	SourceDomain     string
	FidelityLevel    string
	TrustTier        string
	MemoryGist       string
	PersonalAngle    string
	ShareUrge        float32
	EmbeddingModelID string
	Embedding        []float32
}

// SearchEpisodesParams 定义模型隔离的经历向量检索参数。
type SearchEpisodesParams struct {
	OwnerPersonID    string
	EmbeddingModelID string
	Embedding        []float32
	Limit            int
	MaxSurfacedCount *int
	SourceDomain     string
	Since            *time.Time
}

// EpisodeMatch 表示单条经历检索命中及检索路径元数据。
type EpisodeMatch struct {
	Episode           Episode
	Distance          float64
	Similarity        float64
	UsedExactScan     bool
	UsedIterativeScan bool
}

// BudgetBucket 表示 autonomous_budget_buckets 日度聚合记录。
type BudgetBucket struct {
	OwnerPersonID     string
	BucketDate        time.Time
	Scope             string
	TokensCommitted   int
	TokensReserved    int
	CallsCommitted    int
	CallsReserved     int
	ActiveMSCommitted int64
	SessionsStarted   int
	LastSessionAt     *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// BudgetReservation 表示两阶段预算预留单。
type BudgetReservation struct {
	ID             string
	OwnerPersonID  string
	Scope          string
	SessionID      string
	BucketDate     time.Time
	FencingToken   int64
	IdempotencyKey string
	TokensReserved int
	TokensActual   int
	CallsReserved  int
	CallsActual    int
	Status         string
	ExpiresAt      time.Time
	SettledAt      *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ReserveBudgetParams 定义预算预留入参。
type ReserveBudgetParams struct {
	ID              string
	OwnerPersonID   string
	SessionID       string
	FencingToken    int64
	LeaseOwner      string
	IdempotencyKey  string
	BucketDate      time.Time
	Tokens          int
	Calls           int
	TTL             time.Duration
	DailyTokenLimit int
	DailyCallLimit  int
}

// SettleBudgetParams 定义预算实耗结算入参。
type SettleBudgetParams struct {
	OwnerPersonID        string
	ReservationID        string
	FencingToken         int64
	LeaseOwner           string
	ActualTokens         int
	ActualCalls          int
	ActiveElapsedDeltaMS int64
}

// ExpireBudgetResult 汇总僵尸预算回收结果。
type ExpireBudgetResult struct {
	ExpiredCount    int
	ReclaimedTokens int
	ReclaimedCalls  int
}

// KillSwitch 表示三级急停开关记录。
type KillSwitch struct {
	ID            string
	SwitchScope   string
	OwnerPersonID string
	WorldID       string
	Scope         string
	Active        bool
	Reason        string
	UpdatedBy     string
	ActivatedAt   *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// KillSwitchState 表示对指定 (owner, world) 聚合后的生效急停状态。
type KillSwitchState struct {
	Active         bool
	EffectiveScope string
	Reason         string
	Switches       []KillSwitch
}

// SetOwnerKillSwitchParams 定义角色级（owner）急停更新入参（由 companion_app 在 FORCE RLS 内执行）。
type SetOwnerKillSwitchParams struct {
	OwnerPersonID string
	Active        bool
	Reason        string
	UpdatedBy     string
}
