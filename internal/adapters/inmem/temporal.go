package inmem

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"context"
	"slices"
	"strings"
	"time"
)

var _ c.TemporalStore = (*ShadowStore)(nil)

func (s *ShadowStore) validOrigin(o c.Origin) bool {
	return o.Matches(s.experiences[o.SourceExperienceID], s.accounts[o.Original])
}
func (s *ShadowStore) PutState(ctx context.Context, in c.StateInput) (c.StateEdge, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return c.StateEdge{}, err
	}
	if !s.validOrigin(in.Origin) {
		return c.StateEdge{}, c.ErrConflict
	}
	n, err := in.NewEdge(s.experiences[in.SourceExperienceID].OccurredAt, time.Now())
	if err != nil {
		return c.StateEdge{}, err
	}
	var old []c.StateEdge
	for _, e := range s.edges {
		if s.validOrigin(e.Origin) {
			old = append(old, e)
		}
	}
	slices.SortFunc(old, func(a, b c.StateEdge) int { return a.ValidFrom.Compare(b.ValidFrom) })
	closed, parts, err := n.Overlay(old)
	if err != nil {
		return c.StateEdge{}, err
	}
	for _, e := range append(closed, parts...) {
		s.edges[e.ID] = e
	}
	s.edges[n.ID] = n
	return n, nil
}
func isResidualSegment(parent, child, sup c.StateEdge) bool {
	if parent.Status != "superseded" || parent.SupersededAt.IsZero() || parent.SupersededBy == "" || parent.SupersededBy != sup.ID {
		return false
	}
	if child.ID == parent.ID || child.ID == sup.ID || (child.Status != "active" && child.Status != "superseded") {
		return false
	}
	if child.Origin != parent.Origin || child.SlotKey != parent.SlotKey || child.Tier != parent.Tier ||
		child.CardinalityMode != parent.CardinalityMode || child.ValueJSON != parent.ValueJSON ||
		child.SummaryText != parent.SummaryText || child.Confidence != parent.Confidence ||
		!child.RecordedAt.Equal(parent.SupersededAt) {
		return false
	}
	left := parent.ValidFrom.Before(sup.ValidFrom) && child.ValidFrom.Equal(parent.ValidFrom) && child.ValidUntil.Equal(sup.ValidFrom) &&
		(parent.ValidUntil.IsZero() || sup.ValidFrom.Before(parent.ValidUntil))
	right := !sup.ValidUntil.IsZero() && parent.ValidFrom.Before(sup.ValidUntil) && child.ValidFrom.Equal(sup.ValidUntil) && child.ValidUntil.Equal(parent.ValidUntil) &&
		(parent.ValidUntil.IsZero() || sup.ValidUntil.Before(parent.ValidUntil))
	return left || right
}
func (s *ShadowStore) TruthAt(ctx context.Context, u person.Audience, at time.Time) (c.Truth, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t := c.Truth{Covered: map[string]time.Time{}}
	if err := ctx.Err(); err != nil {
		return t, err
	}
	if u.PersonID == "" || s.accounts[u.Account].PersonID != u.PersonID {
		return t, nil
	}
	visible := func(o c.Origin) bool {
		return o.PersonID == u.PersonID && s.validOrigin(o) && s.visible(o.Access, u, o.PersonID)
	}
	supersededBy := make(map[string]bool)
	for _, e := range s.edges {
		if e.PersonID == u.PersonID && e.SupersededBy != "" {
			supersededBy[e.SupersededBy] = true
		}
	}
	// disputed 仅在目标仍活跃、未 superseded、覆盖 at 且可见时保留；支持沿 Overlay 有效残段向下追溯。
	liveTarget := func(targetID string) bool {
		cur, ok := s.edges[targetID]
		for ok {
			if !visible(cur.Origin) || !cur.Contains(at) {
				return false
			}
			if cur.Status == "active" && cur.SupersededAt.IsZero() {
				return true
			}
			if cur.Status != "superseded" || cur.SupersededAt.IsZero() || cur.SupersededBy == "" {
				return false
			}
			sup, hasSup := s.edges[cur.SupersededBy]
			if !hasSup || sup.PersonID != cur.PersonID {
				return false
			}
			var next c.StateEdge
			found := false
			for _, cand := range s.edges {
				if !supersededBy[cand.ID] && cand.Contains(at) && isResidualSegment(cur, cand, sup) {
					next = cand
					found = true
					break
				}
			}
			cur, ok = next, found
		}
		return false
	}
	for _, e := range s.edges {
		if !visible(e.Origin) || !e.SupersededAt.IsZero() || !e.Contains(at) || e.Status != "active" && e.Status != "disputed" {
			continue
		}
		if e.Status == "disputed" && !liveTarget(e.DisputedWith) {
			continue
		}
		t.Edges = append(t.Edges, e)
		if e.Status == "active" && e.CardinalityMode == "exclusive" {
			for _, o := range s.edges {
				if visible(o.Origin) && o.SlotKey == e.SlotKey && o.CardinalityMode == "exclusive" && o.SourceExperienceID != e.SourceExperienceID && (o.Status == "active" || o.Status == "superseded") && !o.ValidFrom.After(e.ValidFrom) && e.ValidFrom.After(t.Covered[o.SourceExperienceID]) {
					t.Covered[o.SourceExperienceID] = e.ValidFrom
				}
			}
		}
	}
	for _, v := range s.promises {
		if v.Status == "active" && visible(v.Origin) {
			t.Commitments = append(t.Commitments, v)
		}
	}
	t.Order()
	return t, nil
}
func (s *ShadowStore) notify(v c.Commitment) {
	if v.Status == "active" && !v.RemindAt.IsZero() {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}
func (s *ShadowStore) StatesAsOf(ctx context.Context, u person.Audience, valid, known time.Time) ([]c.StateEdge, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if u.PersonID == "" || s.accounts[u.Account].PersonID != u.PersonID {
		return nil, nil
	}
	var out []c.StateEdge
	for _, e := range s.edges {
		if e.PersonID != u.PersonID || !s.validOrigin(e.Origin) || !s.visible(e.Access, u, e.PersonID) || !e.Contains(valid) || e.RecordedAt.After(known) {
			continue
		}
		if e.Status == "active" || e.Status == "superseded" && e.SupersededReason != "unmerge_isolation" && e.SupersededAt.After(known) {
			e.Status = "active"
			e.SupersededAt = time.Time{}
			e.SupersededBy = ""
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b c.StateEdge) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}
func (s *ShadowStore) PutCommitment(ctx context.Context, in c.CommitmentInput) (c.Commitment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return c.Commitment{}, err
	}
	if !s.validOrigin(in.Origin) || in.Scope == event.ScopeUserPrivate && !s.accounts[in.Original].AllowPrivateChannel {
		return c.Commitment{}, c.ErrConflict
	}
	v, err := in.NewCommitment()
	v.SourceEventID = s.experiences[in.SourceExperienceID].SourceEventID
	if err != nil {
		return c.Commitment{}, err
	}
	for _, o := range s.promises {
		if o.IdempotencyKey == v.IdempotencyKey {
			if o.CommitmentInput != v.CommitmentInput {
				return c.Commitment{}, c.ErrConflict
			}
			return o, nil
		}
	}
	s.promises[v.ID] = v
	s.notify(v)
	return v, nil
}
func (s *ShadowStore) Transition(ctx context.Context, o c.Origin, id, from, to string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	v := s.promises[id]
	if !s.validOrigin(o) || v.Origin != o || v.Status != from || !c.CanTransition(from, to) {
		return c.ErrConflict
	}
	v.Status = to
	s.promises[id] = v
	s.notify(v)
	return nil
}
func (s *ShadowStore) ClaimReminders(ctx context.Context, limit int) ([]c.Commitment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := c.Micro(time.Now())
	var out []c.Commitment
	for _, v := range s.promises {
		if v.Status == "active" && !v.RemindAt.IsZero() && !v.RemindAt.After(now) && v.LeaseLockedUntil.Before(now) && s.validOrigin(v.Origin) && (v.OwnerPersonID == "" || s.accounts[v.Original].AllowPrivateChannel) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b c.Commitment) int {
		if d := a.RemindAt.Compare(b.RemindAt); d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
	out = out[:min(len(out), max(0, limit))]
	for i := range out {
		out[i].LeaseLockedUntil = now.Add(2 * time.Minute)
		s.promises[out[i].ID] = out[i]
	}
	return out, nil
}
func (s *ShadowStore) ListenReminders(ctx context.Context, wake func()) error {
	wake()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.wake:
			wake()
		}
	}
}
