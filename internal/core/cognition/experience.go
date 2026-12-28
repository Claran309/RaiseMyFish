package cognition

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

// ExperienceIngestSource 严格限定允许进入 cog_experience 的来源（PD-20 反回声室门禁）。
type ExperienceIngestSource string

const (
	// IngestInboundEvent 已验证入站事件。
	IngestInboundEvent ExperienceIngestSource = "inbound_event"
	// IngestConfirmedAction 平台回执已确认的出站动作（必须携带非空 ReceiptID）。
	IngestConfirmedAction ExperienceIngestSource = "confirmed_action"
	// IngestSystemObserved 已过 Sanitized Projector 与 Write Filter 的可信自身/账号/系统观测事件。
	IngestSystemObserved ExperienceIngestSource = "system_observed"
)

const (
	// ExperienceEmbeddingDim 为 cog_experience.embedding 固定维度。
	ExperienceEmbeddingDim = 1024
	// DefaultExperienceQueryLimit 为查询默认上限。
	DefaultExperienceQueryLimit = 20
	// MaxExperienceQueryLimit 为查询硬上限。
	MaxExperienceQueryLimit = 200
)

var (
	// ErrRejectedIngestSource 表示来源违反 PD-20 反回声室门禁，被显式拒绝。
	ErrRejectedIngestSource = errors.New("拒绝写入未经验证的经历来源")
	// ErrMissingReceipt 表示已确认出站动作缺少回执 ID。
	ErrMissingReceipt = errors.New("confirmed_action 必须携带非空 ReceiptID")
	// ErrInvalidEmbedding 表示向量维度或范数不符合要求。
	ErrInvalidEmbedding = errors.New("经历向量无效")
	// ErrTombstoneBlocked 表示来源已被墓碑屏蔽，禁止复活。
	ErrTombstoneBlocked = errors.New("来源已被墓碑屏蔽")
)

// ExperienceIngestInput 定义 cog_experience 影子写入契约。
type ExperienceIngestInput struct {
	ID                string
	SourceEventID     string
	SourceSeq         int64
	OccurredAt        time.Time
	Original          person.Account
	PersonID          string
	BindingVersion    uint64
	Access            person.Access
	IngestSource      ExperienceIngestSource
	EventAuthenticity Authenticity
	ClaimVeracity     Veracity
	SourceType        SourceType
	ReceiptID         string
	SupersedesID      string
	Body              string
	Embedding         []float32
}

// ExperienceIngestResult 描述单次写入结果。
type ExperienceIngestResult struct {
	Experience ExperienceEvent
	Inserted   bool
	Watermark  WatermarkState
}

// ExperienceQuery 定义隐私下推的经历查询参数。
type ExperienceQuery struct {
	PublicInteractionsOnly bool // 在排序截断前仅保留公开互动
	Audience               person.Audience
	PersonID               string
	ThreadID               string
	Since                  time.Time
	Until                  time.Time
	Text                   string
	Limit                  int
}

// NormalizedLimit 返回规范化后的查询条数上限。
func (q ExperienceQuery) NormalizedLimit() int {
	if q.Limit <= 0 {
		return DefaultExperienceQueryLimit
	}
	if q.Limit > MaxExperienceQueryLimit {
		return MaxExperienceQueryLimit
	}
	return q.Limit
}

// ExperienceService 定义 cog_experience 开发/影子读写服务端口。
type ExperienceService interface {
	IngestExperience(ctx context.Context, in ExperienceIngestInput) (ExperienceIngestResult, error)
	QueryExperiences(ctx context.Context, q ExperienceQuery) ([]ExperienceEvent, error)
	ApplyTombstone(ctx context.Context, t RedactionTombstone) error
}

// ValidateEmbedding 校验非空向量必须为 1024 维且全有限非零范数。
func ValidateEmbedding(values []float32) error {
	if len(values) == 0 {
		return nil
	}
	if len(values) != ExperienceEmbeddingDim {
		return fmt.Errorf("%w: 维度必须为 %d，实际为 %d", ErrInvalidEmbedding, ExperienceEmbeddingDim, len(values))
	}
	var squared float64
	for _, v := range values {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return fmt.Errorf("%w: 包含非有限分量", ErrInvalidEmbedding)
		}
		squared += float64(v) * float64(v)
	}
	if squared == 0 || math.IsNaN(squared) || math.IsInf(squared, 0) {
		return fmt.Errorf("%w: 向量范数必须为正有限值", ErrInvalidEmbedding)
	}
	return nil
}

// Validate 执行 PD-20 反回声室与基础字段校验，返回标准化后的基础字段。
func (in ExperienceIngestInput) Validate() (ExperienceIngestInput, error) {
	out := in
	out.ID = strings.TrimSpace(in.ID)
	out.SourceEventID = strings.TrimSpace(in.SourceEventID)
	out.Original.ExternalUserID = strings.TrimSpace(in.Original.ExternalUserID)
	out.PersonID = strings.TrimSpace(in.PersonID)
	out.ReceiptID = strings.TrimSpace(in.ReceiptID)
	out.SupersedesID = strings.TrimSpace(in.SupersedesID)
	out.Body = strings.TrimSpace(in.Body)

	if out.ID == "" {
		return ExperienceIngestInput{}, errors.New("经历 ID 不能为空")
	}
	if !opaqueID(out.SourceEventID) {
		return ExperienceIngestInput{}, errors.New("source_event_id 格式无效")
	}
	if out.SourceSeq <= 0 {
		return ExperienceIngestInput{}, errors.New("source_seq 必须大于 0")
	}
	if !out.Original.Channel.Valid() || out.Original.ExternalUserID == "" {
		return ExperienceIngestInput{}, errors.New("原始通道账号无效")
	}
	if out.Body == "" {
		return ExperienceIngestInput{}, errors.New("经历正文不能为空")
	}
	if err := ValidateEmbedding(out.Embedding); err != nil {
		return ExperienceIngestInput{}, err
	}

	switch out.IngestSource {
	case IngestInboundEvent:
		if out.ReceiptID != "" {
			return ExperienceIngestInput{}, fmt.Errorf("%w: inbound_event 不允许携带 ReceiptID", ErrRejectedIngestSource)
		}
		if out.EventAuthenticity == "" {
			out.EventAuthenticity = RecordedInbound
		}
		if out.EventAuthenticity != RecordedInbound {
			return ExperienceIngestInput{}, fmt.Errorf("%w: inbound_event 真实性必须为 recorded_inbound", ErrRejectedIngestSource)
		}
		if out.SourceType == "" {
			out.SourceType = UserClaim
		}
		switch out.SourceType {
		case UserClaim, ThirdPartyHearsay, OwnerDirect:
		default:
			return ExperienceIngestInput{}, fmt.Errorf("%w: inbound_event 不允许来源类型 %q", ErrRejectedIngestSource, out.SourceType)
		}
		if out.ClaimVeracity == "" {
			out.ClaimVeracity = UnverifiedClaim
		}
		if out.SourceType == ThirdPartyHearsay && out.ClaimVeracity == VerifiedFact {
			return ExperienceIngestInput{}, fmt.Errorf("%w: 转述信息不可标记为 verified_fact", ErrRejectedIngestSource)
		}
	case IngestConfirmedAction:
		if out.ReceiptID == "" {
			return ExperienceIngestInput{}, ErrMissingReceipt
		}
		if out.EventAuthenticity == "" {
			out.EventAuthenticity = ActionVerified
		}
		if out.EventAuthenticity != ActionVerified {
			return ExperienceIngestInput{}, fmt.Errorf("%w: confirmed_action 真实性必须为 action_verified", ErrRejectedIngestSource)
		}
		if out.SourceType == "" {
			out.SourceType = VerifiedReceipt
		}
		if out.SourceType != VerifiedReceipt {
			return ExperienceIngestInput{}, fmt.Errorf("%w: confirmed_action 来源类型必须为 verified_receipt", ErrRejectedIngestSource)
		}
		if out.ClaimVeracity == "" {
			out.ClaimVeracity = VerifiedFact
		}
	case IngestSystemObserved:
		if out.ReceiptID != "" {
			return ExperienceIngestInput{}, fmt.Errorf("%w: system_observed 不允许携带 ReceiptID", ErrRejectedIngestSource)
		}
		if out.Original.Channel != event.ChannelSystem {
			return ExperienceIngestInput{}, fmt.Errorf("%w: system_observed 仅允许 system 通道来源", ErrRejectedIngestSource)
		}
		if out.EventAuthenticity == "" {
			out.EventAuthenticity = SystemObserved
		}
		if out.EventAuthenticity != SystemObserved {
			return ExperienceIngestInput{}, fmt.Errorf("%w: system_observed 真实性必须为 system_observed", ErrRejectedIngestSource)
		}
		if out.SourceType == "" {
			out.SourceType = SystemObs
		}
		if out.SourceType != SystemObs {
			return ExperienceIngestInput{}, fmt.Errorf("%w: system_observed 来源类型必须为 system_obs", ErrRejectedIngestSource)
		}
		if out.ClaimVeracity == "" {
			out.ClaimVeracity = VerifiedFact
		}
		if out.ClaimVeracity != VerifiedFact {
			return ExperienceIngestInput{}, fmt.Errorf("%w: system_observed 可信度必须为 verified_fact", ErrRejectedIngestSource)
		}
	default:
		return ExperienceIngestInput{}, fmt.Errorf("%w: %q", ErrRejectedIngestSource, out.IngestSource)
	}

	switch out.ClaimVeracity {
	case VerifiedFact, UnverifiedClaim, DisputedClaim:
	default:
		return ExperienceIngestInput{}, fmt.Errorf("经历可信度无效: %q", out.ClaimVeracity)
	}

	if out.Access.Scope == event.ScopeUserPrivate && out.PersonID != "" && out.Access.OwnerPersonID != "" && out.Access.OwnerPersonID != out.PersonID {
		return ExperienceIngestInput{}, errors.New("私聊经历的归属主体不一致")
	}
	if !out.OccurredAt.IsZero() {
		out.OccurredAt = out.OccurredAt.UTC().Truncate(time.Microsecond)
	}
	return out, nil
}

// SameContent 判断两条经历在语义内容上是否等价（兼容零值 OccurredAt 与微秒精度）。
func (e ExperienceEvent) SameContent(other ExperienceEvent) bool {
	a, b := e, other
	aTime, bTime := a.OccurredAt, b.OccurredAt
	a.OccurredAt = time.Time{}
	b.OccurredAt = time.Time{}
	if a != b {
		return false
	}
	if aTime.IsZero() || bTime.IsZero() {
		return true
	}
	return aTime.UTC().Truncate(time.Microsecond).Equal(bTime.UTC().Truncate(time.Microsecond))
}

// MatchExistingExperience 校验重复投递的标准化输入与既有活跃经历内容完全一致。
func (in ExperienceIngestInput) MatchExistingExperience(existing ExperienceEvent) error {
	if in.PersonID != "" && in.PersonID != existing.PersonID {
		return fmt.Errorf("重复投递主体与既有经历不一致: %w", ErrConflict)
	}
	if in.BindingVersion != 0 && in.BindingVersion != existing.BindingVersion {
		return fmt.Errorf("重复投递绑定版本与既有经历不一致: %w", ErrConflict)
	}
	access := in.Access
	if access.Scope == event.ScopeUserPrivate && access.OwnerPersonID == "" {
		access.OwnerPersonID = existing.PersonID
	}
	if access.Scope == event.ScopeRoom && access.Channel == "" {
		access.Channel = in.Original.Channel
	}
	expected := ExperienceEvent{
		ID:                in.ID,
		SourceEventID:     in.SourceEventID,
		SourceSeq:         in.SourceSeq,
		OccurredAt:        in.OccurredAt,
		Original:          in.Original,
		PersonID:          existing.PersonID,
		BindingVersion:    existing.BindingVersion,
		Access:            access,
		EventAuthenticity: in.EventAuthenticity,
		ClaimVeracity:     in.ClaimVeracity,
		SourceType:        in.SourceType,
		Status:            Active,
		ReceiptID:         in.ReceiptID,
		SupersedesID:      in.SupersedesID,
		Body:              in.Body,
	}
	if !existing.SameContent(expected) {
		return fmt.Errorf("重复投递内容与既有经历不一致: %w", ErrConflict)
	}
	return nil
}
