package toolruntime

import (
	"sync"
	"time"
)

// 同一工具仅允许一个半开探针。用状态指针隔离上一代尚未完成的调用。
type circuit struct {
	failures int
	until    time.Time
	probing  bool
}

type CircuitBreaker struct {
	mu     sync.Mutex
	now    func() time.Time
	states map[string]*circuit
}

func NewCircuitBreaker(now func() time.Time) *CircuitBreaker {
	if now == nil {
		now = time.Now
	}
	return &CircuitBreaker{now: now, states: map[string]*circuit{}}
}

// SetCircuitBreaker 在启动前注入，可让多个目录共用同一熔断器。
func (r *Registry) SetCircuitBreaker(b *CircuitBreaker) {
	if b != nil {
		r.breaker = b
	}
}

func (b *CircuitBreaker) begin(name string) *circuit {
	b.mu.Lock()
	defer b.mu.Unlock()
	state := b.states[name]
	if state == nil {
		state = &circuit{}
		b.states[name] = state
	}
	if state.probing || b.now().Before(state.until) {
		return nil
	}
	state.probing = !state.until.IsZero()
	return state
}

func (b *CircuitBreaker) finish(name string, state *circuit, failed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.states[name] != state {
		return
	}
	if !failed {
		state.failures = 0
		state.probing = false
		state.until = time.Time{}
		return
	}
	state.failures++
	if state.probing || state.failures >= 5 {
		b.states[name] = &circuit{until: b.now().Add(30 * time.Second)}
	}
}
