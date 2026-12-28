package cognition

import (
	"context"
	"math"
	"time"

	"RaiseMyFish/internal/core/person"
)

const (
	// DefaultRecallLimit 为混合检索默认返回条数。
	DefaultRecallLimit = 5
	// MaxRecallLimit 为混合检索硬上限。
	MaxRecallLimit = 8

	// DefaultPersonContextRecentLimit 为人物上下文默认返回最近经历条数。
	DefaultPersonContextRecentLimit = 5
	// MaxPersonContextRecentLimit 为人物上下文最近经历条数硬上限。
	MaxPersonContextRecentLimit = 8

	// DefaultTimelineHours 为最近时间线默认回溯小时数。
	DefaultTimelineHours = 24
	// MaxRetrievalWindowHours 为时间窗查询上限（10 年），防止 time.Duration 溢出。
	MaxRetrievalWindowHours = 24 * 365 * 10
	// DefaultTimelineLimit 为最近时间线默认返回条数。
	DefaultTimelineLimit = 8
	// MaxTimelineLimit 为最近时间线硬上限。
	MaxTimelineLimit = 12

	// RecallBranchTopK 为向量与文本单分支候选池上限。
	RecallBranchTopK = 20
	RecallRRFK       = 60

	// DefaultRecallVectorWeight 为混合检索向量分支默认权重。
	DefaultRecallVectorWeight = 0.65
	// DefaultRecallTextWeight 为混合检索文本分支默认权重。
	DefaultRecallTextWeight = 0.35
	// DefaultRecallDecayHalfLifeHours 为时间衰减半衰期（7 天）。
	DefaultRecallDecayHalfLifeHours = 168.0
)

// RecallQuery 定义 PG17 混合经历检索入参。
type RecallQuery struct {
	Query           string
	Embedding       []float32
	PersonID        string
	TimeWindowHours int
	Limit           int
	Now             time.Time
}

// NormalizedLimit 返回规范化后的混合检索条数（默认 5，上限 8）。
func (q RecallQuery) NormalizedLimit() int {
	if q.Limit <= 0 {
		return DefaultRecallLimit
	}
	if q.Limit > MaxRecallLimit {
		return MaxRecallLimit
	}
	return q.Limit
}

// NormalizedTimeWindowHours 返回钳位后的回溯小时数（0 表示不限，上限 10 年防溢出）。
func (q RecallQuery) NormalizedTimeWindowHours() int {
	if q.TimeWindowHours <= 0 {
		return 0
	}
	if q.TimeWindowHours > MaxRetrievalWindowHours {
		return MaxRetrievalWindowHours
	}
	return q.TimeWindowHours
}

// RecalledExperience 表示一条带融合得分的召回经历。
type RecalledExperience struct {
	Experience  ExperienceEvent
	Score       float64
	VectorScore float64
	TextScore   float64
	DecayFactor float64
}

// PersonContextQuery 定义人物上下文只读查询入参。
type PersonContextQuery struct {
	PersonID     string
	NameOrHandle string
	RecentLimit  int
}

// NormalizedLimit 返回规范化后的最近经历条数（默认 5，上限 8）。
func (q PersonContextQuery) NormalizedLimit() int {
	if q.RecentLimit <= 0 {
		return DefaultPersonContextRecentLimit
	}
	if q.RecentLimit > MaxPersonContextRecentLimit {
		return MaxPersonContextRecentLimit
	}
	return q.RecentLimit
}

// PersonContextResult 表示当前受众可见的人物关系快照与最近经历。
type PersonContextResult struct {
	Found             bool
	PersonID          string
	Relationship      person.Relationship
	Channels          []person.Account
	RecentExperiences []ExperienceEvent
}

// TimelineQuery 定义最近时间线只读查询入参。
type TimelineQuery struct {
	ThreadID string
	Hours    int
	Limit    int
	Now      time.Time
}

// NormalizedHours 返回规范化后的时间线回溯小时数（默认 24，上限 10 年防溢出）。
func (q TimelineQuery) NormalizedHours() int {
	if q.Hours <= 0 {
		return DefaultTimelineHours
	}
	if q.Hours > MaxRetrievalWindowHours {
		return MaxRetrievalWindowHours
	}
	return q.Hours
}

// NormalizedLimit 返回规范化后的时间线返回条数（默认 8，上限 12）。
func (q TimelineQuery) NormalizedLimit() int {
	if q.Limit <= 0 {
		return DefaultTimelineLimit
	}
	if q.Limit > MaxTimelineLimit {
		return MaxTimelineLimit
	}
	return q.Limit
}

// ExperienceRetriever 定义隐私下推的只读经历检索端口。
type ExperienceRetriever interface {
	RecallExperiences(ctx context.Context, audience person.Audience, q RecallQuery) ([]RecalledExperience, error)
	PersonContext(ctx context.Context, audience person.Audience, q PersonContextQuery) (PersonContextResult, error)
	RecentTimeline(ctx context.Context, audience person.Audience, q TimelineQuery) ([]ExperienceEvent, error)
}

// IdentityReader 提供无副作用的只读账号身份查询，用于构造受众上下文。
type IdentityReader interface {
	LookupIdentity(ctx context.Context, account person.Account) (person.ChannelIdentity, bool, error)
}

// RecallDecayFactor 计算平滑时间衰减因子（范围 (0.5, 1.0]，零 NaN）。
func RecallDecayFactor(occurredAt, now time.Time) float64 {
	if occurredAt.IsZero() || now.IsZero() {
		return 1.0
	}
	ageHours := now.UTC().Sub(occurredAt.UTC()).Hours()
	if ageHours <= 0 || math.IsNaN(ageHours) || math.IsInf(ageHours, 0) {
		return 1.0
	}
	decay := 0.5 + 0.5*math.Exp(-math.Ln2*ageHours/DefaultRecallDecayHalfLifeHours)
	if math.IsNaN(decay) || math.IsInf(decay, 0) {
		return 0.5
	}
	return decay
}
