package app

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestA2Retry(t *testing.T) {
	for _, limit := range []int{1, 3} {
		n := 0
		err := retryRuntime(t.Context(), func(context.Context) error {
			n++
			if n <= limit {
				return errors.New("抖动")
			}
			return nil
		})
		if (err == nil) != (limit == 1) || n != min(limit+1, 3) {
			t.Fatal(n, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(retryRuntime(ctx, func(context.Context) error { t.Fatal("取消后重试"); return nil }), context.Canceled) {
		t.Fatal("未退出")
	}
}

func TestRetryTotalWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		err := retryRuntime(t.Context(), func(ctx context.Context) error {
			calls++
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(6 * time.Second):
				return errors.New("抖动")
			}
		})
		if !errors.Is(err, context.DeadlineExceeded) || calls != 2 || time.Since(start) != 10*time.Second {
			t.Fatal(err, calls, time.Since(start))
		}
	})
}
