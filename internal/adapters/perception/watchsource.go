// Package perceptionadapter 把文件式看播流水线适配成 Perception Source。
package perceptionadapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/watch"
)

// PipelineSource 执行一次看播流水线并只返回摘要。
type PipelineSource struct {
	pipeline *watch.Pipeline
	now      func() time.Time
}

// NewPipelineSource 构造看播 Source。
func NewPipelineSource(pipeline *watch.Pipeline) (*PipelineSource, error) {
	if pipeline == nil {
		return nil, errors.New("看播流水线不能为空")
	}
	return &PipelineSource{pipeline: pipeline, now: time.Now}, nil
}

// Observe 运行录制/抽帧/视觉/ASR；任一失败不伪造看到了/听到了。
func (s *PipelineSource) Observe(ctx context.Context, streamID string) (perception.Observation, error) {
	return s.ObserveModality(ctx, streamID, perception.ModalityVideo)
}

// ObserveModality 独立运行视觉或音频链路；两者共享录制，但不伪装等价。
func (s *PipelineSource) ObserveModality(ctx context.Context, streamID string, modality perception.Modality) (perception.Observation, error) {
	start := s.now().UTC()
	var (
		result watch.Result
		err    error
	)
	switch modality {
	case perception.ModalityAudio:
		result, err = s.pipeline.RunAudio(ctx)
	case perception.ModalityVideo:
		result, err = s.pipeline.RunVision(ctx)
	default:
		result, err = s.pipeline.Run(ctx)
	}
	if err != nil {
		return perception.Observation{}, err
	}
	description := strings.TrimSpace(result.Description)
	transcript := strings.TrimSpace(result.Transcript)
	if description == "" && transcript == "" {
		return perception.Observation{}, observationUnavailable(result)
	}
	summary := ""
	if modality == perception.ModalityVideo && description != "" {
		summary = "画面：" + description
	}
	if modality == perception.ModalityAudio && transcript != "" {
		summary = "声音：" + transcript
	}
	if modality != perception.ModalityVideo && modality != perception.ModalityAudio {
		if description != "" {
			summary = "画面：" + description
		}
		if transcript != "" {
			if summary != "" {
				summary += "；"
			}
			summary += "声音：" + transcript
		}
	}
	if summary == "" && transcript != "" {
		if summary != "" {
			summary += "；"
		}
		summary += "声音：" + transcript
	}
	confidence := 0.4
	switch {
	case description != "" && transcript != "":
		confidence = 0.82
	case description != "":
		confidence = 0.65
	case transcript != "":
		confidence = 0.58
	}
	finished := s.now().UTC()
	end := finished
	if modality == perception.ModalityVideo || modality == perception.ModalityImage {
		start, end = result.CaptureStartedAt, result.CaptureEndedAt
	}
	return perception.Normalize(perception.Observation{
		ID: fmt.Sprintf("watch-%d", finished.UnixNano()), Source: "watch",
		Modality: modality, StreamID: streamID, ThreadID: perception.LiveThreadID(streamID),
		Start: start, End: end, Summary: summary, ASRText: transcript,
		Confidence: confidence, Salience: 0.7, Scope: event.ScopeRoom,
	}), nil
}

// ObserveAll 共用一次录制，把视觉与音频分别写成独立 Observation。
func (s *PipelineSource) ObserveAll(ctx context.Context, streamID string) ([]perception.Observation, error) {
	start := s.now().UTC()
	result, err := s.pipeline.Run(ctx)
	if err != nil {
		return nil, err
	}
	out := s.observations(streamID, start, result)
	if len(out) == 0 {
		return nil, observationUnavailable(result)
	}
	return out, nil
}

// ObserveSelected 将部分成功直接交给调用者，同时返回另一分路的安全诊断。
func (s *PipelineSource) ObserveSelected(ctx context.Context, streamID string, visionCtx, audioCtx context.Context) ([]perception.Observation, error) {
	start := s.now().UTC()
	result, err := s.pipeline.RunSelected(ctx, visionCtx, audioCtx)
	if err != nil {
		return nil, err
	}
	var failures perception.ModalityErrors
	if visionCtx == nil || visionCtx.Err() != nil {
		result.Description = ""
	} else if strings.TrimSpace(result.Description) == "" {
		failures.Vision = missingModality(result, perception.ModalityVideo)
	}
	if audioCtx == nil || audioCtx.Err() != nil {
		result.Transcript = ""
	} else if strings.TrimSpace(result.Transcript) == "" {
		failures.Audio = missingModality(result, perception.ModalityAudio)
	}
	out := s.observations(streamID, start, result)
	if failures.Vision != nil || failures.Audio != nil {
		return out, &failures
	}
	return out, nil
}

func missingModality(result watch.Result, modality perception.Modality) error {
	selected := watch.Result{}
	for _, failure := range result.Failures {
		switch failure.Stage {
		case watch.StageRecord:
			selected.Failures = append(selected.Failures, failure)
		case watch.StageFrames, watch.StageDescribe, watch.StageVisionOff:
			if modality == perception.ModalityVideo {
				selected.Failures = append(selected.Failures, failure)
			}
		case watch.StageAudio, watch.StageTranscribe, watch.StageAudioOff:
			if modality == perception.ModalityAudio {
				selected.Failures = append(selected.Failures, failure)
			}
		}
	}
	if len(selected.Failures) == 0 {
		if modality == perception.ModalityVideo {
			return errors.New("未获得可确认的画面描述")
		}
		for _, warning := range result.Warnings {
			if warning == "无音轨，跳过转写" {
				return errors.New("本次录制没有音轨")
			}
		}
		return errors.New("未获得可确认的语音转写")
	}
	return observationUnavailable(selected)
}

func (s *PipelineSource) observations(streamID string, start time.Time, result watch.Result) []perception.Observation {
	now := s.now().UTC()
	var out []perception.Observation
	if text := strings.TrimSpace(result.Description); text != "" {
		out = append(out, perception.Normalize(perception.Observation{
			ID: fmt.Sprintf("watch-vision-%d", now.UnixNano()), Source: "watch",
			Modality: perception.ModalityVideo, StreamID: streamID, ThreadID: perception.LiveThreadID(streamID),
			Start: result.CaptureStartedAt, End: result.CaptureEndedAt, Summary: "画面：" + text, Confidence: 0.65,
			Salience: 0.7, Scope: event.ScopeRoom,
		}))
	}
	if text := strings.TrimSpace(result.Transcript); text != "" {
		out = append(out, perception.Normalize(perception.Observation{
			ID: fmt.Sprintf("watch-audio-%d", now.UnixNano()+1), Source: "watch",
			Modality: perception.ModalityAudio, StreamID: streamID, ThreadID: perception.LiveThreadID(streamID),
			Start: start, End: now, Summary: "声音：" + text, ASRText: text, Confidence: 0.58,
			Salience: 0.65, Scope: event.ScopeRoom,
		}))
	}
	return out
}

func observationUnavailable(result watch.Result) error {
	reasons := make([]string, 0, len(result.Failures))
	for _, failure := range result.Failures {
		switch failure.Stage {
		case watch.StageRecord:
			if errors.Is(failure.Err, os.ErrNotExist) {
				reasons = append(reasons, "录制所需的文件或目录不存在")
			} else {
				reasons = append(reasons, "直播取流或录制失败")
			}
		case watch.StageVisionOff:
			reasons = append(reasons, "视觉模态未启用")
		case watch.StageAudioOff:
			reasons = append(reasons, "音频模态未启用")
		case watch.StageFrames:
			reasons = append(reasons, "直播抽帧失败")
		case watch.StageDescribe:
			reasons = append(reasons, "视觉模型调用失败")
		case watch.StageAudio:
			reasons = append(reasons, "提取音轨失败")
		case watch.StageTranscribe:
			reasons = append(reasons, "语音转写失败")
		}
	}
	if len(reasons) > 0 {
		return errors.New(strings.Join(reasons, "、"))
	}
	return errors.New("看播没有拿到可确认的画面或音频")
}

var _ perception.Source = (*PipelineSource)(nil)
var _ perception.ModalitySource = (*PipelineSource)(nil)
var _ perception.MultiSource = (*PipelineSource)(nil)

var _ perception.ControlledSource = (*PipelineSource)(nil)
