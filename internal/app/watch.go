package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	perceptionadapter "RaiseMyFish/internal/adapters/perception"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/watch"
	"go.uber.org/zap"
)

func buildWatchSource(cfg configv2.Config, logger *zap.Logger) (perception.Source, string) {
	return buildWatchSourceWithUsage(cfg, logger, nil)
}

func buildWatchSourceWithUsage(cfg configv2.Config, logger *zap.Logger, usage *obs.UsageRecorder) (perception.Source, string) {
	if !cfg.Watch.Enabled {
		return nil, "watch.enabled=false"
	}
	roomID := watchStreamID(cfg)
	if roomID == "" {
		return nil, "直播房间未配置，看播降级为 disabled"
	}
	cookieEnv := strings.TrimSpace(cfg.Watch.CookieEnv)
	cookieFileEnv := strings.TrimSpace(cfg.Watch.CookieFileEnv)
	if cookieEnv == "" && cookieFileEnv == "" {
		cookieEnv = cfg.Channels.Live.CookieEnv
		cookieFileEnv = cfg.Channels.Live.CookieFileEnv
	}
	cookie, err := loadWatchCookie(cookieEnv, cookieFileEnv)
	if err != nil {
		return nil, "直播凭据不可用，看播降级为 disabled"
	}
	if cfg.Watch.TempDir != "" {
		if err := os.MkdirAll(cfg.Watch.TempDir, 0700); err != nil {
			return nil, "无法创建看播临时目录"
		}
	}
	recorder, err := watch.NewStreamRecorder(watch.StreamRecorderOptions{
		RoomID: roomID, Cookie: cookie, Quality: cfg.Watch.Quality,
		FFmpegPath: cfg.Watch.FFmpegPath, TempDir: cfg.Watch.TempDir,
		Timeout: time.Duration(cfg.Watch.HTTPTimeoutSeconds) * time.Second,
	})
	if err != nil {
		return nil, "看播录制器装配失败：" + err.Error()
	}

	var framer watch.Framer
	var describer watch.Describer
	visionOn := cfg.Watch.VisionEnabled
	if visionOn {
		framer, err = watch.NewFFmpegFramer(watch.FFmpegFramerOptions{
			FFmpegPath: cfg.Watch.FFmpegPath, FFprobePath: cfg.Watch.FFprobePath,
			TempDir: cfg.Watch.TempDir,
		})
		if err != nil {
			visionOn = false
		} else {
			describer, err = buildVisionDescriber(cfg, usage)
			if err != nil {
				visionOn = false
			}
		}
	}

	var audioExtractor watch.AudioExtractor
	var transcriber watch.Transcriber
	audioOn := cfg.Watch.AudioEnabled && strings.TrimSpace(cfg.Watch.ASREndpoint) != ""
	if audioOn {
		audioExtractor, err = watch.NewFFmpegAudioExtractor(watch.FFmpegAudioExtractorOptions{
			FFmpegPath: cfg.Watch.FFmpegPath, FFprobePath: cfg.Watch.FFprobePath,
			TempDir: cfg.Watch.TempDir,
		})
		if err != nil {
			audioOn = false
		} else {
			transcriber, err = watch.NewHTTPTranscriber(cfg.Watch.ASREndpoint, nil,
				time.Duration(cfg.Watch.ASRTimeoutSeconds)*time.Second)
			if err != nil {
				audioOn = false
			}
		}
	}
	if !visionOn && !audioOn {
		return nil, "视觉与音频均不可用，看播降级为 disabled"
	}
	pipeline, err := watch.NewPipeline(recorder, framer, describer, transcriber, audioExtractor, watch.PipelineOptions{
		Seconds: cfg.Watch.Seconds, Frames: cfg.Watch.Frames, Logger: logger,
		DisableVision: !visionOn, DisableAudio: !audioOn,
	})
	if err != nil {
		return nil, "看播流水线装配失败：" + err.Error()
	}
	source, err := perceptionadapter.NewPipelineSource(pipeline)
	if err != nil {
		return nil, "看播感知适配失败：" + err.Error()
	}
	state := "vision+audio"
	if !visionOn {
		state = "audio_only"
	} else if !audioOn {
		state = "vision_only"
	}
	return source, state
}

func buildVisionDescriber(cfg configv2.Config, usage *obs.UsageRecorder) (*watch.OpenAIDescriber, error) {
	visionBase := strings.TrimSpace(cfg.Watch.VisionBaseURL)
	if visionBase == "" {
		visionBase = cfg.LLM.BaseURL
	}
	visionKey := os.Getenv(cfg.Watch.VisionAPIKeyEnv)
	if visionKey == "" {
		visionKey = cfg.LLMKey()
	}
	return watch.NewOpenAIDescriber(visionBase, visionKey, cfg.Watch.VisionModel, nil,
		time.Duration(cfg.Watch.VisionTimeoutSeconds)*time.Second, visionUsageSink(usage, cfg.Watch.VisionModel, visionBase))
}

func watchStreamID(cfg configv2.Config) string {
	roomID := strings.TrimSpace(cfg.Watch.RoomID)
	if roomID == "" {
		roomID = strings.TrimSpace(cfg.Channels.Live.RoomID)
	}
	return roomID
}

func loadWatchCookie(envName, fileName string) (string, error) {
	if name := strings.TrimSpace(envName); name != "" {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value, nil
		}
	}
	path := strings.TrimSpace(os.Getenv(fileName))
	// 兼容直接传入显式路径，未配置的变量名不能回退到工作目录下的同名文件。
	if dir, _ := filepath.Split(fileName); path == "" && dir != "" {
		path = fileName
	}
	if path != "" {
		raw, err := os.ReadFile(path) //nolint:gosec // 路径来自本机操作者配置或环境变量，允许工作目录以外的凭据文件。
		if err != nil {
			return "", errors.New("读取看播凭据文件失败")
		}
		value := strings.TrimSpace(string(raw))
		if strings.ContainsAny(value, "\r\n\x00") {
			return "", errors.New("看播凭据文件格式错误")
		}
		if value != "" {
			return value, nil
		}
	}
	return "", errors.New("看播已启用但没有凭据")
}
