package cognition

import (
	"testing"
	"time"
)

func TestDynamicLimit(t *testing.T) {
	l := Ledger{Limit: Amount{10, 10}, Reserved: Amount{3, 3}}
	r := Reservation{BudgetRequest: BudgetRequest{Hourly: Amount{6, 6}, Estimate: Amount{2, 2}}}
	if err := r.Admit(&l, 0); err != nil || l.Limit != r.Hourly {
		t.Fatal("窗口调限失败", err)
	}
	r.Hourly = Amount{4, 4}
	if r.Admit(&l, 0) == nil {
		t.Fatal("降限后超额")
	}
}

func TestSignalGuards(t *testing.T) {
	s := Schedule{L2Enabled: true}.Defaults()
	now := time.Unix(100, 0)
	v, ok := (TriggerState{}).Admit(s, StateTrigger, "one", now)
	if !ok {
		t.Fatal("首次治理信号被拒绝")
	}
	if _, ok = v.Admit(s, StateTrigger, "two", now); ok {
		t.Fatal("冷却无效")
	}
	if _, ok = v.Admit(s, StateTrigger, "one", now.Add(s.Cooldown)); ok {
		t.Fatal("重复治理信号")
	}
	v.ConsecutiveNoops = s.MaxNoops
	if _, ok = v.Admit(s, IntentTrigger, "new", now.Add(s.Cooldown)); ok {
		t.Fatal("连续空转未熔断")
	}
	if s.Quiet != 90*time.Second || s.Backlog != 30 || s.MaxIntentChainDepth != 3 {
		t.Fatal("默认配置错误")
	}
}
