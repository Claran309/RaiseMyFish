package app

import (
	"context"
	"os"
	"strings"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/growth"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const defaultGrowthTick = 60 * time.Second

type appGrowthPressureChecker struct {
	metrics   *obs.Metrics
	threshold int64
}

func (p appGrowthPressureChecker) ShouldDegrade(_ context.Context) (bool, string) {
	if p.metrics == nil || p.threshold <= 0 {
		return false, ""
	}
	if p.metrics.Snapshot().QueueDepth >= p.threshold {
		return true, "foreground_high_load"
	}
	return false, ""
}

// buildGrowthService 从配置与持久化端口装配生产 GrowthService：
// 1. 默认开关关闭（growth.enabled=false）时不装配后台服务；
// 2. 独立构造干净 OpenAI 兼容客户端（零对话 Hook 继承），空模型/地址自动复用 [llm]；
// 3. 缺失 API Key 时优雅降级为纯确定性维护模式，不阻塞进程启动与退出。
func buildGrowthService(
	cfg configv2.Config,
	stores Stores,
	metrics *obs.Metrics,
	now func() time.Time,
) (*growth.Service, bool, string, error) {
	if !cfg.Growth.Enabled {
		return nil, false, "disabled", nil
	}
	if stores.Growth == nil {
		return nil, true, "growth_store_unavailable", nil
	}
	feed := stores.GrowthTriggerFeed
	if feed == nil {
		feed, _ = stores.Growth.(cognition.GrowthTriggerFeed)
	}
	maint := stores.GrowthMaintenance
	if maint == nil {
		maint, _ = stores.Growth.(cognition.GrowthMaintenanceRunner)
	}

	baseURL, model, apiKey, timeout := cfg.EffectiveGrowthLLM()
	var (
		extractor     cognition.GrowthExtractor
		consolidator  cognition.GrowthConsolidator
		llmDegraded   bool
		degradeReason string
	)
	if strings.TrimSpace(apiKey) == "" {
		llmDegraded = true
		degradeReason = "missing_api_key"
	} else {
		client, err := llm.NewGrowthClient(llm.GrowthClientOptions{
			BaseURL:  baseURL,
			APIKey:   apiKey,
			Model:    model,
			Thinking: cfg.EffectiveGrowthThinking(),
			Timeout:  timeout,
		})
		if err != nil {
			return nil, false, "", err
		}
		extractor = client
		consolidator = client
	}

	threshold := cfg.Growth.ForegroundQueueThreshold
	if threshold <= 0 {
		threshold = max(4, cfg.Worker.Queue/4)
	}
	pressure := appGrowthPressureChecker{
		metrics:   metrics,
		threshold: int64(threshold),
	}

	quietWin := time.Duration(cfg.Growth.Phase1QuietSeconds) * time.Second
	growthLogger := zap.New(zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.Lock(os.Stderr),
		zap.InfoLevel,
	))
	svc := growth.NewService(growth.Config{
		WorkerID:                  id.New("growth-worker"),
		Phase1QuietWindow:         quietWin,
		CallTimeout:               timeout,
		TotalDailyTokenBudget:     cfg.Growth.DailyTokenBudget,
		TotalHourlyTokenBudget:    cfg.Growth.HourlyTokenBudget,
		DailyBudgetShare:          cfg.Growth.DailyBudgetShare,
		MaxRunInputTokens:         cfg.Growth.MaxRunInputTokens,
		MaxRunOutputTokens:        cfg.Growth.MaxRunOutputTokens,
		Phase1EstOutputTokens:     cfg.Growth.Phase1MaxTokens,
		Phase2StepEstOutputTokens: cfg.Growth.Phase2MaxTokens,
		Phase2MaxSteps:            cfg.Growth.Phase2MaxSteps,
		TriggerFeed:               feed,
		Logger:                    growthLogger,
		Clock:                     now,
		OnLoopError: func(error) {
			if metrics != nil {
				metrics.IncFailed()
			}
		},
	}, stores.Growth, extractor, consolidator, pressure, maint)

	return svc, llmDegraded, degradeReason, nil
}

// startGrowth 在 App.Run 生命周期内启动 GrowthService 异步调度循环，随 ctx 取消优雅退出。
func (a *App) startGrowth(ctx context.Context) error {
	if !a.Config.Growth.Enabled || a.Growth == nil {
		return nil
	}
	tick := a.growthTick
	if tick <= 0 {
		if a.Config.Growth.TickSeconds > 0 {
			tick = time.Duration(a.Config.Growth.TickSeconds) * time.Second
		} else {
			tick = defaultGrowthTick
		}
	}
	wakeCh := a.growthWake
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		_ = a.Growth.RunLoop(ctx, tick, wakeCh)
	}()
	return nil
}

// WakeGrowth 非阻塞唤醒 GrowthService 立刻执行一轮调度周期。
func (a *App) WakeGrowth() {
	if a == nil || a.growthWake == nil {
		return
	}
	select {
	case a.growthWake <- struct{}{}:
	default:
	}
}
