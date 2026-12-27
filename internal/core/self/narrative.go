package self

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

// SharedNarrativeVersion 标记使用完整共享证据约束生成的叙事版本。
const SharedNarrativeVersion = 2

// Narrative 是第一人称、可追溯的自传片段或每日叙事。
type Narrative struct {
	ID              string    `json:"id"`
	PeriodKind      string    `json:"period_kind"`
	PeriodStart     time.Time `json:"period_start"`
	PeriodEnd       time.Time `json:"period_end"`
	Text            string    `json:"text"`
	SourceEventIDs  []string  `json:"source_event_ids"`
	SourceActionIDs []string  `json:"source_action_ids"`
	Version         int64     `json:"version"`
	CreatedAt       time.Time `json:"created_at"`
}

// NarrativeInput 是确定性叙事生成所需的投影输入。
type NarrativeInput struct {
	SelfName        string
	Gap             *Gap
	Presence        PresenceInterval
	ActionLines     []string
	Commitments     []Commitment
	OpenQuestions   int
	SourceEventIDs  []string
	SourceActionIDs []string
	Now             time.Time
}

var narrativeDisplayTZ = time.FixedZone("UTC+8", 8*3600)

// BuildNarrative 生成不依赖 LLM 的第一人称叙事；所有事实必须来自输入。
func BuildNarrative(in NarrativeInput) Narrative {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	name := strings.TrimSpace(in.SelfName)
	if name == "" {
		name = "我"
	}
	parts := make([]string, 0, 5)
	parts = append(parts, fmt.Sprintf("现在是%s，%s在这里。", now.In(narrativeDisplayTZ).Format("2006-01-02 15:04"), name))
	if in.Gap != nil && in.Gap.Duration >= time.Minute {
		hours := int(in.Gap.Duration.Hours())
		if in.Gap.Known && strings.TrimSpace(in.Gap.PublicText) != "" {
			parts = append(parts, fmt.Sprintf("我离线了约%d小时，原因是：%s", hours, strings.TrimSpace(in.Gap.PublicText)))
		} else {
			parts = append(parts, fmt.Sprintf("我离线了约%d小时，目前没有记录明确原因。", hours))
		}
	}
	if in.Presence.Online {
		parts = append(parts, "我现在在线。")
	} else {
		parts = append(parts, "我现在不在线。")
	}
	if len(in.ActionLines) > 0 {
		limit := len(in.ActionLines)
		if limit > 3 {
			limit = 3
		}
		parts = append(parts, "最近我确实说过："+strings.Join(in.ActionLines[:limit], "；"))
	}
	if len(in.Commitments) > 0 {
		parts = append(parts, fmt.Sprintf("我还有%d件事没结清。", len(in.Commitments)))
	}
	if in.OpenQuestions > 0 {
		parts = append(parts, fmt.Sprintf("我还记得有%d个问题没回答。", in.OpenQuestions))
	}
	return Narrative{
		PeriodKind: "projection", PeriodStart: now, PeriodEnd: now,
		Text: strings.Join(parts, ""), SourceEventIDs: append([]string(nil), in.SourceEventIDs...),
		SourceActionIDs: append([]string(nil), in.SourceActionIDs...), Version: 1, CreatedAt: now,
	}
}

// NarrativeStore 保存自我叙事。
type NarrativeStore interface {
	SaveNarrative(context.Context, Narrative) error
	// LatestNarrative 读取归档，包含未经共享校验的历史记录。
	LatestNarrative(context.Context, string) (Narrative, error)
	// LatestSharedNarrative 按类型和鱼的身份读取最近一条来源可证的共享叙事。
	LatestSharedNarrative(ctx context.Context, kind, selfID string) (Narrative, error)
	// ListSharedNarrativeEvents 按序号倒序读取明确公开的直播或评论确认发言。
	ListSharedNarrativeEvents(ctx context.Context, selfID string, limit int) ([]event.Event, error)
}

// GrowthLog 记录自我成长候选与门槛结果。
type GrowthLog struct {
	ID             string     `json:"id"`
	Kind           string     `json:"kind"`
	Candidate      string     `json:"candidate"`
	Evidence       []string   `json:"evidence"`
	Gate           string     `json:"gate"`
	Status         string     `json:"status"`
	ApprovedBy     string     `json:"approved_by"`
	DecisionReason string     `json:"decision_reason"`
	CreatedAt      time.Time  `json:"created_at"`
	DecidedAt      *time.Time `json:"decided_at,omitempty"`
}

// GrowthStore 保存成长日志。
type GrowthStore interface {
	SaveGrowth(context.Context, GrowthLog) error
	ListGrowth(context.Context, int) ([]GrowthLog, error)
}

// GrowthDecisionStore 是主人审批入口所需的读改写端口。
type GrowthDecisionStore interface {
	GetGrowth(context.Context, string) (GrowthLog, error)
	UpdateGrowthDecision(context.Context, string, string, string, string, time.Time) error
}

// ErrGrowthNotPending 表示成长候选已经决策，不能重复审批。
var ErrGrowthNotPending = errors.New("成长候选不在待审批状态")

// PendingGrowth 从最近日志中筛选待审批候选。
func PendingGrowth(logs []GrowthLog, limit int) []GrowthLog {
	out := make([]GrowthLog, 0)
	for _, log := range logs {
		if log.Status != "pending" {
			continue
		}
		out = append(out, log)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}
