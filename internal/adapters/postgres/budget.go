package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"gorm.io/gorm"
)

func readLedger(tx *gorm.DB, w c.Window, lock bool) (c.Ledger, error) {
	const read = "SELECT hard_limit_tokens,hard_limit_cost_micros,used_tokens,used_cost_micros,reserved_tokens,reserved_cost_micros,call_count,failed_call_count,unknown_call_count FROM cog_budget_ledger WHERE window_kind=? AND window_key=?"
	query := read
	if lock {
		query = read + " FOR UPDATE"
	}
	var l c.Ledger
	err := tx.Raw(query, w.Kind, w.Key).Row().Scan(&l.Limit.Tokens, &l.Limit.Cost, &l.Used.Tokens, &l.Used.Cost, &l.Reserved.Tokens, &l.Reserved.Cost, &l.Calls, &l.Failed, &l.Unknown)
	return l, err
}
func (s *ShadowStore) BudgetWindow(ctx context.Context, w c.Window) (c.Ledger, error) {
	l, err := readLedger(s.db.WithContext(ctx), w, false)
	if errors.Is(err, sql.ErrNoRows) {
		return l, nil
	}
	return l, err
}
func storeLedgers(tx *gorm.DB, r c.Reservation, ls [2]c.Ledger) error {
	for i, w := range r.Windows() {
		l := ls[i]
		if err := shadowCAS(tx.Exec(`UPDATE cog_budget_ledger SET hard_limit_tokens=?,hard_limit_cost_micros=?,used_tokens=?,used_cost_micros=?,reserved_tokens=?,reserved_cost_micros=?,call_count=?,failed_call_count=?,unknown_call_count=?,updated_at=now() WHERE window_kind=? AND window_key=?`, l.Limit.Tokens, l.Limit.Cost, l.Used.Tokens, l.Used.Cost, l.Reserved.Tokens, l.Reserved.Cost, l.Calls, l.Failed, l.Unknown, w.Kind, w.Key)); err != nil {
			return err
		}
	}
	return nil
}
func lockReservation(tx *gorm.DB, id string) (c.Reservation, error) {
	var r c.Reservation
	err := tx.Raw(`SELECT reservation_id,run_id,attempt_id,hourly_window_key,daily_window_key,state,est_tokens,est_cost_micros,actual_tokens,actual_cost_micros,reconciled,expires_at FROM cog_budget_reservation WHERE reservation_id=? FOR UPDATE`, id).Row().Scan(&r.ReservationID, &r.RunID, &r.AttemptID, &r.HourKey, &r.DayKey, &r.State, &r.Estimate.Tokens, &r.Estimate.Cost, &r.Actual.Tokens, &r.Actual.Cost, &r.Reconciled, &r.ExpiresAt)
	r.ExpiresAt = r.ExpiresAt.UTC()
	return r, err
}
func (s *ShadowStore) ReserveBudget(ctx context.Context, q c.BudgetRequest) (c.Reservation, error) {
	r, err := q.New(time.Now().UTC())
	if err != nil {
		return r, err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(`INSERT INTO cog_budget_reservation(reservation_id,run_id,attempt_id,hourly_window_key,daily_window_key,state,est_tokens,est_cost_micros,expires_at)
 VALUES (?,?,?,?,?,'reserved',?,?,?) ON CONFLICT DO NOTHING`, r.ReservationID, r.RunID, r.AttemptID, r.HourKey, r.DayKey, r.Estimate.Tokens, r.Estimate.Cost, r.ExpiresAt)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			old, err := lockReservation(tx, r.ReservationID)
			if errors.Is(err, sql.ErrNoRows) {
				return c.ErrBudget
			}
			if err != nil {
				return err
			}
			if old.State != "reserved" && old.State != "in_flight" {
				return c.ErrBudget
			}
			for i, w := range old.Windows() {
				l, err := readLedger(tx, w, true)
				if err != nil {
					return err
				}
				if i == 0 {
					old.Hourly = l.Limit
				} else {
					old.Daily = l.Limit
				}
			}
			if old.BudgetRequest != r.BudgetRequest {
				return c.ErrBudget
			}
			r = old
			return nil
		}
		var ls [2]c.Ledger
		for i, w := range r.Windows() {
			limit := [2]c.Amount{r.Hourly, r.Daily}[i]
			if err := tx.Exec("INSERT INTO cog_budget_ledger(window_kind,window_key,hard_limit_tokens,hard_limit_cost_micros) VALUES (?,?,?,?) ON CONFLICT DO NOTHING", w.Kind, w.Key, limit.Tokens, limit.Cost).Error; err != nil {
				return err
			}
			l, err := readLedger(tx, w, true)
			if err != nil {
				return err
			}
			if err := r.Admit(&l, i); err != nil {
				return err
			}
			ls[i] = l
		}
		return storeLedgers(tx, r, ls)
	})
	if err != nil {
		return c.Reservation{}, err
	}
	return r, nil
}
func (s *ShadowStore) MarkInFlight(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockReservation(tx, id); err != nil {
			return err
		}
		now := time.Now().UTC()
		return shadowCAS(tx.Exec("UPDATE cog_budget_reservation SET state='in_flight',updated_at=? WHERE reservation_id=? AND state='reserved' AND expires_at>?", now, id, now))
	})
}
func (s *ShadowStore) finishBudget(ctx context.Context, id string, u c.Usage, at time.Time) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		r, err := lockReservation(tx, id)
		if err != nil {
			return err
		}
		var ls [2]c.Ledger
		for i, w := range r.Windows() {
			l, err := readLedger(tx, w, true)
			if err != nil {
				return err
			}
			ls[i] = l
		}
		before := r
		if err := r.Finish(&ls, u, at); err != nil {
			return err
		}
		if r == before {
			return nil
		}
		if err := storeLedgers(tx, r, ls); err != nil {
			return err
		}
		return shadowCAS(tx.Exec("UPDATE cog_budget_reservation SET state=?,actual_tokens=?,actual_cost_micros=?,reconciled=?,updated_at=now() WHERE reservation_id=?", r.State, r.Actual.Tokens, r.Actual.Cost, r.Reconciled, id))
	})
}
func (s *ShadowStore) SettleBudget(ctx context.Context, id string, u c.Usage) error {
	return s.finishBudget(ctx, id, u, time.Time{})
}
func (s *ShadowStore) RecoverExpiredReservations(ctx context.Context, at time.Time) error {
	if at.IsZero() {
		return c.ErrBudget
	}
	var ids []string
	if err := s.db.WithContext(ctx).Raw("SELECT reservation_id FROM cog_budget_reservation WHERE state IN ('reserved','in_flight') AND expires_at<=? ORDER BY expires_at", at).Scan(&ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.finishBudget(ctx, id, c.Usage{}, at); err != nil {
			return err
		}
	}
	return s.recoverExperiments(ctx, at)
}
