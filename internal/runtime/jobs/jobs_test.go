package jobs_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/runtime/jobs"
)

func TestRunnerRetryAndDead(t *testing.T) {
	store := inmem.New().Jobs
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := store.Enqueue(ctx, "flaky", json.RawMessage(`{"n":1}`), now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enqueue(ctx, "unknown", json.RawMessage(`{}`), now); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	runner, err := jobs.NewRunner(store, map[string]jobs.Handler{
		"flaky": func(context.Context, jobs.Job) error {
			if attempts.Add(1) == 1 {
				return context.DeadlineExceeded
			}
			return nil
		},
	}, "test", 3, nil, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if n, err := runner.Step(ctx, 10); err != nil || n != 2 {
		t.Fatalf("首次执行数量错误：%d %v", n, err)
	}
	ready, err := store.Claim(ctx, "test", 10, now.Add(time.Hour))
	if err != nil || len(ready) != 1 {
		t.Fatalf("失败任务应重试：%+v %v", ready, err)
	}
	dead, err := store.ListDead(ctx, 10)
	if err != nil || len(dead) != 1 {
		t.Fatalf("未知任务应进死信：%+v %v", dead, err)
	}
}
