// Package world 定义 V4-M5 通用自主经历世界的纯标准库宏契约。
//
// 本包严禁依赖任何非标准库包或具体世界实现（如 mediawatch、sandboxmock），
// 仅承载核心引擎与外部世界适配器之间的最小正交接口、值对象、常量与确定性摘要辅助。
package world

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// WorldKind 仅用于路由、审计与策略表，核心引擎严禁按 Kind 写业务分支。
//
//nolint:revive // 保留审定规格 §1.2 的跨包契约名称。
type WorldKind string

const (
	// KindReadOnlyFeed 表示只读信息流世界（M5 交付：media_watch）。
	KindReadOnlyFeed WorldKind = "readonly_feed"
	// KindInteractiveSim 表示实时交互沙盒世界（M5 反证：sandbox_play / Minecraft Mock）。
	KindInteractiveSim WorldKind = "interactive_sim"
)

// DefaultStepTTL 是单步外部 I/O 超时上限默认值。
const DefaultStepTTL = 15 * time.Second

// Affordance 副作用分类常量。
const (
	SideEffectNone            = "none"
	SideEffectIdempotentWrite = "idempotent_write"
	SideEffectNonIdempotent   = "non_idempotent"
)

// WorldObservation 执行结果状态常量。
const (
	OutcomeOK              = "ok"
	OutcomePartialDegraded = "partial_degraded"
	OutcomeRejected        = "rejected"
	OutcomeFailed          = "failed"
)

// WorldObservation 保真度等级常量，由世界适配器代码锁定，严禁 LLM 改写。
const (
	FidelityFullText     = "full_text"
	FidelityMetadataOnly = "metadata_only"
	FidelityStateDelta   = "state_delta"
)

// ObservedFact 信任等级常量。
const (
	TrustHarnessVerified   = "harness_verified"
	TrustUntrustedExternal = "untrusted_external"
)

// 常用宏动作动词常量。
const (
	VerbBrowseFeed    = "browse_feed"
	VerbInspectDetail = "inspect_detail"
	VerbMoveTo        = "move_to"
	VerbLeaveWorld    = "leave_world"
)

// 通用世界会话错误哨兵。
var (
	ErrSessionClosed     = errors.New("world: session already closed")
	ErrInvalidAction     = errors.New("world: invalid action")
	ErrUnknownAffordance = errors.New("world: unknown or unavailable affordance")
	ErrInvalidCheckpoint = errors.New("world: invalid checkpoint")
)

// WorldDescriptor 描述外部世界的静态元信息与能力边界。
//
//nolint:revive // 保留审定规格 §1.2 的跨包契约名称。
type WorldDescriptor struct {
	ID             string        `json:"id"`
	Kind           WorldKind     `json:"kind"`
	ReadOnly       bool          `json:"read_only"` // true 时抢占/预算引擎可安全执行幂等取消
	DefaultStepTTL time.Duration `json:"default_step_ttl"`
	SupportsResume bool          `json:"supports_resume"`
}

// WorldDeltaProbe 供 Stage A 零 LLM 廉价探测外部世界客观变化度。
//
//nolint:revive // 保留审定规格 §1.2 的跨包契约名称。
type WorldDeltaProbe struct {
	FreshnessScore float64   `json:"freshness_score"` // [0, 1] 基于未读条目数、ETag 变更或沙盒心跳摘要
	CandidateHints []string  `json:"candidate_hints,omitempty"`
	ProbedAt       time.Time `json:"probed_at"`
	Degraded       bool      `json:"degraded"` // 外部源限流或熔断时置 true，促使决策器倾向 No-Op
}

// ExperienceWorld 是 M5 核心引擎面对所有外部世界的唯一顶层抽象。
type ExperienceWorld interface {
	Descriptor() WorldDescriptor
	ProbeDelta(ctx context.Context, ownerPersonID string, focusTopics []string) (WorldDeltaProbe, error)
	OpenSession(ctx context.Context, req OpenSessionRequest) (WorldSession, error)
}

// OpenSessionRequest 描述打开或恢复一次有界世界会话的输入。
type OpenSessionRequest struct {
	OwnerPersonID string          `json:"owner_person_id"`
	SessionID     string          `json:"session_id"`
	GoalHint      string          `json:"goal_hint,omitempty"` // 本次 BDI 意图摘要（只读提示）
	Checkpoint    json.RawMessage `json:"checkpoint,omitempty"`
}

// WorldSession 承载一次有界自主经历的外部交互生命周期。
//
//nolint:revive // 保留审定规格 §1.2 的跨包契约名称。
type WorldSession interface {
	Observe(ctx context.Context) (WorldSnapshot, error)
	Act(ctx context.Context, action WorldAction) (WorldObservation, error)
	Close(ctx context.Context) error
}

// Checkpointable 可选能力：支持暂停后跨 Worker 幂等恢复。
type Checkpointable interface {
	SaveCheckpoint(ctx context.Context) (json.RawMessage, error)
}

// SafeParkable 可选能力：交互沙盒（如 Minecraft）在被用户抢占前执行短时安全停泊。
type SafeParkable interface {
	SafePark(ctx context.Context, reason string) (WorldObservation, error)
}

// Affordance 表示世界在当前快照下动态宣告的一个合法宏动作。
type Affordance struct {
	ID            string          `json:"id"`                      // 会话内唯一标识，如 "inspect_item:rss_102" 或 "mine_block:oak_log"
	Verb          string          `json:"verb"`                    // "browse_feed" | "inspect_detail" | "move_to" | "leave_world"
	Summary       string          `json:"summary"`                 // 给规划器的简短客观说明
	ParamsSchema  json.RawMessage `json:"params_schema,omitempty"` // JSON Schema 参数硬校验
	SideEffect    string          `json:"side_effect"`             // "none" | "idempotent_write" | "non_idempotent"
	EstCostUnits  int             `json:"est_cost_units"`          // 相对外部调用代价
	Interruptible bool            `json:"interruptible"`           // 执行中是否允许直接 Cancel
}

// WorldAction 表示提交给世界会话执行的一次宏动作。
//
//nolint:revive // 保留审定规格 §1.2 的跨包契约名称。
type WorldAction struct {
	IdempotencyKey string          `json:"idempotency_key"` // 格式: "{session_id}:step:{step_seq}"
	AffordanceID   string          `json:"affordance_id"`
	Verb           string          `json:"verb"`
	Params         json.RawMessage `json:"params,omitempty"`
}

// WorldSnapshot 表示某时刻外部世界的客观摘要与动态可供性集合。
//
//nolint:revive // 保留审定规格 §1.2 的跨包契约名称。
type WorldSnapshot struct {
	WorldID       string         `json:"world_id"`
	CapturedAt    time.Time      `json:"captured_at"`
	CursorSummary string         `json:"cursor_summary"`
	Entities      []ObservedFact `json:"entities"`
	Affordances   []Affordance   `json:"affordances"`
}

// WorldObservation 严格只包含代码背书的不可变客观事实，严禁 LLM 改写。
//
//nolint:revive // 保留审定规格 §1.2 的跨包契约名称。
type WorldObservation struct {
	ObservationID   string         `json:"observation_id"`
	WorldID         string         `json:"world_id"`
	SourceURI       string         `json:"source_uri"`
	ObservedAt      time.Time      `json:"observed_at"`
	ActionEcho      WorldAction    `json:"action_echo"`
	OutcomeStatus   string         `json:"outcome_status"`   // "ok" | "partial_degraded" | "rejected" | "failed"
	FidelityLevel   string         `json:"fidelity_level"`   // "full_text" | "metadata_only" | "state_delta"
	ObjectiveFacts  []ObservedFact `json:"objective_facts"`  // 已清洗截断并标注 TrustLevel
	EvidenceDigest  string         `json:"evidence_digest"`  // SHA-256(canonical ObjectiveFacts + SourceURI + ObservedAt)
	Terminated      bool           `json:"terminated"`       // 世界自然结束（无更多条目/达成目标/角色阵亡）
	Truncated       bool           `json:"truncated"`        // 外部限流或环境强制截断
	UntrustedFields []string       `json:"untrusted_fields"` // 显式列出包含外部 UGC 的字段，强制下游检疫
}

// ObservedFact 表示世界观测产出的一条带信任标注的客观事实。
type ObservedFact struct {
	Key        string `json:"key"`         // 如 "title", "author", "inventory_delta"
	Value      string `json:"value"`       // 限长与编码清洗后的纯文本
	TrustLevel string `json:"trust_level"` // "harness_verified" | "untrusted_external"
}

// Valid 判断 WorldKind 是否为已定义枚举值。
func (k WorldKind) Valid() bool {
	return k == KindReadOnlyFeed || k == KindInteractiveSim
}

// ValidSideEffect 判断副作用分类是否合法。
func ValidSideEffect(v string) bool {
	return v == SideEffectNone || v == SideEffectIdempotentWrite || v == SideEffectNonIdempotent
}

// ValidOutcomeStatus 判断观察结果状态是否合法。
func ValidOutcomeStatus(v string) bool {
	return v == OutcomeOK || v == OutcomePartialDegraded || v == OutcomeRejected || v == OutcomeFailed
}

// ValidFidelityLevel 判断保真度等级是否合法。
func ValidFidelityLevel(v string) bool {
	return v == FidelityFullText || v == FidelityMetadataOnly || v == FidelityStateDelta
}

// ValidTrustLevel 判断事实信任等级是否合法。
func ValidTrustLevel(v string) bool {
	return v == TrustHarnessVerified || v == TrustUntrustedExternal
}

// FormatIdempotencyKey 按审定稿规范生成动作幂等键："{session_id}:step:{step_seq}"。
func FormatIdempotencyKey(sessionID string, stepSeq int) string {
	return fmt.Sprintf("%s:step:%d", sessionID, stepSeq)
}
