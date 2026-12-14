package inmem_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/runtime/shadowcog"
)

func budgetRace(t *testing.T, f fixture) {
	ctx := f.ctx
	limit := c.Amount{Tokens: 20, Cost: 20}
	q := c.BudgetRequest{ReservationID: "res", RunID: "run", AttemptID: "attempt", Estimate: c.Amount{Tokens: 12, Cost: 8}, Hourly: limit, Daily: limit, ExpiresAt: time.Now().Add(time.Minute)}
	r, err := f.ReserveBudget(ctx, q)
	check(t, err)
	same, err := f.ReserveBudget(ctx, q)
	check(t, err)
	if same != r {
		t.Fatal("预占不幂等")
	}
	bad := q
	bad.Estimate.Tokens++
	_, err = f.ReserveBudget(ctx, bad)
	rejected(t, err)
	bad.AttemptID = "other"
	bad.ReservationID = "other"
	for _, e := range []c.Amount{{Tokens: 9, Cost: 1}, {Tokens: 1, Cost: 13}} {
		bad.Estimate = e
		_, err = f.ReserveBudget(ctx, bad)
		rejected(t, err)
	}
	bad.Estimate = c.Amount{Tokens: 1, Cost: 1}
	blocked := bad
	blocked.Daily.Cost = 0
	_, err = f.ReserveBudget(ctx, blocked)
	rejected(t, err)
	_, err = f.ReserveBudget(ctx, bad)
	check(t, err)
	var wg sync.WaitGroup
	var permits atomic.Int32
	for range 8 {
		wg.Go(func() {
			if f.MarkInFlight(ctx, "res") == nil {
				permits.Add(1)
			}
		})
	}
	wg.Wait()
	if permits.Load() != 1 {
		t.Fatal(permits.Load())
	}
	for i := range 8 {
		wg.Go(func() {
			var err error
			if i%2 == 0 {
				err = f.RecoverExpiredReservations(ctx, time.Now().Add(48*time.Hour))
			} else {
				err = f.SettleBudget(ctx, "res", c.Usage{Unknown: true})
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	rejected(t, f.MarkInFlight(ctx, "other"))
	rejected(t, f.MarkInFlight(ctx, "res"))
	rejected(t, func() error { _, err := f.ReserveBudget(ctx, q); return err }())
	for _, w := range r.Windows() {
		l, err := f.BudgetWindow(ctx, w)
		check(t, err)
		if l.Reserved != (c.Amount{}) || l.Used != q.Estimate || l.Unknown != 1 || l.Calls != 1 {
			t.Fatal(l)
		}
	}
	for range 4 {
		wg.Go(func() {
			if err := f.SettleBudget(ctx, "res", c.Usage{Prompt: 20, Completion: 4, Cost: 5}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, w := range r.Windows() {
		l, err := f.BudgetWindow(ctx, w)
		check(t, err)
		if l.Used.Tokens != 24 || l.Used.Cost != 8 || l.Calls != 1 {
			t.Fatal(l)
		}
	}
}
func retryRun(t *testing.T, f fixture) {
	x := f.start("again", "l2")
	for _, code := range []string{"failed", "budget_blocked", "conflict", "rejected"} {
		check(t, f.AuditFailure(f.ctx, x, code))
		check(t, f.ConsolidationQueue().Retry(f.ctx, x.JobID, x.Generation, code, time.Now().Add(-time.Second)))
		y := f.claim(x.Request)
		if y.Attempt() == x.Attempt() || y.Snapshot.CoveredFromSeq != 0 {
			t.Fatal("重试代次或游标错误")
		}
		x = y
	}
	f.apply(x)
	stats, err := f.ConsolidationStatus(f.ctx)
	check(t, err)
	if stats.Success != 1 || stats.Failures != 4 {
		t.Fatal(stats)
	}
}
func convergeRun(t *testing.T, f fixture) {
	req := f.request("durable", "l2")
	f.enqueue(req)
	var calls int
	runner := shadowcog.NewConsolidationRunner(lostReply{f}, script(func(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
		calls++
		return shadowcog.MockReasoner{}.Propose(ctx, in)
	}))
	check(t, runner.Step(f.ctx))
	f.enqueue(req)
	check(t, runner.Step(f.ctx))
	stats, err := f.ConsolidationStatus(f.ctx)
	check(t, err)
	if calls != 1 || stats.Success != 1 || stats.Pending != 0 || stats.UsedTokens == 0 {
		t.Fatal(calls, stats)
	}
}

// 模拟数据库已提交但调用者没有收到结果。
type lostReply struct{ combined }

func (s lostReply) CommitConsolidation(ctx context.Context, x c.ConsolidationCommit) (c.ConsolidationResult, error) {
	_, err := s.combined.CommitConsolidation(ctx, x)
	if err == nil {
		err = errors.New("回包丢失")
	}
	return c.ConsolidationResult{}, err
}
