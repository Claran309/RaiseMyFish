package watch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// 流水线环节名，用于降级记录与日志。
const (
	StageRecord     = "record"
	StageFrames     = "frames"
	StageBrightness = "brightness"
	StageDescribe   = "describe"
	StageAudio      = "audio"
	StageTranscribe = "transcribe"
	StageVisionOff  = "vision_disabled"
	StageAudioOff   = "audio_disabled"
)

// PipelineOptions 控制每次看的时长、帧数与固定提示词。
type PipelineOptions struct {
	Seconds       int
	Frames        int
	Prompt        string
	DisableVision bool
	DisableAudio  bool
	Logger        *zap.Logger
}

// Pipeline 串联录制/抽帧/读图/转写；任何一环失败只降级。
type Pipeline struct {
	recorder    Recorder
	framer      Framer
	describer   Describer
	transcriber Transcriber
	audio       AudioExtractor
	logger      *zap.Logger
	seconds     int
	frames      int
	prompt      string
	visionOn    bool
	audioOn     bool
}

// NewPipeline 拒绝缺环节的装配，避免运行到一半才发现没接。
func NewPipeline(recorder Recorder, framer Framer, describer Describer, transcriber Transcriber, audio AudioExtractor, opts PipelineOptions) (*Pipeline, error) {
	if recorder == nil {
		return nil, errors.New("看直播流水线缺少录制器")
	}
	if !opts.DisableVision && (framer == nil || describer == nil) {
		return nil, errors.New("看直播视觉流水线缺少抽帧或视觉模型")
	}
	if !opts.DisableAudio && (transcriber == nil || audio == nil) {
		return nil, errors.New("看直播音频流水线缺少音频提取或转写")
	}
	if opts.Seconds < 1 || opts.Seconds > 600 {
		return nil, errors.New("看直播秒数必须在1至600之间")
	}
	if opts.Frames < 1 || opts.Frames > MaxFramesPerClip {
		return nil, errors.New("看直播帧数必须在1至5之间")
	}
	prompt := strings.TrimSpace(opts.Prompt)
	if prompt == "" {
		prompt = DefaultPrompt
	}
	logger := opts.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Pipeline{
		recorder:    recorder,
		framer:      framer,
		describer:   describer,
		transcriber: transcriber,
		audio:       audio,
		logger:      logger,
		seconds:     opts.Seconds,
		frames:      opts.Frames,
		prompt:      prompt,
		visionOn:    !opts.DisableVision,
		audioOn:     !opts.DisableAudio,
	}, nil
}

// Run 返回部分结果：环节失败写入 Failures，不向调用方抛业务错误；
// 只有 ctx 被取消/超时才返回该错误，便于主链路及时退出。
// 调用方应把它放在独立 goroutine 中，避免录制时长阻塞弹幕闭环。
func (p *Pipeline) Run(ctx context.Context) (Result, error) {
	var vision, audio context.Context
	if p.visionOn {
		vision = ctx
	}
	if p.audioOn {
		audio = ctx
	}
	return p.RunSelected(ctx, vision, audio)
}

// RunVision 只抽帧并调用视觉摘要，不读取或转写音频。
func (p *Pipeline) RunVision(ctx context.Context) (Result, error) {
	return p.RunSelected(ctx, ctx, nil)
}

// RunAudio 只提取音轨并转写，不抽帧或调用视觉模型。
func (p *Pipeline) RunAudio(ctx context.Context) (Result, error) {
	return p.RunSelected(ctx, nil, ctx)
}

// RunSelected 仅为仍启用的分路共录一个片段。单路关闭可中止自己的处理，
// 两路都关闭时取消录制。后台及按需感知均沿用这一套文件清理规则。
func (p *Pipeline) RunSelected(ctx, vision, audio context.Context) (Result, error) {
	var result Result
	if err := ctx.Err(); err != nil {
		p.fail(&result, StageRecord, err)
		return result, err
	}
	if !activeBranch(vision) && !activeBranch(audio) {
		return result, nil
	}

	recordCtx, cancelRecord := context.WithCancel(ctx)
	defer cancelRecord()
	cancelWhenIdle := func() {
		if !activeBranch(vision) && !activeBranch(audio) {
			cancelRecord()
		}
	}
	if vision != nil {
		stop := context.AfterFunc(vision, cancelWhenIdle)
		defer stop()
	}
	if audio != nil {
		stop := context.AfterFunc(audio, cancelWhenIdle)
		defer stop()
	}
	captureStarted := time.Now().UTC()
	video, err := p.recorder.Record(recordCtx, p.seconds)
	if err != nil {
		if ctx.Err() != nil || activeBranch(vision) || activeBranch(audio) {
			p.fail(&result, StageRecord, err)
		}
		return result, ctx.Err()
	}
	defer p.cleanup(Clip{VideoPath: video})
	result.CaptureStartedAt = captureStarted
	result.CaptureEndedAt = time.Now().UTC()

	var wg sync.WaitGroup
	var visualResult, audioResult Result
	if activeBranch(vision) {
		wg.Go(func() {
			branch, cancel := context.WithCancel(vision)
			defer cancel()
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
			if ctx.Err() == nil {
				visualResult = p.describeClip(branch, video)
			}
		})
	}
	if activeBranch(audio) {
		wg.Go(func() {
			branch, cancel := context.WithCancel(audio)
			defer cancel()
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
			if ctx.Err() == nil {
				audioResult = p.transcribeClip(branch, video)
			}
		})
	}
	wg.Wait()
	if activeBranch(vision) {
		result.Description = visualResult.Description
		result.Warnings = append(result.Warnings, visualResult.Warnings...)
		result.Failures = append(result.Failures, visualResult.Failures...)
	}
	if activeBranch(audio) {
		result.Transcript = audioResult.Transcript
		result.Warnings = append(result.Warnings, audioResult.Warnings...)
		result.Failures = append(result.Failures, audioResult.Failures...)
	}
	return result, ctx.Err()
}

func activeBranch(ctx context.Context) bool {
	return ctx != nil && ctx.Err() == nil
}

func (p *Pipeline) describeClip(ctx context.Context, video string) (result Result) {
	if !p.visionOn {
		p.fail(&result, StageVisionOff, errors.New("视觉模态未启用"))
		return
	}
	if ctx.Err() != nil {
		return
	}
	frames, err := p.framer.Frames(ctx, video, p.frames)
	if err != nil {
		p.fail(&result, StageFrames, err)
		return
	}
	defer p.cleanup(Clip{Frames: frames})
	if ctx.Err() != nil {
		return
	}
	if warning, err := CheckBrightness(frames); err != nil {
		p.fail(&result, StageBrightness, err)
	} else if warning != "" {
		result.Warnings = append(result.Warnings, warning)
		p.logger.Warn("看直播告警", zap.String("detail", warning))
	}
	if ctx.Err() != nil {
		return
	}
	description, err := p.describer.Describe(ctx, frames, p.prompt)
	if err != nil {
		p.fail(&result, StageDescribe, err)
		return
	}
	result.Description = description
	return
}

func (p *Pipeline) transcribeClip(ctx context.Context, video string) (result Result) {
	if !p.audioOn {
		p.fail(&result, StageAudioOff, errors.New("音频模态未启用"))
		return
	}
	if ctx.Err() != nil {
		return
	}
	path, err := p.audio.Extract(ctx, video)
	if errors.Is(err, ErrNoAudio) {
		result.Warnings = append(result.Warnings, "无音轨，跳过转写")
		p.logger.Warn("看直播告警", zap.String("detail", "无音轨，跳过转写"))
		return
	}
	if err != nil {
		p.fail(&result, StageAudio, err)
		return
	}
	defer p.cleanup(Clip{AudioPath: path})
	if ctx.Err() != nil {
		return
	}
	transcript, err := p.transcriber.Transcribe(ctx, path)
	if err != nil {
		p.fail(&result, StageTranscribe, err)
		return
	}
	result.Transcript = transcript
	return
}

func (p *Pipeline) fail(result *Result, stage string, err error) {
	result.Failures = append(result.Failures, Failure{Stage: stage, Err: err})
	p.logger.Warn("看直播环节失败，已降级", zap.String("stage", stage), zap.Error(err))
}

// cleanup 只删本次产生的文件；帧目录仅在删空后移除，避免误删公共临时目录。
func (p *Pipeline) cleanup(clip Clip) {
	if clip.VideoPath != "" {
		_ = os.Remove(clip.VideoPath)
	}
	if len(clip.Frames) > 0 {
		for _, frame := range clip.Frames {
			_ = os.Remove(frame)
		}
		_ = os.Remove(filepath.Dir(clip.Frames[0]))
	}
	if clip.AudioPath != "" {
		_ = os.Remove(clip.AudioPath)
	}
}
