package inmem

import (
	"context"
	"time"

	c "RaiseMyFish/internal/core/cognition"
)

func (s *ShadowStore) ReserveBudget(ctx context.Context, q c.BudgetRequest) (c.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return c.Reservation{}, err
	}
	r, err := q.New(time.Now().UTC())
	if err != nil {
		return r, err
	}
	for _, old := range s.reservations {
		if old.ReservationID == r.ReservationID || old.RunID == r.RunID && old.AttemptID == r.AttemptID {
			if old.BudgetRequest != r.BudgetRequest || old.State != "reserved" && old.State != "in_flight" {
				return c.Reservation{}, c.ErrBudget
			}
			return old, nil
		}
	}
	var ls [2]c.Ledger
	for i, w := range r.Windows() {
		ls[i] = s.windows[w]
		if err := r.Admit(&ls[i], i); err != nil {
			return c.Reservation{}, err
		}
	}
	s.saveBudget(r, ls)
	return r, nil
}
func (s *ShadowStore) saveBudget(r c.Reservation, ls [2]c.Ledger) {
	for i, w := range r.Windows() {
		s.windows[w] = ls[i]
	}
	s.reservations[r.ReservationID] = r
}
func (s *ShadowStore) MarkInFlight(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r := s.reservations[id]
	if r.State != "reserved" || !r.ExpiresAt.After(time.Now().UTC()) {
		return c.ErrBudget
	}
	r.State = "in_flight"
	s.reservations[id] = r
	return nil
}
func (s *ShadowStore) finishBudget(id string, u c.Usage, at time.Time) error {
	r := s.reservations[id]
	var ls [2]c.Ledger
	for i, w := range r.Windows() {
		ls[i] = s.windows[w]
	}
	if err := r.Finish(&ls, u, at); err != nil {
		return err
	}
	s.saveBudget(r, ls)
	return nil
}
func (s *ShadowStore) SettleBudget(ctx context.Context, id string, u c.Usage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.finishBudget(id, u, time.Time{})
}
func (s *ShadowStore) RecoverExpiredReservations(ctx context.Context, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.IsZero() {
		return c.ErrBudget
	}
	for id, v := range s.experiments {
		if !v.r.ExpiresAt.After(at) {
			if err := s.finishExperiment(ctx, id, c.Usage{}, at, false); err != nil {
				return err
			}
		}
	}
	for id, r := range s.reservations {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !r.ExpiresAt.After(at) {
			if err := s.finishBudget(id, c.Usage{}, at); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}
func (s *ShadowStore) BudgetWindow(ctx context.Context, w c.Window) (c.Ledger, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.windows[w], ctx.Err()
}
