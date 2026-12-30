package selfperception

import (
	"RaiseMyFish/internal/core/self"
	"context"
	"sync"
	"time"
)

type billingState struct {
	mu         sync.Mutex
	view       self.Billing
	generation uint64
}

func (s *Service) Billing() self.Billing {
	if s == nil {
		return self.Billing{Status: "unknown"}
	}
	b := &s.billing
	b.mu.Lock()
	defer b.mu.Unlock()
	v := b.view
	if v.HTTP402 {
		v.Status = "insufficient"
	} else if v.Status == "" {
		v.Status = "unknown"
	}
	return v
}

// RecordBillingError 只接收状态码与时间，避免错误原文进入公开快照。
func (s *Service) RecordBillingError(code int, at time.Time) {
	if s == nil || code != 402 {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	b := &s.billing
	b.mu.Lock()
	defer b.mu.Unlock()
	if at.Before(b.view.Last402) {
		return
	}
	b.generation++
	b.view.HTTP402 = true
	b.view.Last402 = at.UTC()
	b.view.Balance = ""
	b.view.Currency = ""
}

func (s *Service) checkBalance(ctx context.Context, p self.BalanceProbe) {
	b := &s.billing
	b.mu.Lock()
	generation := b.generation
	b.mu.Unlock()
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result := p.Probe(call)
	b.mu.Lock()
	defer b.mu.Unlock()
	// 探测期间新发生的 402 优先，旧响应不得清除告警。
	if b.generation != generation {
		return
	}
	result.Last402 = b.view.Last402
	result.CheckedAt = time.Now().UTC()
	if result.HTTP402 {
		result.Last402 = result.CheckedAt
	}
	result.HTTP402 = result.HTTP402 || b.view.HTTP402 && result.Status != "available"
	b.view = result
}

func (s *Service) RunBalanceProbe(ctx context.Context, p self.BalanceProbe) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		s.checkBalance(ctx, p)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
