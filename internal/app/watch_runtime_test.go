package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/runtime/toolruntime"
)

func TestBackgroundWatchAutoObservesAndInjectsPerception(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC)
	source := &fakeWatch{
		observations: []perception.Observation{
			{ID: "watch-v", Source: "fake", Modality: perception.ModalityVideo,
				Summary: "画面里有一只橘猫", Confidence: 0.8, Salience: 0.8},
			{ID: "watch-a", Source: "fake", Modality: perception.ModalityAudio,
				Summary: "声音：主播在说猫", ASRText: "主播在说猫", Confidence: 0.7, Salience: 0.7},
		},
	}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		WatchSource: source, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.Config.Watch.RoomID = "100"
	defer a.Close(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(ctx, 10*time.Millisecond) }()
	waitFor(t, 2*time.Second, func() bool {
		return len(a.WatchStatus().LastObservationIDs) == 2
	})
	observations, err := a.Stores.Perception.RecentObservations(
		ctx, "live:100", now.Add(-time.Hour), 10)
	if err != nil || len(observations) != 2 {
		t.Fatalf("后台观察未入库：%+v %v", observations, err)
	}
	for _, observation := range observations {
		if observation.StreamID != "100" || observation.ThreadID != "live:100" {
			t.Fatalf("后台观察 stream/thread 映射错误：%+v", observation)
		}
	}
	status := a.WatchStatus()
	if status.LastStreamID != "100" || status.LastThreadID != "live:100" ||
		len(status.RecentObservations) != 2 ||
		status.RecentObservations[0].ThreadID != "live:100" {
		t.Fatalf("WatchStatus 未暴露 stream/thread 映射：%+v", status)
	}
	ingest(t, ctx, a, event.Event{
		ID: "watch-context-q", ThreadID: "live:100", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:100"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := a.Stores.Contexts.ListSnapshots(ctx, "live:100", 5)
	if err != nil || len(snaps) == 0 || !strings.Contains(snaps[0].Rendered, "橘猫") {
		t.Fatalf("下一次上下文应看到后台感知：%+v %v", snaps, err)
	}
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Watch 未随 ctx 退出")
	}
}

func TestWatchToolUsesLiveThreadMapping(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 20, 5, 0, 0, time.UTC)
	source := &fakeWatch{observations: []perception.Observation{{
		ID: "tool-v", Source: "fake", Modality: perception.ModalityVideo,
		Summary: "工具看到猫", Confidence: 0.8, Salience: 0.8,
	}}}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		WatchSource: source, WatchStreamID: "100",
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "tool_react" {
				if strings.Contains(req.User, "已经查到") {
					return reasoner.Response{Text: `{"action":"final","final":"看到了。"}`}, nil
				}
				return reasoner.Response{Text: `{"action":"watch_stream","args":""}`}, nil
			}
			return reasoner.Response{Text: "嗯。"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	result := a.ToolLoop.Run(ctx, toolruntime.Request{
		System: "s", Context: "c", Question: "看看直播",
		Scope: toolruntime.Scope{ThreadID: "live:100", ActorID: "u-a"},
	})
	if result.Text == "" || len(result.Evidence) != 1 {
		t.Fatalf("工具未完成：%+v", result)
	}
	observations, err := a.Stores.Perception.RecentObservations(ctx, "live:100", now.Add(-time.Hour), 10)
	if err != nil || len(observations) != 1 {
		t.Fatalf("工具观察未进入 live 线程：%+v %v", observations, err)
	}
	if observations[0].StreamID != "100" || observations[0].ThreadID != "live:100" {
		t.Fatalf("工具观察映射错误：%+v", observations[0])
	}
}

func TestSlowWatchToolIsNotKilledBySixSecondConstant(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 20, 10, 0, 0, time.UTC)
	source := &fakeWatch{delay: 7200 * time.Millisecond, observations: []perception.Observation{{
		ID: "slow-v", Source: "fake", Modality: perception.ModalityVideo,
		Summary: "慢速录制后看到猫", Confidence: 0.8, Salience: 0.8,
	}}}
	var calls int
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		WatchSource: source,
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "tool_react" {
				calls++
				if calls == 1 {
					return reasoner.Response{Text: `{"action":"watch_stream","args":""}`}, nil
				}
				return reasoner.Response{Text: `{"action":"final","final":"我看到猫了。"}`}, nil
			}
			return reasoner.Response{Text: "嗯。"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	result := a.ToolLoop.Run(ctx, toolruntime.Request{
		System: "s", Context: "c", Question: "看看直播",
		Scope: toolruntime.Scope{ThreadID: "100", ActorID: "u-a"},
	})
	if result.Text != "我看到猫了。" || len(result.Evidence) != 1 ||
		!strings.Contains(result.Evidence[0].Summary, "慢速录制") {
		t.Fatalf("慢速看播工具被错误切断：%+v", result)
	}
}

func TestBackgroundWatchFailureDegradesWithoutStoppingText(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Date(2026, 11, 26, 20, 20, 0, 0, time.UTC)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		WatchSource: &fakeWatch{err: errors.New("ASR unavailable")},
		Script:      llm.RuleReplier(nil, "文本照常。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.Config.Watch.RoomID = "100"
	defer a.Close(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(ctx, 10*time.Millisecond) }()
	waitFor(t, 2*time.Second, func() bool {
		status := a.WatchStatus()
		return status.ConsecutiveFailures > 0 && status.State == "degraded"
	})
	ingest(t, ctx, a, event.Event{
		ID: "watch-fail-text", ThreadID: "live:watch-fail", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:watch-fail"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if out := a.WatchStatus(); out.LastError == "" || out.Running != true {
		t.Fatalf("看播失败应可见且循环仍可重试：%+v", out)
	}
	if a.Metrics.Snapshot().WatchFailures == 0 {
		t.Fatalf("看播失败未记指标：%+v", a.Metrics.Snapshot())
	}
	cancel()
	<-runErr
}

func TestBackgroundWatchAudioUnavailableKeepsVisionObservation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Date(2026, 11, 26, 20, 25, 0, 0, time.UTC)
	source := &fakeWatch{observations: []perception.Observation{{
		ID: "vision-only", Source: "fake", Modality: perception.ModalityVideo,
		Summary: "画面仍在", Confidence: 0.8, Salience: 0.8,
	}}}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		WatchSource: source, Script: llm.RuleReplier(nil, "文本照常。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.Config.Watch.RoomID = "100"
	defer a.Close(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(ctx, 10*time.Millisecond) }()
	waitFor(t, 2*time.Second, func() bool {
		status := a.WatchStatus()
		return status.AudioState == "unavailable" && status.State == "degraded"
	})
	observations, err := a.Stores.Perception.RecentObservations(ctx, "live:100", now.Add(-time.Hour), 10)
	if err != nil || len(observations) != 1 || observations[0].Modality != perception.ModalityVideo {
		t.Fatalf("视觉 Observation 不应被 ASR 失败吞掉：%+v %v", observations, err)
	}
	cancel()
	<-runErr
}

type fakeWatch struct {
	observations []perception.Observation
	err          error
	delay        time.Duration
}

func (f *fakeWatch) Observe(context.Context, string) (perception.Observation, error) {
	if f.err != nil {
		return perception.Observation{}, f.err
	}
	if len(f.observations) == 0 {
		return perception.Observation{}, errors.New("没有观察")
	}
	return f.observations[0], nil
}

func (f *fakeWatch) ObserveModality(ctx context.Context, streamID string, modality perception.Modality) (perception.Observation, error) {
	if f.delay > 0 {
		timer := time.NewTimer(f.delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return perception.Observation{}, ctx.Err()
		case <-timer.C:
		}
	}
	if f.err != nil {
		return perception.Observation{}, f.err
	}
	for _, observation := range f.observations {
		if observation.Modality == modality {
			observation.ThreadID = streamID
			observation.StreamID = streamID
			return observation, nil
		}
	}
	return perception.Observation{}, errors.New("该模态没有观察")
}

func (f *fakeWatch) ObserveAll(ctx context.Context, streamID string) ([]perception.Observation, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make([]perception.Observation, 0, len(f.observations))
	for _, observation := range f.observations {
		observation.ThreadID = streamID
		observation.StreamID = streamID
		out = append(out, observation)
	}
	return out, nil
}

var _ perception.MultiSource = (*fakeWatch)(nil)
var _ perception.ModalitySource = (*fakeWatch)(nil)
