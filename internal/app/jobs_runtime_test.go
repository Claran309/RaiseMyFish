package app

import (
	"context"
	"errors"
	"testing"
)

func TestA2Retry(t *testing.T) {
	for _, limit := range []int{1, 3} {
		n := 0
		err := retryRuntime(t.Context(), func() error {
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
	if !errors.Is(retryRuntime(ctx, func() error { t.Fatal("取消后重试"); return nil }), context.Canceled) {
		t.Fatal("未退出")
	}
}
