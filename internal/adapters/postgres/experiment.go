package postgres

import (
	c "RaiseMyFish/internal/core/cognition"
	"context"
	"database/sql"
	"errors"
	"gorm.io/gorm"
	"math"
	"time"
)

func phaseLedger(tx *gorm.DB, p string, lock bool) (c.Ledger, error) {
	const read = "SELECT hard_limit_cost_micros,used_tokens,used_cost_micros,reserved_tokens,reserved_cost_micros,call_count,failed_call_count,unknown_call_count FROM cog_experiment_budget WHERE phase=?"
	query := read
	if lock {
		query = read + " FOR UPDATE"
	}
	var l c.Ledger
	l.Limit.Tokens = math.MaxInt64
	err := tx.Raw(query, p).Row().Scan(&l.Limit.Cost, &l.Used.Tokens, &l.Used.Cost, &l.Reserved.Tokens, &l.Reserved.Cost, &l.Calls, &l.Failed, &l.Unknown)
	return l, err
}
func (s *ShadowStore) ExperimentLedger(ctx context.Context, p string) (c.Ledger, error) {
	l, err := phaseLedger(s.db.WithContext(ctx), p, false)
	if errors.Is(err, sql.ErrNoRows) {
		return c.Ledger{}, nil
	}
	return l, err
}
func savePhase(tx *gorm.DB, p string, l c.Ledger) error {
	return shadowCAS(tx.Exec("UPDATE cog_experiment_budget SET used_tokens=?,used_cost_micros=?,reserved_tokens=?,reserved_cost_micros=?,call_count=?,failed_call_count=?,unknown_call_count=?,updated_at=now() WHERE phase=?", l.Used.Tokens, l.Used.Cost, l.Reserved.Tokens, l.Reserved.Cost, l.Calls, l.Failed, l.Unknown, p))
}
func (s *ShadowStore) ReserveExperiment(ctx context.Context, q c.Experiment) error {
	r, err := q.New(time.Now())
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *gorm.DB) error {
		if err := tx.Exec("INSERT INTO cog_experiment_budget(phase,hard_limit_cost_micros) VALUES(?,?) ON CONFLICT DO NOTHING", q.Phase, c.PhaseLimit).Error; err != nil {
			return err
		}
		l, err := phaseLedger(tx, q.Phase, true)
		if err != nil {
			return err
		}
		res := tx.Exec(`INSERT INTO cog_experiment_reservation(reservation_id,phase,purpose,run_tag,attempt_id,state,est_tokens,est_cost_micros,expires_at)
 VALUES(?,?,?,?,?,'reserved',?,?,?) ON CONFLICT DO NOTHING`, q.ID, q.Phase, q.Purpose, q.RunTag, q.AttemptID, q.Estimate.Tokens, q.Estimate.Cost, r.ExpiresAt)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			var ok bool
			if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM cog_experiment_reservation WHERE reservation_id=? AND phase=? AND purpose=? AND run_tag=? AND attempt_id=? AND state IN ('reserved','in_flight') AND est_tokens=? AND est_cost_micros=? AND expires_at=?)`, q.ID, q.Phase, q.Purpose, q.RunTag, q.AttemptID, q.Estimate.Tokens, q.Estimate.Cost, r.ExpiresAt).Row().Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return c.ErrBudget
			}
			return nil
		}
		r.Hourly.Cost = min(l.Limit.Cost, c.PhaseLimit)
		if err := r.Admit(&l, 0); err != nil {
			return err
		}
		return savePhase(tx, q.Phase, l)
	})
}
func (s *ShadowStore) StartExperiment(ctx context.Context, id string) error {
	res := s.db.WithContext(ctx).Exec("UPDATE cog_experiment_reservation SET state='in_flight',updated_at=now() WHERE reservation_id=? AND state='reserved' AND expires_at>clock_timestamp()", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return c.ErrBudget
	}
	return nil
}
func (s *ShadowStore) finishExperiment(ctx context.Context, id string, u c.Usage, at time.Time, reconcile bool) error {
	return s.write(ctx, func(tx *gorm.DB) error {
		var r c.Reservation
		var p string
		err := tx.Raw("SELECT phase,state,est_tokens,est_cost_micros,actual_tokens,actual_cost_micros,reconciled,expires_at FROM cog_experiment_reservation WHERE reservation_id=? FOR UPDATE", id).Row().Scan(&p, &r.State, &r.Estimate.Tokens, &r.Estimate.Cost, &r.Actual.Tokens, &r.Actual.Cost, &r.Reconciled, &r.ExpiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return c.ErrBudget
		}
		if err != nil {
			return err
		}
		l, err := phaseLedger(tx, p, true)
		if err != nil {
			return err
		}
		if err := r.FinishExperiment(&l, u, at, reconcile); err != nil {
			return err
		}
		if err := savePhase(tx, p, l); err != nil {
			return err
		}
		return shadowCAS(tx.Exec("UPDATE cog_experiment_reservation SET state=?,actual_tokens=?,actual_cost_micros=?,reconciled=?,updated_at=now() WHERE reservation_id=?", r.State, r.Actual.Tokens, r.Actual.Cost, r.Reconciled, id))
	})
}
func (s *ShadowStore) SettleExperiment(ctx context.Context, id string, u c.Usage) error {
	return s.finishExperiment(ctx, id, u, time.Time{}, false)
}
func (s *ShadowStore) Reconcile(ctx context.Context, id string, u c.Usage) error {
	return s.finishExperiment(ctx, id, u, time.Time{}, true)
}
func (s *ShadowStore) recoverExperiments(ctx context.Context, at time.Time) error {
	var ids []string
	if err := s.db.WithContext(ctx).Raw("SELECT reservation_id FROM cog_experiment_reservation WHERE state IN ('reserved','in_flight') AND expires_at<=?", at).Scan(&ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.finishExperiment(ctx, id, c.Usage{}, at, false); err != nil {
			return err
		}
	}
	return nil
}
