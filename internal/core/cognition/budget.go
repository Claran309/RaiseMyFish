package cognition

import (
	"context"
	"errors"
	"math"
	"time"
)

type Amount struct{ Tokens, Cost int64 }
type Usage struct {
	Prompt, Completion, Cost int64
	Unknown, Failed          bool
}

func (u Usage) Valid() bool {
	return u.Prompt >= 0 && u.Completion >= 0 && u.Cost >= 0 && u.Prompt <= math.MaxInt64-u.Completion
}

type BudgetRequest struct {
	ReservationID, RunID, AttemptID string
	Estimate, Hourly, Daily         Amount
	ExpiresAt                       time.Time
}
type Window struct{ Kind, Key string }
type Ledger struct {
	Limit, Used, Reserved  Amount
	Calls, Failed, Unknown int64
}
type Reservation struct {
	BudgetRequest
	HourKey, DayKey, State string
	Actual                 Amount
	Reconciled             bool
}
type BudgetStore interface {
	ReserveBudget(context.Context, BudgetRequest) (Reservation, error)
	MarkInFlight(context.Context, string) error
	SettleBudget(context.Context, string, Usage) error
	RecoverExpiredReservations(context.Context, time.Time) error
	BudgetWindow(context.Context, Window) (Ledger, error)
}

var ErrBudget = errors.New("budget_blocked")

func (r BudgetRequest) New(now time.Time) (Reservation, error) {
	r.ExpiresAt = r.ExpiresAt.UTC().Truncate(time.Microsecond)
	if !opaqueID(r.ReservationID) || !opaqueID(r.RunID) || !opaqueID(r.AttemptID) || !r.ExpiresAt.After(now) || r.Estimate.Tokens <= 0 || r.Estimate.Cost < 0 || r.Hourly.Tokens <= 0 || r.Hourly.Cost <= 0 || r.Daily.Tokens <= 0 || r.Daily.Cost <= 0 {
		return Reservation{}, ErrBudget
	}
	return Reservation{BudgetRequest: r, State: "reserved", HourKey: now.UTC().Format("2006010215"), DayKey: now.UTC().Format("20060102")}, nil
}
func (r Reservation) Windows() [2]Window {
	return [2]Window{{"hourly", r.HourKey}, {"daily", r.DayKey}}
}
func (r Reservation) Admit(l *Ledger, i int) error {
	limit := [2]Amount{r.Hourly, r.Daily}[i]
	if l.Limit != (Amount{}) && l.Limit != limit {
		return ErrBudget
	}
	l.Limit = limit
	e := r.Estimate
	if e.Tokens > limit.Tokens-l.Used.Tokens-l.Reserved.Tokens || e.Cost > limit.Cost-l.Used.Cost-l.Reserved.Cost {
		return ErrBudget
	}
	l.Reserved.Tokens += e.Tokens
	l.Reserved.Cost += e.Cost
	return nil
}

// Finish 同时计算两个窗口的差额。恢复只处理过期的非终态记录。
func (r *Reservation) Finish(ls *[2]Ledger, u Usage, recoverAt time.Time) error {
	if !u.Valid() {
		return ErrBudget
	}
	recovery := !recoverAt.IsZero()
	if recovery && (r.ExpiresAt.After(recoverAt) || r.State != "reserved" && r.State != "in_flight") {
		return nil
	}
	delta := Amount{u.Prompt + u.Completion, u.Cost}
	old := r.State
	switch old {
	case "settled":
		return nil
	case "unknown_settled":
		if u.Unknown {
			return nil
		}
		r.Reconciled = true
		r.State = "settled"
		r.Actual = delta
		delta = Amount{max(0, delta.Tokens-r.Estimate.Tokens), max(0, delta.Cost-r.Estimate.Cost)}
	case "reserved":
		if !recovery {
			return ErrBudget
		}
		r.State = "released"
		delta = Amount{}
	case "in_flight":
		r.State = "settled"
		if u.Unknown || recovery {
			r.State = "unknown_settled"
			delta = r.Estimate
		}
		r.Actual = delta
	default:
		return ErrBudget
	}
	for i := range ls {
		l := &ls[i]
		if old != "unknown_settled" {
			l.Reserved.Tokens -= r.Estimate.Tokens
			l.Reserved.Cost -= r.Estimate.Cost
		}
		if old == "in_flight" {
			l.Calls++
			if u.Failed {
				l.Failed++
			}
			if r.State == "unknown_settled" {
				l.Unknown++
			}
		}
		if delta.Tokens > math.MaxInt64-l.Used.Tokens || delta.Cost > math.MaxInt64-l.Used.Cost || l.Reserved.Tokens < 0 || l.Reserved.Cost < 0 {
			return ErrBudget
		}
		l.Used.Tokens += delta.Tokens
		l.Used.Cost += delta.Cost
	}
	return nil
}
