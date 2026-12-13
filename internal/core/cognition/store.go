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
