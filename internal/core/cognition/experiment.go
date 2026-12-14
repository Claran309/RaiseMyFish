package cognition

import (
	"context"
	"math"
	"time"
)

const PhaseLimit int64 = 5_000_000

type Experiment struct {
	Phase, Purpose, RunTag, AttemptID, ID string
	Estimate                              Amount
	ExpiresAt                             time.Time
}

type ExperimentStore interface {
	ReserveExperiment(context.Context, Experiment) error
	StartExperiment(context.Context, string) error
	SettleExperiment(context.Context, string, Usage) error
	Reconcile(context.Context, string, Usage) error
	RecoverExpiredReservations(context.Context, time.Time) error
	ExperimentLedger(context.Context, string) (Ledger, error)
}

func (q Experiment) New(now time.Time) (Reservation, error) {
	switch q.Purpose {
	case "probe", "l2_reflect", "g0_reply", "g1_reply", "judge":
	default:
		return Reservation{}, ErrBudget
	}
	if q.Phase != "dev" && q.Phase != "holdout" || q.Estimate.Cost <= 0 {
		return Reservation{}, ErrBudget
	}
	limit := Amount{math.MaxInt64, PhaseLimit}
	return (BudgetRequest{ReservationID: q.ID, RunID: q.RunTag, AttemptID: q.AttemptID, Estimate: q.Estimate, Hourly: limit, Daily: limit, ExpiresAt: q.ExpiresAt}).New(now)
}

// 实验只有一个永久窗口，复用普通预占的差额和幂等规则。
func (r *Reservation) FinishExperiment(l *Ledger, u Usage, at time.Time, reconcile bool) error {
	if !u.Valid() || u.Prompt+u.Completion == 0 || u.Cost == 0 {
		u = Usage{Unknown: true, Failed: u.Failed}
	}
	if reconcile && (u.Unknown || r.State != "unknown_settled" && !r.Reconciled) {
		return ErrBudget
	}
	if !reconcile && r.State == "unknown_settled" && !u.Unknown && at.IsZero() {
		return ErrBudget
	}
	ls := [2]Ledger{*l, *l}
	if err := r.Finish(&ls, u, at); err != nil {
		return err
	}
	*l = ls[0]
	return nil
}
