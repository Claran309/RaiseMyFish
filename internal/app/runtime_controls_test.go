package app

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/core/perception"
)

type stubWatchSource struct {
	calls atomic.Int64
}

func (s *stubWatchSource) Observe(_ context.Context, streamID string) (perception.Observation, error) {
	n := s.calls.Add(1)
	now := time.Now().UTC()
	return perception.Observation{
		ID:       "obs-ctrl-" + time.Now().Format("150405.000000"),
		Source:   "stub_watch",
		Modality: perception.ModalityVideo,
		StreamID: streamID,
		ThreadID: perception.LiveThreadID(streamID),
		Start:    now.Add(-time.Second),
		End:      now,
		Summary:  "测试看播画面观察",
		Salience: 0.7,
		Confidence: func() float64 {
			if n > 0 {
				return 0.9
			}
			return 0.5
		}(),
	}, nil
}

func TestAppStartStopWatchAndGracefulShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	src := &stubWatchSource{}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", WatchSource: src, WatchStreamID: "1992099976",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())

	a.Config.Watch.Enabled = true
	a.Config.Watch.AutoStart = false
	a.Config.Watch.RoomID = "1992099976"
	a.Config.Watch.IntervalSeconds = 1
	a.Config.Watch.VisionEnabled = true
	a.Config.Watch.AudioEnabled = false
	a.watch = newWatchRuntime(WatchStatus{
		Enabled: true, CanStart: true, AutoStart: false,
		RoomID: "1992099976", State: "stopped", Modalities: "vision_only",
	})

	runDone := make(chan error, 1)
	go func() {
		runDone <- a.Run(ctx, 200*time.Millisecond)
	}()

	select {
	case <-a.Started():
	case <-time.After(5 * time.Second):
		t.Fatal("App.Run 启动超时")
	}

	// 1. AutoStart=false 时初始未运行，但 CanStart=true。
	st := a.WatchStatus()
	if st.Running || !st.CanStart || st.State != "stopped" {
		t.Fatalf("初始看播状态不符：%+v", st)
	}

	// 2. 通过 StartWatch 手动开启看播，应真正触发感知并写入观察。
	if _, err := a.StartWatch(ctx, "operator", "start_test"); err != nil {
		t.Fatalf("启动看播失败：%v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && src.calls.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if src.calls.Load() == 0 {
		t.Fatal("启动看播后未触发任何看播观察")
	}
	if !a.WatchStatus().Running {
		t.Fatalf("启动后看播应处于 running：%+v", a.WatchStatus())
	}

	// 3. 通过 StopWatch 停止看播，主进程仍存活且状态变为 stopped。
	stopped, err := a.StopWatch(ctx, "operator", "stop_test")
	if err != nil {
		t.Fatalf("停止看播失败：%v", err)
	}
	if stopped.Running || stopped.State != "stopped" {
		t.Fatalf("停止后看播状态不符：%+v", stopped)
	}
	select {
	case err := <-runDone:
		t.Fatalf("停止看播不应关闭主进程：err=%v", err)
	default:
	}

	// 4. 停止后可以再次启动看播。
	restarted, err := a.StartWatch(ctx, "operator", "restart_test")
	if err != nil || !restarted.Running {
		t.Fatalf("重启看播失败：%+v err=%v", restarted, err)
	}

	// 5. 调用 RequestShutdown 触发 fishd 优雅停机：暂停回复、记录审计并在短时间内干净退出 Run。
	if err := a.RequestShutdown(ctx, "operator", "test_shutdown"); err != nil {
		t.Fatalf("请求关闭失败：%v", err)
	}
	if !a.Operator.Paused() || !a.ShutdownRequested() {
		t.Fatal("关闭请求应先暂停回复并标记 ShutdownRequested")
	}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("优雅关闭 App.Run 应返回 nil，实际：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RequestShutdown 未能在超时内优雅退出 App.Run")
	}

	// 6. 审计日志应包含 watch_start、watch_stop 与 fishd_shutdown。
	audits, err := a.Stores.Audit.ListAudit(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range audits {
		seen[entry.Action] = true
	}
	for _, want := range []string{"watch_start", "watch_stop", "fishd_shutdown"} {
		if !seen[want] {
			t.Fatalf("审计日志缺少 %s：%v", want, seen)
		}
	}
}

type interleavingWatchSource struct {
	mu           sync.Mutex
	callNum      int
	gen1Entered  chan struct{}
	gen1Canceled chan struct{}
	releaseGen1  chan struct{}
	gen2Entered  chan struct{}
	gen2Saved    chan struct{}
}

func (s *interleavingWatchSource) Observe(ctx context.Context, streamID string) (perception.Observation, error) {
	s.mu.Lock()
	s.callNum++
	n := s.callNum
	s.mu.Unlock()

	if n == 1 {
		close(s.gen1Entered)
		<-ctx.Done()
		close(s.gen1Canceled)
		// 收到取消后故意暂缓退出，等待新循环启动并观察后再释放旧循环。
		<-s.releaseGen1
		return perception.Observation{}, ctx.Err()
	}

	if n == 2 {
		close(s.gen2Entered)
	}
	now := time.Now().UTC()
	obs := perception.Observation{
		ID:         fmt.Sprintf("obs-gen2-%d", n),
		Source:     "interleave_watch",
		Modality:   perception.ModalityVideo,
		StreamID:   streamID,
		ThreadID:   perception.LiveThreadID(streamID),
		Start:      now.Add(-time.Second),
		End:        now,
		Summary:    fmt.Sprintf("第 2 代看播观察 #%d", n),
		Salience:   0.8,
		Confidence: 0.95,
	}
	if n == 2 {
		defer close(s.gen2Saved)
	}
	return obs, nil
}

func TestAppWatchStopRestartInterleavingDoesNotOverwriteNewGeneration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	src := &interleavingWatchSource{
		gen1Entered:  make(chan struct{}),
		gen1Canceled: make(chan struct{}),
		releaseGen1:  make(chan struct{}),
		gen2Entered:  make(chan struct{}),
		gen2Saved:    make(chan struct{}),
	}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", WatchSource: src, WatchStreamID: "1992099976",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())

	a.Config.Watch.Enabled = true
	a.Config.Watch.AutoStart = false
	a.Config.Watch.RoomID = "1992099976"
	a.Config.Watch.IntervalSeconds = 1
	a.Config.Watch.VisionEnabled = true
	a.Config.Watch.AudioEnabled = false
	a.watch = newWatchRuntime(WatchStatus{
		Enabled: true, CanStart: true, AutoStart: false,
		RoomID: "1992099976", State: "stopped", Modalities: "vision+audio",
	})

	runDone := make(chan error, 1)
	go func() { runDone <- a.Run(ctx, 200*time.Millisecond) }()

	select {
	case <-a.Started():
	case <-time.After(5 * time.Second):
		t.Fatal("App.Run 启动超时")
	}

	// 1. 启动第 1 代看播并等待其进入 Observe。
	if _, err := a.StartWatch(ctx, "operator", "start_gen1"); err != nil {
		t.Fatalf("启动第 1 代看播失败：%v", err)
	}
	select {
	case <-src.gen1Entered:
	case <-time.After(3 * time.Second):
		t.Fatal("第 1 代看播未进入 Observe")
	}

	// 2. 并发触发停止第 1 代；确认第 1 代已收到取消但仍暂缓退出。
	stop1Done := make(chan error, 1)
	go func() {
		_, stopErr := a.StopWatch(ctx, "operator", "stop_gen1")
		stop1Done <- stopErr
	}()
	select {
	case <-src.gen1Canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("第 1 代看播未收到取消信号")
	}

	// 3. 在第 1 代尚未退出时立即启动第 2 代看播，并确认第 2 代已开始观察。
	if _, err := a.StartWatch(ctx, "operator", "start_gen2"); err != nil {
		t.Fatalf("重启第 2 代看播失败：%v", err)
	}
	select {
	case <-src.gen2Entered:
	case <-time.After(3 * time.Second):
		t.Fatal("第 2 代看播未进入 Observe")
	}
	select {
	case <-src.gen2Saved:
	case <-time.After(3 * time.Second):
		t.Fatal("第 2 代看播未完成首轮观察返回")
	}

	// 4. 释放暂缓退出的第 1 代，并等待第 1 次 StopWatch 返回。
	close(src.releaseGen1)
	select {
	case err := <-stop1Done:
		if err != nil {
			t.Fatalf("第 1 次 StopWatch 返回错误：%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("第 1 次 StopWatch 等待超时")
	}

	// 5. 等待第 2 代首轮观察写入完成并核验状态：绝不能被旧循环覆盖为 stopped / Running=false。
	deadline := time.Now().Add(3 * time.Second)
	var st WatchStatus
	for time.Now().Before(deadline) {
		st = a.WatchStatus()
		if len(st.LastObservationIDs) > 0 && st.LastObservationIDs[0] == "obs-gen2-2" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !st.Running || st.State == "stopped" || st.State == "disabled" {
		t.Fatalf("旧循环退出覆盖了新循环运行状态：%+v", st)
	}
	if len(st.LastObservationIDs) == 0 || st.LastObservationIDs[0] != "obs-gen2-2" {
		t.Fatalf("第 2 代看播观察未更新到状态：%+v", st)
	}
	savedObs, err := a.Stores.Perception.RecentObservations(ctx, perception.LiveThreadID("1992099976"), time.Now().UTC().Add(-time.Minute), 10)
	if err != nil || len(savedObs) == 0 || savedObs[0].ID != "obs-gen2-2" {
		t.Fatalf("第 2 代看播观察未持久化写入：%v %+v", err, savedObs)
	}

	// 6. 随后仍可正常停止第 2 代看播，并优雅关停 fishd。
	stopped2, err := a.StopWatch(ctx, "operator", "stop_gen2")
	if err != nil || stopped2.Running || stopped2.State != "stopped" {
		t.Fatalf("停止第 2 代看播失败：%+v err=%v", stopped2, err)
	}
	if err := a.RequestShutdown(ctx, "operator", "shutdown_after_interleave"); err != nil {
		t.Fatalf("优雅关闭 fishd 失败：%v", err)
	}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("App.Run 退出应返回 nil，实际：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RequestShutdown 未能在超时内优雅关闭 App.Run")
	}
}
