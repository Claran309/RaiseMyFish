package cognition

import (
	"context"

	"RaiseMyFish/internal/core/person"
)

type Target struct {
	ID     string
	IsUnit bool
}

type Store interface {
	RecordExperience(context.Context, ExperienceEvent) error
	Experience(context.Context, string, person.Audience) (ExperienceEvent, error)
	UpsertEpisode(context.Context, ParentEpisode) error
	UpsertUnit(context.Context, CognitionUnit) error
	Episode(context.Context, string, person.Audience) (ParentEpisode, error)
	Unit(context.Context, string, person.Audience) (CognitionUnit, error)
	ApplyTombstone(context.Context, RedactionTombstone) error
	Tombstone(context.Context, string) (RedactionTombstone, error)
	Rebuild(context.Context, Target, uint64) error
	// ProjectionState 仅供治理使用，永不返回正文。
	ProjectionState(context.Context, Target) (Projection, error)
}

// WatermarkStore 只维护单调性，安全推进证明由外部协调者提供。
type WatermarkStore interface {
	Watermark(context.Context) (WatermarkState, error)
	AdvanceFastSeq(context.Context, int64) error
	AdvanceSafeSeq(context.Context, int64) error
	// Gaps 只见已提交事件，未提交事务和永久序号空洞均不可见。空结果不能证明安全。
	Gaps(context.Context) ([]Gap, error)
}
