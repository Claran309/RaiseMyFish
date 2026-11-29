package perceptionadapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/watch"
)

func TestPipelineSourceSummarizesDescription(t *testing.T) {
	pipeline := newFakePipeline(t, "画面里有一只猫", nil)
	source, err := NewPipelineSource(pipeline)
	if err != nil {
		t.Fatal(err)
	}
	observation, err := source.Observe(context.Background(), "live:1")
	if err != nil {
		t.Fatal(err)
	}
	if observation.ThreadID != "live:1" || !contains(observation.Summary, "一只猫") {
		t.Fatalf("感知摘要错误：%+v", observation)
	}
}

func TestPipelineSourceMapsNumericStreamToLiveThread(t *testing.T) {
	pipeline := newFakePipeline(t, "画面里有一只猫", nil)
	source, err := NewPipelineSource(pipeline)
	if err != nil {
		t.Fatal(err)
	}
	// 拉开采集与处理时钟，单次看播也要沿用录制的时间。
	beforeCapture := time.Now()
	processingFinished := beforeCapture.Add(15 * time.Second)
	source.now = func() time.Time { return processingFinished }
	observation, err := source.ObserveModality(context.Background(), "100", perception.ModalityVideo)
	if err != nil {
		t.Fatal(err)
	}
	if observation.StreamID != "100" || observation.ThreadID != "live:100" {
		t.Fatalf("stream/thread 映射错误：%+v", observation)
	}
	if observation.Start.Before(beforeCapture) || observation.End.Before(observation.Start) || !observation.End.Before(processingFinished) {
		t.Fatalf("单次看播的观察应使用采集时间：%s 至 %s", observation.Start, observation.End)
	}
}

func TestPipelineSourceDoesNotClaimWhenNoData(t *testing.T) {
	pipeline := newFakePipeline(t, "", errors.New("vision failed"))
	source, err := NewPipelineSource(pipeline)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Observe(context.Background(), "live:1"); err == nil ||
		!strings.Contains(err.Error(), "视觉模型调用失败") || strings.Contains(err.Error(), "vision failed") {
		t.Fatalf("视觉失败应报告安全的阶段文案：%v", err)
	}
}

func TestPipelineSourceVisionFailureStillReturnsAudio(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "clip.mp4")
	frame := filepath.Join(dir, "frame.jpg")
	audio := filepath.Join(dir, "audio.wav")
	for _, path := range []string{video, frame, audio} {
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pipeline, err := watch.NewPipeline(
		&stubRecorder{path: video},
		&stubFramer{paths: []string{frame}},
		&stubDescriber{err: errors.New("vision down")},
		&stubTranscriber{text: "主播在说猫"},
		&stubAudio{path: audio},
		watch.PipelineOptions{Seconds: 1, Frames: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	source, err := NewPipelineSource(pipeline)
	if err != nil {
		t.Fatal(err)
	}
	observations, err := source.ObserveAll(context.Background(), "live:1")
	if err != nil || len(observations) != 1 ||
		observations[0].Modality != perception.ModalityAudio ||
		!contains(observations[0].Summary, "主播在说猫") {
		t.Fatalf("视觉失败不得吞掉 ASR：%+v %v", observations, err)
	}
}

func TestPipelineSourceAudioFailureStillReturnsVision(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "clip.mp4")
	frame := filepath.Join(dir, "frame.jpg")
	audio := filepath.Join(dir, "audio.wav")
	for _, path := range []string{video, frame, audio} {
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pipeline, err := watch.NewPipeline(
		&stubRecorder{path: video},
		&stubFramer{paths: []string{frame}},
		&stubDescriber{text: "画面里有一只猫"},
		&stubTranscriber{err: errors.New("asr down")},
		&stubAudio{path: audio},
		watch.PipelineOptions{Seconds: 1, Frames: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	source, err := NewPipelineSource(pipeline)
	if err != nil {
		t.Fatal(err)
	}
	observations, err := source.ObserveAll(context.Background(), "100")
	if err != nil || len(observations) != 1 ||
		observations[0].Modality != perception.ModalityVideo ||
		observations[0].ThreadID != "live:100" ||
		!contains(observations[0].Summary, "一只猫") {
		t.Fatalf("ASR 失败不得吞掉视觉：%+v %v", observations, err)
	}
}

func newFakePipeline(t *testing.T, description string, describeErr error) *watch.Pipeline {
	t.Helper()
	dir := t.TempDir()
	video := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(video, []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	frame := filepath.Join(dir, "frame.jpg")
	if err := os.WriteFile(frame, []byte("frame"), 0600); err != nil {
		t.Fatal(err)
	}
	pipeline, err := watch.NewPipeline(
		&stubRecorder{path: video},
		&stubFramer{paths: []string{frame}},
		&stubDescriber{text: description, err: describeErr},
		&stubTranscriber{},
		&stubAudio{err: watch.ErrNoAudio},
		watch.PipelineOptions{Seconds: 1, Frames: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	return pipeline
}

type stubRecorder struct{ path string }

func (s *stubRecorder) Record(context.Context, int) (string, error) { return s.path, nil }

type stubFramer struct{ paths []string }

func (s *stubFramer) Frames(context.Context, string, int) ([]string, error) { return s.paths, nil }

type stubDescriber struct {
	text string
	err  error
}

func (s *stubDescriber) Describe(context.Context, []string, string) (string, error) {
	return s.text, s.err
}

type stubTranscriber struct {
	text string
	err  error
}

func (s *stubTranscriber) Transcribe(context.Context, string) (string, error) {
	if s.text == "" {
		s.text = "声音"
	}
	return s.text, s.err
}

type stubAudio struct {
	path string
	err  error
}

func (s *stubAudio) Extract(context.Context, string) (string, error) {
	return s.path, s.err
}

func contains(text, part string) bool {
	return len(text) >= len(part) && (part == "" || strings.Contains(text, part))
}
