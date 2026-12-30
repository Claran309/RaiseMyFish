package app

import (
	"os"
	"path/filepath"
	"testing"

	configv2 "RaiseMyFish/internal/config"
	"go.uber.org/zap"
)

func TestBuildWatchSourceDegradesByModalityWithoutFailingStartup(t *testing.T) {
	t.Setenv("FISH_WATCH_TEST_COOKIE", "SESSDATA=test")
	base := configv2.Default()
	base.Watch.RoomID = "100"
	base.Watch.CookieEnv = "FISH_WATCH_TEST_COOKIE"
	base.Watch.CookieFileEnv = ""
	base.Watch.TempDir = t.TempDir()
	base.Watch.FFmpegPath = "ffmpeg"
	base.Watch.FFprobePath = "ffprobe"
	base.Watch.VisionBaseURL = "http://127.0.0.1:9/v1"
	base.Watch.VisionModel = "vision"
	base.Watch.ASREndpoint = ""
	base.Watch.AudioEnabled = true
	source, modalities := buildWatchSource(base, zap.NewNop())
	if source == nil || modalities != "vision_only" {
		t.Fatalf("缺 ASR 时应视觉-only，而不是启动失败：source=%v modes=%s", source, modalities)
	}

	audioOnly := base
	audioOnly.Watch.VisionEnabled = false
	audioOnly.Watch.ASREndpoint = "http://127.0.0.1:9/v1/audio/transcriptions"
	source, modalities = buildWatchSource(audioOnly, zap.NewNop())
	if source == nil || modalities != "audio_only" {
		t.Fatalf("视觉关闭时应允许音频-only：source=%v modes=%s", source, modalities)
	}

	disabled := base
	disabled.Watch.VisionEnabled = false
	disabled.Watch.AudioEnabled = false
	source, modalities = buildWatchSource(disabled, zap.NewNop())
	if source != nil || modalities == "" {
		t.Fatalf("两路都不可用时应明确 disabled 原因：source=%v modes=%s", source, modalities)
	}
}

func TestDefaultWatchBuildAttemptsVisionAndAudio(t *testing.T) {
	t.Setenv("FISH_WATCH_TEST_COOKIE", "SESSDATA=test")
	cfg := configv2.Default()
	cfg.Watch.RoomID = "100"
	cfg.Watch.CookieEnv = "FISH_WATCH_TEST_COOKIE"
	cfg.Watch.CookieFileEnv = ""
	cfg.Watch.TempDir = filepath.Join(t.TempDir(), "clips", "live")
	cfg.Watch.VisionBaseURL = "http://127.0.0.1:9/v1"
	source, modalities := buildWatchSource(cfg, zap.NewNop())
	if source == nil || modalities != "vision+audio" {
		t.Fatalf("默认配置应尝试视觉+ASR：source=%v modes=%s", source, modalities)
	}
	if info, err := os.Stat(cfg.Watch.TempDir); err != nil || !info.IsDir() {
		t.Fatalf("首次启动必须创建录制目录：%v", err)
	}
}

func TestS4BWatchCookieFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(path, []byte(" synthetic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const key = "FISH_BILI_COOKIE_FILE"
	t.Setenv(key, path)
	for _, name := range []string{key, path} {
		if got, err := loadWatchCookie("", name); err != nil || got != "synthetic" {
			t.Errorf("读凭据失败 %v", err)
		}
	}
	t.Setenv("TEST_WATCH_INLINE", "inline")
	if got, err := loadWatchCookie("TEST_WATCH_INLINE", key); err != nil || got != "inline" {
		t.Fatal("未优先使用直接凭据")
	}
	t.Setenv(key, "")
	if _, err := loadWatchCookie("", key); err == nil {
		t.Fatal("空路径应拒绝")
	}
}
