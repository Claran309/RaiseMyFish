package pg_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	basepg "RaiseMyFish/internal/adapters/postgres"
	pg "RaiseMyFish/internal/autonomy/store/pg"
)

// 预留必须覆盖实际开销。相同回执重放与并发回收均不能重复扣账或释放。
func TestPG17AutonomySettleExpireRace(t *testing.T) {
	_, s := openIsolatedAutonomyPG(t, 12)
	t0 := time.Date(2026, 12, 28, 15, 59, 50, 0, time.UTC)
	ctx := basepg.WithSimNow(t.Context(), t0)
	const owner = "budget-race"
	session, err := s.CreateSession(ctx, pg.CreateSessionParams{OwnerPersonID: owner, WorldID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ticket, ok, err := s.ClaimNextTicket(ctx, "w", 0)
	if err != nil || !ok {
		t.Fatalf("领票 %v %v", ok, err)
	}
	p := pg.ReserveBudgetParams{OwnerPersonID: owner, SessionID: session.ID, LeaseOwner: "w", FencingToken: ticket.FencingToken, Tokens: 100, Calls: 1, IdempotencyKey: "a", TTL: time.Second, DailyTokenLimit: 200}
	first, err := s.ReserveBudget(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	p.IdempotencyKey = "b"
	p.TTL = time.Minute
	second, err := s.ReserveBudget(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	actual := pg.SettleBudgetParams{OwnerPersonID: owner, ReservationID: second.ID, FencingToken: ticket.FencingToken, LeaseOwner: "w", ActualTokens: 101, ActualCalls: 1}
	if _, err = s.SettleBudget(ctx, actual); !errors.Is(err, pg.ErrBudgetExceeded) {
		t.Fatalf("超额结算未被拒绝 %v", err)
	}
	actual.ActualTokens = 80
	later := basepg.WithSimNow(t.Context(), t0.Add(15*time.Second))
	stale := actual
	stale.ReservationID = first.ID
	if _, err = s.SettleBudget(later, stale); !errors.Is(err, pg.ErrReservationExpired) {
		t.Fatalf("过期未回收的预留仍可结算 %v", err)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, e := s.SettleBudget(later, actual); e != nil {
				t.Errorf("重放结算 %v", e)
			}
		})
		wg.Go(func() {
			if _, e := s.ExpireBudgetReservations(later, owner); e != nil {
				t.Errorf("回收 %v", e)
			}
		})
	}
	wg.Wait()
	b, err := s.GetBudgetBucket(ctx, owner, time.Time{})
	if err != nil || b.TokensCommitted != 80 || b.CallsCommitted != 1 || b.CallsReserved != 0 || b.TokensReserved != 0 {
		t.Fatalf("并发后原桶不守恒 %+v %v", b, err)
	}
	p.IdempotencyKey = "next-day"
	p.Tokens = 121
	if _, err = s.ReserveBudget(later, p); !errors.Is(err, pg.ErrBudgetExceeded) {
		t.Fatalf("跨日绕过滚动窗口 %v", err)
	}
}
