package inmem

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/person"
	"context"
	"slices"
	"time"
)

// NewReplayBackend 在发布仓储前绑定轨迹时钟。任务租约与预算仍按宿主机时间结算。
func NewReplayBackend(now func() time.Time) *Backend {
	b := New()
	b.Shadow().cognitionNow = now
	return b
}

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
	now := s.cognitionNow()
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
