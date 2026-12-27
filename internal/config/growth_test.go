package config

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestGrowthConfigDefaultsReuseAndValidation(t *testing.T) {
	cfg := Default()
	if cfg.Growth.Enabled {
		t.Fatal("growth 默认开关必须关闭")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("默认配置应合法: %v", err)
	}

	// 默认复用 [llm] 模型与凭据 env
	t.Setenv("FISH_LLM_KEY", "base-key")
	baseURL, model, apiKey, timeout := cfg.EffectiveGrowthLLM()
	if baseURL != cfg.LLM.BaseURL || model != cfg.LLM.Model || apiKey != "base-key" || timeout.Seconds() != float64(cfg.LLM.TimeoutSeconds) {
		t.Fatalf("默认应复用 llm 配置: base=%s model=%s key=%s timeout=%v", baseURL, model, apiKey, timeout)
	}

	// 支持独立模型名与独立 key env 覆盖（始终复用 [llm].base_url 防主密钥跨主机外发）
	t.Setenv("FISH_GROWTH_KEY", "growth-only-key")
	cfg.Growth.Enabled = true
	cfg.Growth.Model = "deepseek-chat"
	cfg.Growth.APIKeyEnv = "FISH_GROWTH_KEY"
	cfg.Growth.TimeoutSeconds = 45
	if err := cfg.Validate(); err != nil {
		t.Fatalf("独立 growth 配置应通过校验: %v", err)
	}
	baseURL, model, apiKey, timeout = cfg.EffectiveGrowthLLM()
	if baseURL != cfg.LLM.BaseURL || model != "deepseek-chat" || apiKey != "growth-only-key" || timeout.Seconds() != 45 {
		t.Fatalf("独立 growth 路由解析错误: base=%s model=%s key=%s timeout=%v", baseURL, model, apiKey, timeout)
	}

	// 超限预算/步数校验必须拦截
	for name, mutate := range map[string]func(*Config){
		"share_over_15pct": func(c *Config) { c.Growth.DailyBudgetShare = 0.25 },
		"input_over_40k":   func(c *Config) { c.Growth.MaxRunInputTokens = 40001 },
		"output_over_8k":   func(c *Config) { c.Growth.MaxRunOutputTokens = 8001 },
		"steps_over_3":     func(c *Config) { c.Growth.Phase2MaxSteps = 4 },
		"negative_budget":  func(c *Config) { c.Growth.DailyTokenBudget = -1 },
	} {
		bad := Default()
		mutate(&bad)
		if err := bad.Validate(); err == nil {
			t.Fatalf("%s 应被 Validate 拒绝", name)
		}
	}
}

func TestExampleTomlLoadsCleanly(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法定位当前测试路径")
	}
	examplePath := filepath.Join(filepath.Dir(thisFile), "..", "..", "config", "fishd.example.toml")
	cfg, err := Load(examplePath)
	if err != nil {
		t.Fatalf("fishd.example.toml 加载失败: %v", err)
	}
	if cfg.Growth.Enabled {
		t.Fatal("fishd.example.toml 中 growth.enabled 必须默认为 false")
	}
}
