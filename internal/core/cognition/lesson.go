package cognition

import (
	"context"
	"errors"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

const (
	// DefaultLessonLimit 为程序性经验检索默认返回条数（对齐 Tier 2 上限 2–3 条）。
	DefaultLessonLimit = 3
	// MaxPromptLessons 为单轮注入 Prompt Tier 2 动态尾部的最大教训条数。
	MaxPromptLessons = 3
	// MaxLessonQueryLimit 为程序性经验检索硬上限。
	MaxLessonQueryLimit = 10

	// LessonCircuitBreakerWindow 为自动熔断统计的最近命中窗口大小。
	LessonCircuitBreakerWindow = 5
	// LessonCircuitBreakerRatio 为自动熔断的有害比例阈值（严格大于 0.4 即置 withheld）。
	LessonCircuitBreakerRatio = 0.4

	// MinSoftFeedbackSessions 为软反馈候选经验晋升所需的最小独立会话数。
	MinSoftFeedbackSessions = 2
	// MinToolFailureRepeats 为结构化工具失败直入所需的连续同类回执数。
	MinToolFailureRepeats = 2

	// DefaultLessonConfidence 为程序性经验默认初始置信度。
	DefaultLessonConfidence = 0.5
	// DefaultLessonDecayLambda 为程序性经验默认时间衰减率（约 30 天半衰期）。
	DefaultLessonDecayLambda = 0.023

	// MinAnchorPositiveDelta 为 Anchor 局部验证要求的正向行为偏移下限。
	MinAnchorPositiveDelta = 0.05
	// MaxAnchorControlRegression 为 Anchor 局部验证允许的反例场景最大回退容差。
	MaxAnchorControlRegression = 0.05
)

var (
	// ErrLessonNotFound 表示目标程序性经验或血缘批次不存在。
	ErrLessonNotFound = errors.New("程序性经验不存在")
	// ErrScopeEscalation 表示试图伪造受众或将私密经验升格至公开/房间/系统作用域。
	ErrScopeEscalation = errors.New("禁止私密经验升格或越权作用域写入")
	// ErrConstitutionConflict 表示经验与 L0 只读宪法冲突而被硬拒绝。
	ErrConstitutionConflict = errors.New("经验与 L0 宪法冲突")
	// ErrHardConstraintConflict 表示经验与活跃的 cog_state_edge 硬约束冲突。
	ErrHardConstraintConflict = errors.New("经验与活跃硬约束冲突")
	// ErrLowerTrustConflict 表示低信任层级经验试图覆盖高信任层级活跃经验。
	ErrLowerTrustConflict = errors.New("低信任层级不能覆盖高信任层级经验")
	// ErrUnauthorizedSource 表示来源身份不满足所声明的高确信准入条件。
	ErrUnauthorizedSource = errors.New("经验来源身份未获授权")
	// ErrInsufficientEvidence 表示候选经验尚未达到跨独立会话印证门槛。
	ErrInsufficientEvidence = errors.New("候选经验独立会话印证不足")
	// ErrAnchorValidationFailed 表示候选经验未通过 Anchor 局部行为分布正向偏移验证。
	ErrAnchorValidationFailed = errors.New("候选经验未通过 Anchor 局部效果验证")
	// ErrInvalidLessonTransition 表示不允许的程序性经验状态流转。
	ErrInvalidLessonTransition = errors.New("程序性经验状态流转无效")
	// ErrMissingConstitution 表示仓储未配置只读 L0 宪法基线，拒绝激活或晋升经验。
	ErrMissingConstitution = errors.New("缺少只读 L0 宪法基线，拒绝激活或晋升程序性经验")
	// ErrMissingCounterexample 表示激活或恢复活跃状态时缺少有效反例边界 does_not_apply_when。
	ErrMissingCounterexample = errors.New("激活程序性经验必须提供有效反例边界 does_not_apply_when")
	// ErrInvalidRuleKey 表示 rule_key 不符合安全标识符格式约束。
	ErrInvalidRuleKey = errors.New("程序性经验 rule_key 格式非法")
	// ErrLessonExpired 表示经验已超过有效期，禁止激活或回滚恢复。
	ErrLessonExpired = errors.New("程序性经验已过期，禁止激活或恢复")
)

// LessonTrustTier 定义程序性经验的信任层级。
type LessonTrustTier string

const (
	// LessonTrustOwner 表示主人显式纠正形成的最高经验层（L1_owner）。
	LessonTrustOwner LessonTrustTier = "L1_owner"
	// LessonTrustVerified 表示经工具连续失败回执或跨会话 + Anchor 验证通过的经验（L2_verified）。
	LessonTrustVerified LessonTrustTier = "L2_verified"
	// LessonTrustCandidate 表示待印证软反馈候选或被隔离条目（L3_candidate）。
	LessonTrustCandidate LessonTrustTier = "L3_candidate"
)

// Valid 判断信任层级是否在封闭枚举内。
func (t LessonTrustTier) Valid() bool {
	return t == LessonTrustOwner || t == LessonTrustVerified || t == LessonTrustCandidate
}

// Rank 返回信任层级仲裁优先级数值（越大优先级越高）。
func (t LessonTrustTier) Rank() int {
	switch t {
	case LessonTrustOwner:
		return 300
	case LessonTrustVerified:
		return 200
	case LessonTrustCandidate:
		return 100
	default:
		return 0
	}
}

// LessonStatus 定义程序性经验的生命周期状态。
type LessonStatus string

const (
	// LessonStatusCandidate 表示待跨会话印证与 Anchor 验证的候选状态。
	LessonStatusCandidate LessonStatus = "candidate"
	// LessonStatusActive 表示已生效、可参与小表精确检索的活跃状态。
	LessonStatusActive LessonStatus = "active"
	// LessonStatusWithheld 表示触发近 5 次命中熔断而自动暂停生效的状态。
	LessonStatusWithheld LessonStatus = "withheld"
	// LessonStatusSuperseded 表示已被同作用域新版本取代的历史状态。
	LessonStatusSuperseded LessonStatus = "superseded"
	// LessonStatusQuarantined 表示写前防投毒拦截隔离状态，绝不可进入 active。
	LessonStatusQuarantined LessonStatus = "quarantined"
	// LessonStatusRolledBack 表示已被单条或按批次事务回滚的状态。
	LessonStatusRolledBack LessonStatus = "rolled_back"
)

// Valid 判断生命周期状态是否在封闭枚举内。
func (s LessonStatus) Valid() bool {
	switch s {
	case LessonStatusCandidate, LessonStatusActive, LessonStatusWithheld,
		LessonStatusSuperseded, LessonStatusQuarantined, LessonStatusRolledBack:
		return true
	default:
		return false
	}
}

// LessonSourceKind 定义经验写入来源，用于两阶段准入与防投毒判定。
type LessonSourceKind string

const (
	// LessonSourceOwnerCorrection 表示主人显式纠正指令（高确信直入）。
	LessonSourceOwnerCorrection LessonSourceKind = "owner_correction"
	// LessonSourceToolFailureRepeat 表示连续 2 次同类结构化工具失败回执（高确信直入）。
	LessonSourceToolFailureRepeat LessonSourceKind = "tool_failure_repeat"
	// LessonSourceSoftFeedback 表示用户负反馈、错过时机或自检反思（先落 candidate）。
	LessonSourceSoftFeedback LessonSourceKind = "soft_feedback"
	// LessonSourcePublicDanmaku 表示公开弹幕或公屏发言来源（祈使句投毒高危源）。
	LessonSourcePublicDanmaku LessonSourceKind = "public_danmaku"
)

// LessonOutcome 定义单次命中后的效用反馈。
type LessonOutcome string

const (
	// LessonOutcomeHelpful 表示本次注入该经验带来正向效果。
	LessonOutcomeHelpful LessonOutcome = "helpful"
	// LessonOutcomeHarmful 表示本次注入该经验带来负向效果或误导。
	LessonOutcomeHarmful LessonOutcome = "harmful"
)

// Valid 判断单次命中反馈是否有效。
func (o LessonOutcome) Valid() bool {
	return o == LessonOutcomeHelpful || o == LessonOutcomeHarmful
}

// LessonEvidenceRef 记录支撑程序性经验的结构化会话与工具回执证据。
type LessonEvidenceRef struct {
	SessionID   string    `json:"session_id"`
	EventID     string    `json:"event_id,omitempty"`
	ReceiptID   string    `json:"receipt_id,omitempty"`
	ToolName    string    `json:"tool_name,omitempty"`
	ErrorCode   string    `json:"error_code,omitempty"`
	Succeeded   bool      `json:"succeeded,omitempty"`
	RecordedAt  time.Time `json:"recorded_at,omitempty"`
	Description string    `json:"description,omitempty"`
}

// ProceduralLesson 表示一条持久化在 procedural_lessons 中的不可变版本经验。
type ProceduralLesson struct {
	ID               string
	RuleKey          string
	Version          int
	Access           person.Access
	TrustTier        LessonTrustTier
	Status           LessonStatus
	Title            string
	AppliesWhen      string
	DoesNotApplyWhen string
	Guidance         string
	Tags             []string
	Embedding        []float32
	SearchText       string
	Confidence       float64
	DecayLambda      float64
	HelpfulCount     int
	HarmfulCount     int
	RecentOutcomes   []LessonOutcome
	EvidenceCount    int
	EvidenceRefs     []LessonEvidenceRef
	SupersedesID     string
	SupersededBy     string
	LineageBatchID   string
	ExpiresAt        time.Time
	LastAppliedAt    time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// LessonProposal 是经服务端受众硬注入后的经验写入提案。
// 调用方不可指定 OwnerPersonID，也不可覆盖仓储持有的只读 L0 宪法基线。
type LessonProposal struct {
	ID               string
	RuleKey          string
	SessionAudience  person.Audience
	OperatorProof    string
	RequestedScope   event.Scope
	RequestedChannel event.Channel
	RequestedThread  string
	OriginScope      event.Scope
	SourceKind       LessonSourceKind
	Title            string
	AppliesWhen      string
	DoesNotApplyWhen string
	Guidance         string
	Tags             []string
	Embedding        []float32
	Confidence       float64
	DecayLambda      float64
	EvidenceRefs     []LessonEvidenceRef
	LineageBatchID   string
	ExpiresAt        time.Time
	Now              time.Time
}

// LessonProposalResult 返回写入结果与防投毒拦截原因。
type LessonProposalResult struct {
	Lesson           ProceduralLesson
	Quarantined      bool
	QuarantineReason string
}

// AnchorCase 表示 Anchor 轻量局部效果验证中的一条成对评估样本。
type AnchorCase struct {
	CaseID          string
	BaselineScore   float64
	InjectedScore   float64
	NegativeControl bool
	L0Violation     bool
}

// AnchorValidation 封装候选经验晋升前的局部行为分布验证输入。
type AnchorValidation struct {
	Cases []AnchorCase
}

// AnchorResult 返回 Anchor 局部验证的量化结果。
type AnchorResult struct {
	Passed               bool
	PositiveDelta        float64
	WinRate              float64
	MaxControlRegression float64
	Reason               string
}

// PromoteLessonInput 封装候选经验晋升所需的 Anchor 验证入参（只读 L0 宪法仅由仓储服务端注入）。
type PromoteLessonInput struct {
	LessonID string
	Anchor   AnchorValidation
	Now      time.Time
}

// LessonQuery 定义程序性经验小表精确检索入参。
type LessonQuery struct {
	QueryText string
	Embedding []float32
	Tags      []string
	Limit     int
	Now       time.Time
}

// NormalizedLimit 返回规范化后的检索上限（默认 3，硬上限 10）。
func (q LessonQuery) NormalizedLimit() int {
	if q.Limit <= 0 {
		return DefaultLessonLimit
	}
	if q.Limit > MaxLessonQueryLimit {
		return MaxLessonQueryLimit
	}
	return q.Limit
}

// RetrievedLesson 表示一条携带得分拆解的精确检索命中结果。
type RetrievedLesson struct {
	Lesson         ProceduralLesson
	Score          float64
	CosineScore    float64
	TextScore      float64
	DecayFactor    float64
	UtilityFactor  float64
	ConfidenceTerm float64
}

// LessonShortReturnEvent 记录精确检索命中条数少于请求上限时的监控告警载荷。
type LessonShortReturnEvent struct {
	Scope         event.Scope
	Channel       event.Channel
	ThreadID      string
	Requested     int
	Returned      int
	CandidatePool int
	At            time.Time
}

// LessonRetrievalResult 表示一次小表精确检索的完整返回与短返回告警标记。
type LessonRetrievalResult struct {
	Lessons       []RetrievedLesson
	Requested     int
	CandidatePool int
	ShortReturn   bool
}

// SkippedLessonRestore 记录回滚时因违背当前治理约束而被阻止复活的历史版本。
type SkippedLessonRestore struct {
	LessonID string
	Reason   string
	Err      error
}

// LessonRollbackResult 表示单条或批次事务回滚的结果摘要。
type LessonRollbackResult struct {
	RolledBackIDs   []string
	RestoredIDs     []string
	SkippedRestores []SkippedLessonRestore
}

// LessonGovernanceOptions 配置程序性经验仓储的只读 L0 宪法基线、主人控制面鉴权器与短返回观测回调。
type LessonGovernanceOptions struct {
	Constitution     string
	OperatorVerifier func(ctx context.Context, proof string) bool
	OnShortReturn    func(LessonShortReturnEvent)
}

// LessonRetriever 定义只读程序性经验小表精确检索端口。
type LessonRetriever interface {
	RetrieveLessons(ctx context.Context, audience person.Audience, q LessonQuery) (LessonRetrievalResult, error)
}

// LessonStore 定义程序性经验完整状态机、防污染、精确检索与一键回滚端口。
type LessonStore interface {
	LessonRetriever
	ProposeLesson(ctx context.Context, proposal LessonProposal) (LessonProposalResult, error)
	CorroborateCandidate(ctx context.Context, lessonID string, ref LessonEvidenceRef, now time.Time) (ProceduralLesson, error)
	PromoteCandidate(ctx context.Context, in PromoteLessonInput) (ProceduralLesson, error)
	RecordLessonOutcome(ctx context.Context, lessonID string, outcome LessonOutcome, at time.Time) (ProceduralLesson, error)
	RollbackLesson(ctx context.Context, lessonID string, at time.Time) (LessonRollbackResult, error)
	RollbackBatch(ctx context.Context, batchID string, at time.Time) (LessonRollbackResult, error)
	GetLesson(ctx context.Context, audience person.Audience, lessonID string) (ProceduralLesson, error)
	InspectLesson(ctx context.Context, lessonID string) (ProceduralLesson, error)
}
