package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/perception"
)

type controlledWatchProbe struct {
	calls chan watchProbeCall
}

type watchProbeCall struct {
	overall, vision, audio context.Context
	release                chan struct{}
}

func (*controlledWatchProbe) Observe(context.Context, string) (perception.Observation, error) {
	return perception.Observation{}, errors.New("应使用分路接口")
}

func (p *controlledWatchProbe) ObserveSelected(ctx context.Context, _ string, vision, audio context.Context) ([]perception.Observation, error) {
	job := watchProbeCall{overall: ctx, vision: vision, audio: audio, release: make(chan struct{})}
	p.calls <- job
	<-job.release
	var results []perception.Observation
	if vision != nil {
		results = append(results, perception.Observation{ID: "vision-test", Modality: perception.ModalityVideo, Source: "watch", Summary: "画面"})
	}
	if audio != nil {
		results = append(results, perception.Observation{ID: "audio-test", Modality: perception.ModalityAudio, Source: "watch", Summary: "声音"})
	}
	return results, nil
}

func TestWatchModalitySwitchCancelsOnlySelectedWorkAndResumesPreferences(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	backend := inmem.New()
	cfg := config.Default()
	cfg.Watch.RoomID = "123"
	w := newWatchRuntime(WatchStatus{State: "stopped", Modalities: "vision+audio"})
	if err := w.configureModalities(ctx, backend.Perception, "", ""); err != nil {
		t.Fatal(err)
	}
	probe := &controlledWatchProbe{calls: make(chan watchProbeCall, 1)}
	a := &App{Config: cfg, Now: time.Now, watch: w, WatchSource: probe,
		Stores: Stores{Perception: backend.Perception, Audit: backend.Audit}}
	begin := func(vision, audio bool) (watchProbeCall, <-chan error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- a.observeWatchOnce(ctx) }()
		select {
		case call := <-probe.calls:
			if (call.vision != nil) != vision || (call.audio != nil) != audio {
				close(call.release)
				t.Fatalf("实际分路不符：视觉 %v，ASR %v", call.vision != nil, call.audio != nil)
			}
			return call, done
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return watchProbeCall{}, nil
		}
	}
	set := func(name string, value bool) {
		t.Helper()
		if err := a.SetWatchModality(ctx, name, value); err != nil {
			t.Fatal(err)
		}
	}
	call, done := begin(true, true)
	set("vision", false)
	if call.vision.Err() == nil || call.audio.Err() != nil || call.overall.Err() != nil {
		t.Fatal("关闭视觉应只取消视觉")
	}
	set("vision", true)
	close(call.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	observations, err := backend.Perception.RecentObservations(ctx, "live:123", time.Now().Add(-time.Minute), 10)
	if err != nil || len(observations) != 1 || observations[0].Modality != perception.ModalityAudio {
		t.Fatalf("关后重开也不能接纳旧视觉结果：%+v %v", observations, err)
	}
	set("vision", false)
	call, done = begin(false, true)
	set("asr", false)
	if call.overall.Err() == nil {
		t.Fatal("全关应取消录制")
	}
	close(call.release)
	if err := <-done; !errors.Is(err, errWatchSelectionChanged) {
		t.Fatalf("在途任务应因开关切换退出：%v", err)
	}
	if err := a.observeWatchOnce(ctx); !errors.Is(err, errWatchSelectionChanged) {
		t.Fatalf("全关不得请求录制：%v", err)
	}
	set("vision", true)
	call, done = begin(true, false)
	close(call.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	reopened := newWatchRuntime(WatchStatus{State: "stopped", Modalities: "vision+audio"})
	if err := reopened.configureModalities(ctx, backend.Perception, "", ""); err != nil {
		t.Fatal(err)
	}
	if status := reopened.snapshot(); !status.VisionEnabled || status.AudioEnabled {
		t.Fatalf("重启后应恢复两个选项：%+v", status)
	}
}
