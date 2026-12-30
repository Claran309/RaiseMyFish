package selfperception

import (
	"RaiseMyFish/internal/core/self"
	"context"
	"testing"
	"time"
)

type balanceFunc func() self.Billing

func (f balanceFunc) Probe(context.Context) self.Billing { return f() }
func TestS4BillingRecovery(t *testing.T) {
	s := new(Service)
	s.RecordBillingError(500, time.Now())
	if s.Billing().HTTP402 {
		t.Fatal("误报")
	}
	s.RecordBillingError(402, time.Now())
	s.checkBalance(t.Context(), balanceFunc(func() self.Billing { return self.Billing{Status: "unsupported"} }))
	if !s.Billing().HTTP402 {
		t.Fatal("不支持查询时丢失告警")
	}
	s.checkBalance(t.Context(), balanceFunc(func() self.Billing {
		s.RecordBillingError(402, time.Now())
		return self.Billing{Status: "available"}
	}))
	if !s.Billing().HTTP402 {
		t.Fatal("过期响应误清告警")
	}
	s.checkBalance(t.Context(), balanceFunc(func() self.Billing { return self.Billing{Status: "available"} }))
	if v := s.Billing(); v.HTTP402 || v.CheckedAt.IsZero() || v.Last402.IsZero() {
		t.Fatal(v)
	}
}
