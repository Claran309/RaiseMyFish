package app

import (
	"sync"

	coresilence "RaiseMyFish/internal/core/silence"
)

// inmemSilenceAudit 为内存后端提供并发安全的门控审计收集器。
type inmemSilenceAudit struct {
	mu      sync.Mutex
	records []coresilence.Decision
}

func newInmemSilenceAudit() *inmemSilenceAudit { return &inmemSilenceAudit{} }

func (a *inmemSilenceAudit) Record(d coresilence.Decision) bool {
	a.mu.Lock()
	a.records = append(a.records, d)
	a.mu.Unlock()
	return true
}

func (a *inmemSilenceAudit) Records() []coresilence.Decision {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]coresilence.Decision(nil), a.records...)
}

func (a *inmemSilenceAudit) Close() error { return nil }
