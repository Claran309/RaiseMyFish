package watch

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type recordFunc func(context.Context, int) (string, error)

func (f recordFunc) Record(ctx context.Context, seconds int) (string, error) {
	return f(ctx, seconds)
}

type frameFunc func(context.Context, string, int) ([]string, error)

func (f frameFunc) Frames(ctx context.Context, path string, n int) ([]string, error) {
	return f(ctx, path, n)
}

type extractFunc func(context.Context, string) (string, error)

func (f extractFunc) Extract(ctx context.Context, path string) (string, error) {
	return f(ctx, path)
}

func TestPipelineSelectedSkipsDisabledLanes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		vision, audio bool
	}{
		{"均关闭", false, false},
		{"仅视觉", true, false},
		{"仅听觉", false, true},
		{"均开启", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPipelineFixture(t)
			var recorded atomic.Int32
			f.pipeline.recorder = recordFunc(func(context.Context, int) (string, error) {
				recorded.Add(1)
				return f.video, nil
			})
			var vision, audio context.Context
			if tc.vision {
				vision = t.Context()
			}
			if tc.audio {
				audio = t.Context()
			}
			r, err := f.pipeline.RunSelected(t.Context(), vision, audio)
			wantRecords := int32(0)
			if tc.vision || tc.audio {
				wantRecords = 1
			}
			if err != nil || recorded.Load() != wantRecords ||
				f.framer.called != tc.vision || f.describer.called != tc.vision ||
				f.audioStub.called != tc.audio || f.transcriber.called != tc.audio ||
				(r.Description != "") != tc.vision || (r.Transcript != "") != tc.audio {
				t.Fatalf("录制次数=%d 抽帧=%v 视觉=%v 音轨=%v 转写=%v 结果=%+v 错误=%v",
					recorded.Load(), f.framer.called, f.describer.called, f.audioStub.called, f.transcriber.called, r, err)
			}
		})
	}
}

func TestPipelineSelectedSwitchDuringPostprocessing(t *testing.T) {
	for _, lane := range []string{"vision", "audio"} {
		t.Run(lane, func(t *testing.T) {
			f := newPipelineFixture(t)
			vision, stopVision := context.WithCancel(t.Context())
			audio, stopAudio := context.WithCancel(t.Context())
			defer stopVision()
			defer stopAudio()
			entered := make(chan struct{})
			waitCanceled := func(ctx context.Context) {
				close(entered)
				<-ctx.Done()
			}
			// 模拟耗时组件在取消后仍返回了有效文件。后台应清理它，并阻止下一次模型调用。
			if lane == "vision" {
				f.pipeline.framer = frameFunc(func(ctx context.Context, _ string, _ int) ([]string, error) {
					waitCanceled(ctx)
					return f.frames, nil
				})
			} else {
				f.pipeline.audio = extractFunc(func(ctx context.Context, _ string) (string, error) {
					waitCanceled(ctx)
					return f.audio, nil
				})
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			done := make(chan Result, 1)
			go func() {
				r, _ := f.pipeline.RunSelected(ctx, vision, audio)
				done <- r
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("没有进入后处理")
			}
			if lane == "vision" {
				stopVision()
			} else {
				stopAudio()
			}
			select {
			case r := <-done:
				visionOn := lane != "vision"
				if (r.Description != "") != visionOn || (r.Transcript != "") == visionOn ||
					f.describer.called != visionOn || f.transcriber.called == visionOn ||
					r.Degraded() {
					t.Fatalf("切换%s后分路结果错误：%+v，视觉=%v 转写=%v", lane, r, f.describer.called, f.transcriber.called)
				}
			case <-ctx.Done():
				t.Fatal("关闭一路后未结束采集")
			}
		})
	}
}

func TestPipelineSelectedCancelsRecordingWhenLastLaneCloses(t *testing.T) {
	f := newPipelineFixture(t)
	entered := make(chan context.Context, 1)
	f.pipeline.recorder = recordFunc(func(ctx context.Context, _ int) (string, error) {
		entered <- ctx
		<-ctx.Done()
		return "", ctx.Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	vision, stopVision := context.WithCancel(ctx)
	audio, stopAudio := context.WithCancel(ctx)
	defer stopVision()
	defer stopAudio()
	done := make(chan error, 1)
	go func() {
		_, err := f.pipeline.RunSelected(ctx, vision, audio)
		done <- err
	}()
	var recordCtx context.Context
	select {
	case recordCtx = <-entered:
	case <-ctx.Done():
		t.Fatal("没有开始共用录制")
	}
	stopVision()
	if recordCtx.Err() != nil {
		t.Fatal("还有音频任务，录制却被停止")
	}
	stopAudio()
	select {
	case err := <-done:
		if err != nil || !errors.Is(recordCtx.Err(), context.Canceled) ||
			f.framer.called || f.audioStub.called {
			t.Fatalf("关闭最后一路后应取消录制并跳过后处理，共用录制错误=%v，任务错误=%v", recordCtx.Err(), err)
		}
	case <-ctx.Done():
		t.Fatal("关闭最后一路后录制仍在运行")
	}
}
