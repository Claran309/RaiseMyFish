package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaultsAndEnv(t *testing.T) {
	t.Setenv("FISH_REFACTOR_DSN", "postgres://refactor")
	t.Setenv("FISH_LOG_LEVEL", "debug")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Level != "debug" || cfg.ConfigVersion != 2 {
		t.Fatalf("默认/环境覆盖失败：%+v", cfg)
	}
	dsn, err := cfg.DSN()
	if err != nil || dsn != "postgres://refactor" {
		t.Fatalf("DSN 解析失败：%v %s", err, dsn)
	}
}

func TestLoadRejectsUnknownFieldsAndOldVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fishd.toml")
	if err := os.WriteFile(path, []byte("config_version=2\n[unknown]\nx=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("未知字段应被拒绝")
	}
	if err := os.WriteFile(path, []byte("config_version=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("旧版本应被拒绝")
	}
}

func TestWatchDefaultsActiveAndAllowsVisionOnly(t *testing.T) {
	cfg := Default()
	if !cfg.Watch.Enabled || !cfg.Watch.AutoStart || !cfg.Watch.VisionEnabled || !cfg.Watch.AudioEnabled {
		t.Fatalf("产品默认应主动看播：%+v", cfg.Watch)
	}
	if cfg.Watch.ASREndpoint == "" {
		t.Fatalf("产品默认必须设置可尝试的本地 ASR endpoint：%+v", cfg.Watch)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("缺 room/asr 时不应阻断启动：%v", err)
	}
	cfg.Watch.RoomID = "1"
	cfg.Watch.ASREndpoint = "http://127.0.0.1:9000/v1/audio/transcriptions"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("完整 watch 配置应通过：%v", err)
	}
}

func TestWebSearchProtocolValidation(t *testing.T) {
	cfg := Default()
	cfg.Tools.WebSearchURL = "https://search.example/v1"
	cfg.Tools.WebSearchProtocol = "invalid"
	if err := cfg.Validate(); err == nil {
		t.Fatal("未知搜索协议应拒绝")
	}
	cfg.Tools.WebSearchProtocol = "searxng"
	cfg.Tools.WebSearchTimeoutSeconds = 5
	if err := cfg.Validate(); err != nil {
		t.Fatalf("合法搜索配置应通过：%v", err)
	}
}

func TestBillingPricingValidation(t *testing.T) {
	cached := 0.5
	cfg := Default()
	cfg.Billing = Billing{
		Currency: "CNY",
		Prices: []ModelPrice{{
			Model: "deepseek-chat", InputPer1M: 2.0, CachedInputPer1M: &cached, OutputPer1M: 8.0,
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("合法计费报价应通过：%v", err)
	}
	bad := cfg
	neg := -1.0
	bad.Billing.Prices = []ModelPrice{{Model: "deepseek-chat", InputPer1M: 2.0, CachedInputPer1M: &neg, OutputPer1M: 8.0}}
	if err := bad.Validate(); err == nil {
		t.Fatal("负缓存单价应拒绝")
	}
	dup := cfg
	dup.Billing.Prices = []ModelPrice{
		{Model: "deepseek-chat", InputPer1M: 2.0, OutputPer1M: 8.0},
		{Model: "DeepSeek-Chat", InputPer1M: 2.0, OutputPer1M: 8.0},
	}
	if err := dup.Validate(); err == nil {
		t.Fatal("重复模型报价应拒绝")
	}
}

func TestStrongLLMConfigDefaultsAndValidation(t *testing.T) {
	cfg := Default()
	if cfg.HasStrongLLM() {
		t.Fatal("默认配置不应标记 HasStrongLLM")
	}
	baseURL, model, _, timeout := cfg.EffectiveStrongLLM()
	if baseURL != cfg.LLM.BaseURL || model != cfg.LLM.Model || timeout.Seconds() != float64(cfg.LLM.TimeoutSeconds) {
		t.Fatalf("未配置 Strong 档时应优雅回退默认模型：%s %s %v", baseURL, model, timeout)
	}

	t.Setenv("FISH_LLM_KEY", "default-key")
	t.Setenv("FISH_STRONG_KEY", "strong-key")
	cfg.LLM.StrongModel = "deepseek-reasoner"
	cfg.LLM.StrongBaseURL = "https://strong.example.invalid/v1"
	cfg.LLM.StrongAPIKeyEnv = "FISH_STRONG_KEY"
	cfg.LLM.StrongTimeoutSeconds = 90
	if !cfg.HasStrongLLM() {
		t.Fatal("显式配置 Strong 档后 HasStrongLLM 应为 true")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("合法 Strong 档配置应通过校验：%v", err)
	}
	baseURL, model, apiKey, timeout := cfg.EffectiveStrongLLM()
	if baseURL != "https://strong.example.invalid/v1" || model != "deepseek-reasoner" || apiKey != "strong-key" || timeout.Seconds() != 90 {
		t.Fatalf("Strong 档有效配置错误：%s %s %s %v", baseURL, model, apiKey, timeout)
	}

	bad := cfg
	bad.LLM.StrongTimeoutSeconds = -1
	if err := bad.Validate(); err == nil {
		t.Fatal("负数 strong_timeout_seconds 应被拒绝")
	}
}

func TestContextDefaults(t *testing.T) {
	cfg := Default()
	x := cfg.Context
	if x.MaxPromptTokens != 32768 || x.Zone2MaxTokens != 16000 || x.Zone3MaxTokens != 3200 || x.CompactionSoftWatermark != 28000 || x.CompactionTailTurns != 14 || x.ToolFastMaxSteps != 2 || x.ToolStrongMaxSteps != 4 {
		t.Fatal(x)
	}
	path := filepath.Join(t.TempDir(), "context.toml")
	for _, n := range []string{"11", "12", "16", "17"} {
		if err := os.WriteFile(path, []byte("config_version=2\n[context]\nmax_prompt_tokens=12000\ncompaction_tail_turns="+n), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if (err == nil) != (n == "12" || n == "16") {
			t.Fatal(n, err)
		}
	}
}
