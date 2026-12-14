package inmem

import (
	c "RaiseMyFish/internal/core/cognition"
	"context"
	"time"
)

type experimentRow struct {
	q c.Experiment
	r c.Reservation
}

func (s *ShadowStore) ReserveExperiment(ctx context.Context, q c.Experiment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := q.New(time.Now())
	if err != nil {
		return err
	}
	for _, v := range s.experiments {
		if v.q.ID == q.ID || v.q.Phase == q.Phase && v.q.RunTag == q.RunTag && v.q.AttemptID == q.AttemptID {
			if v.q.Purpose == q.Purpose && v.q.Phase == q.Phase && v.r.BudgetRequest == r.BudgetRequest && (v.r.State == "reserved" || v.r.State == "in_flight") {
				return nil
			}
			return c.ErrBudget
		}
	}
	l := s.phases[q.Phase]
	if err := r.Admit(&l, 0); err != nil {
		return err
	}
	s.phases[q.Phase] = l
	s.experiments[q.ID] = experimentRow{q, r}
	return nil
}
func (s *ShadowStore) ExperimentLedger(ctx context.Context, p string) (c.Ledger, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.phases[p], ctx.Err()
}
func (s *ShadowStore) StartExperiment(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	v := s.experiments[id]
	if v.r.State != "reserved" || !v.r.ExpiresAt.After(time.Now()) {
		return c.ErrBudget
	}
	v.r.State = "in_flight"
	s.experiments[id] = v
	return nil
}
func (s *ShadowStore) finishExperiment(ctx context.Context, id string, u c.Usage, at time.Time, reconcile bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	v := s.experiments[id]
	l := s.phases[v.q.Phase]
	if err := v.r.FinishExperiment(&l, u, at, reconcile); err != nil {
		return err
	}
	s.phases[v.q.Phase] = l
	s.experiments[id] = v
	return nil
}
func (s *ShadowStore) SettleExperiment(ctx context.Context, id string, u c.Usage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finishExperiment(ctx, id, u, time.Time{}, false)
}
func (s *ShadowStore) Reconcile(ctx context.Context, id string, u c.Usage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finishExperiment(ctx, id, u, time.Time{}, true)
}
