package toolruntime

import (
	"context"
	"testing"
	"time"
)

func TestPanicProbe(t *testing.T) {
	now := time.Now()
	r, _ := NewRegistry(Tool{Name: "probe", Run: func(context.Context, string, Scope) (Output, error) { panic("panic") }})
	r.SetCircuitBreaker(NewCircuitBreaker(func() time.Time { return now }))
	r.breaker.states["probe"] = &circuit{until: now}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("未触发 panic")
			}
		}()
		_, _ = r.execute(t.Context(), "probe", "", Scope{}, nil)
	}()
	if r.breaker.begin("probe") != nil {
		t.Fatal("未重新熔断")
	}
	now = now.Add(time.Minute)
	if r.breaker.begin("probe") == nil {
		t.Fatal("探针永久锁死")
	}
}
