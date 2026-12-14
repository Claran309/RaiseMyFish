package inmem

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/person"
	"context"
	"slices"
	"time"
)

func (s *ShadowStore) EvalSample(ctx context.Context, u person.Audience, a person.Access, through int64) (c.EvalSample, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out c.EvalSample
	if !s.visible(a, u) || through != s.watermark.SafeSeq {
		return out, c.ErrRejected
	}
	for _, e := range s.experiences {
		if e.Access != a {
			continue
		}
		if e.SourceSeq > through {
			return c.EvalSample{}, c.ErrConflict
		}
		if e.Status == c.Active {
			out.Raw = append(out.Raw, e)
		}
	}
	now := time.Now()
	for _, v := range s.views {
		if v.Access != a || v.Status != c.Active {
			continue
		}
		h := c.CognitionUnit{Projection: v.Projection, Kind: v.kind, ValidFrom: v.from, ValidUntil: v.until}
		if h.Current(now) {
			h.EvidenceIDs = slices.Clone(h.EvidenceIDs)
			out.Derived = append(out.Derived, h)
		}
	}
	return out, ctx.Err()
}
