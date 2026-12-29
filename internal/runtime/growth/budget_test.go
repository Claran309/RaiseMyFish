package growth

import (
	"errors"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
)

func TestBudgetRetentionAndRollback(t *testing.T) {
	p := NewDailyBudgetPool(1000000, 0.15, 0, 0)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reserve := func(at time.Time) *BudgetReservation {
		t.Helper()
		r, err := p.Reserve(at, 0, 0, 10, 2)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a, b := reserve(start), reserve(start)
	latest := start.Add(30 * 24 * time.Hour)
	for at := start.Add(time.Hour); !at.After(latest); at = at.Add(time.Hour) {
		if _, _, err := p.Settle(reserve(at), 0, 0, 5, 1, false); err != nil {
			t.Fatal(err)
		}
	}
	if d, h := p.Reserved(start); d != 24 || h != 24 {
		t.Fatalf("在途预留丢失 %d/%d", d, h)
	}
	p.Release(b)
	if _, _, err := p.Settle(a, 0, 0, 7, 1, false); err != nil {
		t.Fatal(err)
	}
	if p.Used(start) != 23*6+8 || p.HourlyUsed(start) != 8 {
		t.Fatal("跨窗口结算未回写原窗口")
	}
	p.Release(reserve(latest))
	if len(p.dayWindows) != 7 || len(p.hourWindows) != 48 {
		t.Errorf("窗口数量 %d/%d", len(p.dayWindows), len(p.hourWindows))
	}
	if p.Used(latest.AddDate(0, 0, -6)) != 24*6 || p.Used(latest.AddDate(0, 0, -7)) != 0 {
		t.Error("日窗口回收边界错误")
	}
	oldest := latest.Add(-47 * time.Hour)
	p.Release(reserve(oldest))
	if p.HourlyUsed(oldest) != 6 || p.HourlyUsed(oldest.Add(-time.Hour)) != 0 {
		t.Error("小时窗口回收边界错误")
	}
	for _, at := range []time.Time{oldest.Add(-time.Nanosecond), start} {
		if r, err := p.Reserve(at, 0, 0, 1, 1); r != nil || !errors.Is(err, c.ErrGrowthBudgetExceeded) {
			t.Errorf("回拨未拒绝 %v: %v", at, err)
		}
	}
}
