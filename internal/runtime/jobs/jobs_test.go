package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/obs"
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

type spyStore struct {
	jobs.Store
	mu          sync.Mutex
	claimLimits []int
	renewCount  int
	deadErr     error
	completeCnt int
	retryCnt    int
	deadCnt     int
}

func (s *spyStore) Claim(ctx context.Context, owner string, limit int, now time.Time) ([]jobs.Job, error) {
	s.mu.Lock()
	s.claimLimits = append(s.claimLimits, limit)
	s.mu.Unlock()
	return s.Store.Claim(ctx, owner, limit, now)
}

func (s *spyStore) Renew(ctx context.Context, id string, gen int64, until time.Time) error {
	s.mu.Lock()
	s.renewCount++
	s.mu.Unlock()
	return s.Store.Renew(ctx, id, gen, until)
}

func (s *spyStore) Complete(ctx context.Context, id string, gen int64) error {
	s.mu.Lock()
	s.completeCnt++
	s.mu.Unlock()
	return s.Store.Complete(ctx, id, gen)
}

func (s *spyStore) Retry(ctx context.Context, id string, gen int64, code string, runAt time.Time) error {
	s.mu.Lock()
	s.retryCnt++
	s.mu.Unlock()
	return s.Store.Retry(ctx, id, gen, code, runAt)
}

func (s *spyStore) Dead(ctx context.Context, job jobs.Job, code string) error {
	s.mu.Lock()
	s.deadCnt++
	err := s.deadErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.Store.Dead(ctx, job, code)
}

func TestRunnerStepClaimsPerSlotWithoutHoarding(t *testing.T) {
	base := inmem.New().Jobs
	spy := &spyStore{Store: base}
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	for i := 0; i < 2; i++ {
		if _, err := base.Enqueue(ctx, "ok", json.RawMessage(`{}`), now); err != nil {
			t.Fatal(err)
		}
	}
	runner, err := jobs.NewRunner(spy, map[string]jobs.Handler{
		"ok": func(context.Context, jobs.Job) error { return nil },
	}, "worker-a", 3, nil, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	n, err := runner.Step(ctx, 8)
	if err != nil || n != 2 {
		t.Fatalf("执行数量错误：n=%d err=%v", n, err)
	}
	for idx, lim := range spy.claimLimits {
		if lim != 1 {
			t.Fatalf("第 %d 次 Claim 应按单槽位领取(1)，实际 limit=%d", idx+1, lim)
		}
	}
}

func TestRunnerDeadReturnsStoreError(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	injected := errors.New("死信库写入失败")

	t.Run("unknown_job_kind", func(t *testing.T) {
		base := inmem.New().Jobs
		spy := &spyStore{Store: base, deadErr: injected}
		metrics := obs.NewMetrics(16)
		if _, err := base.Enqueue(ctx, "missing", json.RawMessage(`{}`), now); err != nil {
			t.Fatal(err)
		}
		runner, err := jobs.NewRunner(spy, nil, "worker-a", 1, metrics, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		n, err := runner.Step(ctx, 1)
		if !errors.Is(err, injected) {
			t.Fatalf("Runner.dead 应返回写死信失败错误：n=%d err=%v", n, err)
		}
	})

	t.Run("max_attempts", func(t *testing.T) {
		base := inmem.New().Jobs
		spy := &spyStore{Store: base, deadErr: injected}
		if _, err := base.Enqueue(ctx, "fail", json.RawMessage(`{}`), now); err != nil {
			t.Fatal(err)
		}
		runner, err := jobs.NewRunner(spy, map[string]jobs.Handler{
			"fail": func(context.Context, jobs.Job) error { return errors.New("boom") },
		}, "worker-a", 1, nil, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		n, err := runner.Step(ctx, 1)
		if !errors.Is(err, injected) {
			t.Fatalf("达到最大重试写死信失败时应返回错误：n=%d err=%v", n, err)
		}
	})
}

func TestRunnerSlowJobRenewsLeaseAndCompletes(t *testing.T) {
	base := inmem.New().Jobs
	spy := &spyStore{Store: base}
	ctx := context.Background()
	var clockMu sync.Mutex
	clockNow := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clockNow
	}

	if _, err := base.Enqueue(ctx, "slow", json.RawMessage(`{}`), clockNow); err != nil {
		t.Fatal(err)
	}
	runner, err := jobs.NewRunner(spy, map[string]jobs.Handler{
		"slow": func(runCtx context.Context, _ jobs.Job) error {
			// 等待续租至少触发一次，同时推进虚拟时钟超过最初租约
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				spy.mu.Lock()
				rc := spy.renewCount
				spy.mu.Unlock()
				if rc >= 2 {
					return nil
				}
				clockMu.Lock()
				clockNow = clockNow.Add(15 * time.Second)
				clockMu.Unlock()
				select {
				case <-runCtx.Done():
					return runCtx.Err()
				case <-time.After(15 * time.Millisecond):
				}
			}
			return errors.New("未观测到慢任务续租")
		},
	}, "worker-slow", 3, nil, getNow)
	if err != nil {
		t.Fatal(err)
	}
	runner.SetLease(time.Minute, 10*time.Millisecond)

	n, err := runner.Step(ctx, 1)
	if err != nil || n != 1 {
		t.Fatalf("慢任务续租完成后应成功：n=%d err=%v", n, err)
	}
	spy.mu.Lock()
	renewed := spy.renewCount
	spy.mu.Unlock()
	if renewed < 2 {
		t.Fatalf("期望至少触发 2 次续租，实际 %d", renewed)
	}
}

func TestRunnerLeaseLostDuringExecutionCancelsAndDoesNotRetry(t *testing.T) {
	base := inmem.New().Jobs
	spy := &spyStore{Store: base}
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	if _, err := base.Enqueue(ctx, "slow-lost", json.RawMessage(`{}`), now); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	takeoverDone := make(chan struct{})
	var handlerCanceled atomic.Bool

	runner, err := jobs.NewRunner(spy, map[string]jobs.Handler{
		"slow-lost": func(runCtx context.Context, _ jobs.Job) error {
			close(started)
			<-takeoverDone
			select {
			case <-runCtx.Done():
				handlerCanceled.Store(true)
				return runCtx.Err()
			case <-time.After(2 * time.Second):
				return errors.New("失租后未取消处理器上下文")
			}
		},
	}, "worker-old", 3, nil, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	runner.SetLease(time.Minute, 10*time.Millisecond)

	errCh := make(chan error, 1)
	go func() {
		_, stepErr := runner.Step(ctx, 1)
		errCh <- stepErr
	}()

	<-started
	// 另一个执行者在租约过期后接管该任务
	reclaimed, err := base.Claim(ctx, "worker-new", 1, now.Add(5*time.Minute))
	if err != nil || len(reclaimed) != 1 || reclaimed[0].Generation != 2 {
		t.Fatalf("新执行者接管失败：%+v %v", reclaimed, err)
	}
	close(takeoverDone)

	stepErr := <-errCh
	if !errors.Is(stepErr, jobs.ErrLeaseLost) {
		t.Fatalf("失租应返回 ErrLeaseLost：got=%v", stepErr)
	}
	if !handlerCanceled.Load() {
		t.Fatal("续租发现失租后应取消处理器上下文")
	}
	spy.mu.Lock()
	completeCnt, retryCnt, deadCnt := spy.completeCnt, spy.retryCnt, spy.deadCnt
	spy.mu.Unlock()
	if completeCnt != 0 || retryCnt != 0 || deadCnt != 0 {
		t.Fatalf("失租中断后不得调用 Complete/Retry/Dead：complete=%d retry=%d dead=%d", completeCnt, retryCnt, deadCnt)
	}
	// 新执行者应能正常完成任务，未被旧执行者污染
	if err := base.Complete(ctx, reclaimed[0].ID, reclaimed[0].Generation); err != nil {
		t.Fatalf("新执行者 Complete 失败：%v", err)
	}
}
