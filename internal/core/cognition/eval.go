package cognition

import (
	"RaiseMyFish/internal/core/person"
	"context"
)

type EvalSample struct {
	Raw     []ExperienceEvent
	Derived []CognitionUnit
}
type EvalReader interface {
	EvalSample(context.Context, person.Audience, person.Access, int64) (EvalSample, error)
}
