//go:build integration

package pg_test

import (
	"context"
	"errors"
	"gorm.io/gorm"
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

func TestPG17AutonomySessionCaps(t *testing.T) {
	_, s := openIsolatedAutonomyPG(t, 4)
	create := func(owner, world string, at time.Time, want error) {
		t.Helper()
		_, err := s.CreateSession(basepg.WithSimNow(t.Context(), at), pg.CreateSessionParams{OwnerPersonID: owner, WorldID: world})
		if !errors.Is(err, want) {
			t.Errorf("%s %s %v: got %v want %v", owner, world, at, err, want)
		}
	}
	midnight := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)
	create("cool", "a", midnight.Add(-time.Minute), nil)
	var wg sync.WaitGroup
	for _, world := range []string{"b", "c", "d"} {
		wg.Go(func() { create("cool", world, midnight, pg.ErrBudgetExceeded) })
	}
	wg.Wait()
	create("quiet", "a", midnight.Add(time.Hour), pg.ErrBudgetExceeded)
	for i, w := range []string{"a", "b", "c", "d", "e"} {
		create("daily", w, midnight.Add(8*time.Hour+time.Duration(i)*90*time.Minute), nil)
	}
	create("daily", "f", midnight.Add(16*time.Hour), pg.ErrBudgetExceeded)
}

func TestPG17AutonomyHandoffAndRollingTime(t *testing.T) {
	_, s := openIsolatedAutonomyPG(t, 5)
	start := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	const owner = "time"
	for i, w := range []string{"a", "b", "c", "d", "e", "f"} {
		at := start.Add(time.Duration(i) * 100 * time.Minute)
		ctx := basepg.WithSimNow(t.Context(), at)
		sess, e := s.CreateSession(ctx, pg.CreateSessionParams{OwnerPersonID: owner, WorldID: w})
		if e != nil {
			t.Fatal(e)
		}
		for n := 0; n < 5; n++ {
			ticket, ok, e := s.ClaimNextTicket(ctx, "w", 0)
			if e != nil || !ok || ticket.AttemptCount != 1 {
				t.Fatalf("正常恢复不应消耗重试次数 %v %v", ticket, e)
			}
			p := pg.TransitionSessionParams{OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "w", FencingToken: ticket.FencingToken, TargetStatus: pg.SessionStatusPausedHandoff}
			if n == 4 {
				if _, e = s.RenewLease(ctx, pg.RenewLeaseParams{OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "w", FencingToken: ticket.FencingToken, ActiveElapsedDeltaMS: 60000}); i == 5 {
					if !errors.Is(e, pg.ErrBudgetExceeded) {
						t.Fatalf("跨日滚动时长未拦截 %v", e)
					}
					return
				} else if e != nil {
					t.Fatal(e)
				}
				if _, e = s.SaveCheckpoint(ctx, pg.SaveCheckpointParams{OwnerPersonID: owner, SessionID: sess.ID, LeaseOwner: "w", FencingToken: ticket.FencingToken, ActiveElapsedDeltaMS: 60000, CheckpointJSON: []byte("{}")}); e != nil {
					t.Fatal(e)
				}
				p.TargetStatus = pg.SessionStatusCompleted
				p.ActiveElapsedDeltaMS = 60000
			}
			if _, e = s.TransitionSessionStatus(ctx, p); e != nil {
				t.Fatal(e)
			}
			if n < 4 {
				p.TargetStatus = pg.SessionStatusQueued
				if _, e = s.TransitionSessionStatus(ctx, p); e != nil {
					t.Fatal(e)
				}
			}
		}
	}
}

// 让续租事务真实等待另一连接的行锁，证明事务开始时的时间戳不能复活过期租约。
func TestPG17AutonomyBlockedRenewal(t *testing.T) {
	db, s := openIsolatedAutonomyPG(t, 4)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const owner = "blocked"
	sim := basepg.WithSimNow(ctx, time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC))
	sess, err := s.CreateSession(sim, pg.CreateSessionParams{OwnerPersonID: owner, WorldID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ticket, ok, err := s.ClaimNextTicket(ctx, "w", 0)
	if err != nil || !ok {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	err = db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Exec("UPDATE autonomous_sessions SET lease_until=clock_timestamp()+interval '1 second' WHERE id=?", sess.ID).Error; e != nil {
			return e
		}
		go func() {
			_, e := s.RenewLease(ctx, pg.RenewLeaseParams{OwnerPersonID: owner, SessionID: sess.ID, FencingToken: ticket.FencingToken, LeaseOwner: "w"})
			done <- e
		}()
		for {
			var waiting bool
			if e := db.DB.WithContext(ctx).Raw("SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%autonomous_sessions%FOR UPDATE%')").Row().Scan(&waiting); e != nil {
				return e
			}
			if waiting {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		return tx.Exec("SELECT pg_sleep(1.05)").Error
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := <-done; !errors.Is(e, pg.ErrLeaseExpired) {
		t.Fatalf("行锁释放后应拒绝过期续租: %v", e)
	}
}

func TestPG17AutonomyPreemptAndDeadline(t *testing.T) {
	_, s := openIsolatedAutonomyPG(t, 4)
	at := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	ctx := basepg.WithSimNow(t.Context(), at)
	deadline := at.Add(20 * time.Second)
	for _, owner := range []string{"deadline", "preempt"} {
		sess, e := s.CreateSession(ctx, pg.CreateSessionParams{OwnerPersonID: owner, WorldID: "test", HardDeadlineAt: &deadline})
		if e != nil {
			t.Fatal(e)
		}
		tk, ok, e := s.ClaimNextTicket(ctx, "w", time.Second)
		if e != nil || !ok || tk.SessionID != sess.ID {
			t.Fatal(e)
		}
		later := basepg.WithSimNow(t.Context(), deadline)
		want := pg.ErrLeaseExpired
		if owner == "preempt" {
			if _, e = s.RequestPreempt(ctx, owner, sess.ID, "chat"); e != nil {
				t.Fatal(e)
			}
			later = basepg.WithSimNow(t.Context(), at.Add(2*time.Second))
			tk, ok, e = s.ClaimNextTicket(later, "w", 0)
			if e != nil || !ok || tk.SessionID != sess.ID {
				t.Fatal(e)
			}
			want = pg.ErrInvalidTransition
		} else {
			tk, ok, e = s.ClaimNextTicket(basepg.WithSimNow(t.Context(), at.Add(2*time.Second)), "w", 0)
			if e != nil || !ok {
				t.Fatal(e)
			}
		}
		if _, _, e = s.BeginStepAttempt(later, pg.BeginStepAttemptParams{OwnerPersonID: owner, SessionID: sess.ID, StepSeq: 1, AffordanceID: "view", FencingToken: tk.FencingToken}); !errors.Is(e, want) {
			t.Fatalf("开步 %s %v", owner, e)
		}
		if _, e = s.ReserveBudget(later, pg.ReserveBudgetParams{OwnerPersonID: owner, SessionID: sess.ID, FencingToken: tk.FencingToken, Tokens: 1, IdempotencyKey: "try"}); !errors.Is(e, want) {
			t.Fatalf("预留 %s %v", owner, e)
		}
	}
}
