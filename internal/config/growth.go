package config

import (
	"errors"
	"math"
	"os"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
)

// Growth 配置 V4-M4/M4.5 两阶段异步成长服务参数。
// 默认关闭（enabled = false）；始终复用 [llm].base_url 避免主密钥跨主机外发，
// 模型名与密钥环境变量可独立覆盖，缺失密钥时优雅降级。
type Growth struct {
	Enabled                  bool    `toml:"enabled"`
	TickSeconds              int     `toml:"tick_seconds"`
	Model                    string  `toml:"model"`
	APIKeyEnv                string  `toml:"api_key_env"`
	Thinking                 string  `toml:"thinking"`
	TimeoutSeconds           int     `toml:"timeout_seconds"`
	DailyTokenBudget         int64   `toml:"daily_token_budget"`
	HourlyTokenBudget        int64   `toml:"hourly_token_budget"`
	DailyBudgetShare         float64 `toml:"daily_budget_share"`
	MaxRunInputTokens        int     `toml:"max_run_input_tokens"`
	MaxRunOutputTokens       int     `toml:"max_run_output_tokens"`
	Phase1MaxTokens          int     `toml:"phase1_max_tokens"`
	Phase2MaxTokens          int     `toml:"phase2_max_tokens"`
	Phase2MaxSteps           int     `toml:"phase2_max_steps"`
	Phase1QuietSeconds       int     `toml:"phase1_quiet_seconds"`
	ForegroundQueueThreshold int     `toml:"foreground_queue_threshold"`
}

func defaultGrowth() Growth {
	return Growth{
		Enabled:            false,
		TickSeconds:        60,
		DailyTokenBudget:   1_000_000,
		DailyBudgetShare:   c.DefaultGrowthDailyBudgetShare,
		MaxRunInputTokens:  c.DefaultPhase2MaxInputTokens,
		MaxRunOutputTokens: c.DefaultPhase2MaxOutputTokens,
		Phase1MaxTokens:    c.DefaultPhase1EstOutputTokens,
		Phase2MaxTokens:    c.DefaultPhase2StepEstOutputTokens,
		Phase2MaxSteps:     c.DefaultPhase2MaxSteps,
		Phase1QuietSeconds: int(c.DefaultPhase1QuietWindow / time.Second),
	}
}

func (g Growth) validate() error {
	if g.TickSeconds < 0 || g.TimeoutSeconds < 0 || g.Phase1QuietSeconds < 0 || g.ForegroundQueueThreshold < 0 {
		return errors.New("growth 时间与负载阈值参数不能为负")
	}
	if !validThinkingMode(g.Thinking) {
		return errors.New("growth.thinking 必须是 auto/disabled/enabled/omit")
	}
	if g.DailyTokenBudget < 0 || g.HourlyTokenBudget < 0 {
		return errors.New("growth token 预算不能为负")
	}
	if math.IsNaN(g.DailyBudgetShare) || math.IsInf(g.DailyBudgetShare, 0) || g.DailyBudgetShare < 0 || g.DailyBudgetShare > c.DefaultGrowthDailyBudgetShare {
		return errors.New("growth.daily_budget_share 必须在 [0, 0.15] 范围内")
	}
	if g.MaxRunInputTokens < 0 || g.MaxRunInputTokens > c.DefaultPhase2MaxInputTokens {
		return errors.New("growth.max_run_input_tokens 不能超过 40000")
	}
	if g.MaxRunOutputTokens < 0 || g.MaxRunOutputTokens > c.DefaultPhase2MaxOutputTokens {
		return errors.New("growth.max_run_output_tokens 不能超过 8000")
	}
	if g.Phase1MaxTokens < 0 || g.Phase1MaxTokens > c.DefaultPhase2MaxOutputTokens {
		return errors.New("growth.phase1_max_tokens 不能超过 8000")
	}
	if g.Phase2MaxTokens < 0 || g.Phase2MaxTokens > c.DefaultPhase2MaxOutputTokens {
		return errors.New("growth.phase2_max_tokens 不能超过 8000")
	}
	if g.Phase2MaxSteps < 0 || g.Phase2MaxSteps > c.DefaultPhase2MaxSteps {
		return errors.New("growth.phase2_max_steps 不能超过 3")
	}
	return nil
}

// EffectiveGrowthThinking 返回 GrowthService 结构化提取/巩固生效的 thinking 控制模式（空值继承 [llm].structured_thinking）。
func (c Config) EffectiveGrowthThinking() string {
	if mode := strings.ToLower(strings.TrimSpace(c.Growth.Thinking)); mode != "" {
		return mode
	}
	return c.EffectiveStructuredThinking()
}

// GrowthLLMKey 解析 GrowthService 密钥；未单独配置 api_key_env 时优雅复用 [llm].api_key_env。
func (c Config) GrowthLLMKey() string {
	if env := strings.TrimSpace(c.Growth.APIKeyEnv); env != "" {
		return strings.TrimSpace(os.Getenv(env))
	}
	return c.LLMKey()
}

// EffectiveGrowthLLM 返回 GrowthService 生效的连接参数（复用 [llm].base_url，空模型/密钥自动复用 [llm] 配置）。
func (c Config) EffectiveGrowthLLM() (baseURL, model, apiKey string, timeout time.Duration) {
	baseURL = strings.TrimSpace(c.LLM.BaseURL)
	model = strings.TrimSpace(c.Growth.Model)
	if model == "" {
		model = strings.TrimSpace(c.LLM.Model)
	}
	apiKey = c.GrowthLLMKey()
	timeoutSec := c.Growth.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = c.LLM.TimeoutSeconds
	}
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	return baseURL, model, apiKey, time.Duration(timeoutSec) * time.Second
}
