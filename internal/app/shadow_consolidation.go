package app

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/adapters/postgres"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/shadowcog"
)

func (a *App) consolidationClient() (*llm.ReflectionClient, error) {
	cfg := a.Config
	v := cfg.ShadowMemory
	if !cfg.EffectiveShadowMemoryEnabled() || !v.ConsolidationEnabled || !v.L2Enabled {
		return nil, nil
	}
	if !cfg.LLM.Enabled {
		return nil, errors.New("巩固 Reasoner 需要启用主模型")
	}
	meter := consolidationMeter{app: a, catalog: pricingCatalogFromConfig(cfg.Billing)}
	input, output := meter.reserveRates()
	client, err := llm.NewMainReflection(llm.ReflectionOptions{OpenAIOptions: llm.OpenAIOptions{
		BaseURL: cfg.LLM.BaseURL, Model: cfg.LLM.Model, APIKey: cfg.LLMKey(), Timeout: min(25*time.Second, time.Duration(cfg.LLM.TimeoutSeconds)*time.Second)},
		Thinking: "omit", Meter: meter, InputMicros: input, OutputMicros: output})
	if err != nil {
		return nil, errors.New("巩固 Reasoner 主模型配置无效")
	}
	return client, nil
}

func checkConsolidation(cfg configv2.Config) error {
	_, err := (&App{Config: cfg}).consolidationClient()
	return err
}

func (a *App) startConsolidation(ctx context.Context) error {
	client, err := a.consolidationClient()
	if err != nil {
		return err
	}
	var store *postgres.ShadowStore
	if events, ok := a.Stores.Events.(*postgres.EventStore); ok {
		store = events.Shadow()
	}
	if a.Web != nil {
		a.Web.MountConsolidation(func(ctx context.Context) (cognition.ConsolidationStats, error) {
			if store == nil {
				return cognition.ConsolidationStats{}, nil
			}
			stats, err := store.ConsolidationStatus(ctx)
			stats.Enabled = client != nil
			return stats, err
		})
	}
	if store == nil || client == nil {
		return nil
	}
	runner := shadowcog.NewConsolidationRunner(store, client)
	runner.L2Only = true
	schedule := a.Config.ShadowMemory.Schedule()
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			op, cancel := context.WithTimeout(ctx, 5*time.Second)
			scheduleErr := store.ScheduleConsolidation(op, schedule)
			cancel()
			stepErr := runner.Step(ctx)
			if (scheduleErr != nil || stepErr != nil) && ctx.Err() == nil && a.Metrics != nil {
				a.Metrics.IncFailed()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return nil
}

type consolidationMeter struct {
	app     *App
	catalog obs.PricingCatalog
}

// 预占采用报价上界，避免跨峰谷时低估。未配置报价时仍预占 token，账单显示未定价。
func (m consolidationMeter) reserveRates() (int64, int64) {
	for _, p := range m.catalog.Prices {
		if !strings.EqualFold(strings.TrimSpace(p.Model), strings.TrimSpace(m.app.Config.LLM.Model)) {
			continue
		}
		factor := max(1, p.PeakMultiplier)
		input := p.InputPer1M
		if p.CachedInputPer1M != nil {
			input = max(input, *p.CachedInputPer1M)
		}
		return int64(math.Ceil(input * factor)), int64(math.Ceil(p.OutputPer1M * factor))
	}
	return 0, 0
}

// 预算由 Runner 统一预占与结算。这里只记录真实请求，并返回当次实际用量对应的微元估算。
func (m consolidationMeter) Call(ctx context.Context, purpose string, _ cognition.Amount, fn func(context.Context) (cognition.Usage, error)) (cognition.Usage, error) {
	a := m.app
	clock := a.Now
	if clock == nil {
		clock = time.Now
	}
	at := clock().UTC()
	start := time.Now()
	var call llm.ReflectionCall
	u, err := fn(llm.WithReflectionCall(ctx, &call))
	if !call.Sent {
		return u, err
	}
	rec := obs.NormalizeUsageRecord(obs.LLMUsageRecord{
		Model: a.Config.LLM.Model, Purpose: purpose, CreatedAt: at, RequestID: call.RequestID,
		ProviderScope: reasonerProviderScope(a.Reasoner, a.Config.LLM.BaseURL),
		PromptTokens:  call.Usage.PromptTokens, CompletionTokens: call.Usage.CompletionTokens, CachedPromptTokens: call.Usage.CachedPromptTokens,
		LatencyMS: int(time.Since(start).Milliseconds()), OK: err == nil, ErrorCode: reasonerUsageErrorCode(err),
	}, at)
	// 计量写入失败不触发已完成的付费推理重试。
	if _, recordErr := a.Usage.Record(ctx, rec); recordErr != nil && a.Metrics != nil {
		a.Metrics.IncFailed()
	}
	if !u.Unknown {
		s := obs.NewUsageSummary()
		s.Total.AddRecord(rec)
		s.ByModel[rec.Model] = s.Total
		if obs.BeijingPeak(at) {
			s.PeakByModel[rec.Model] = s.Total
		}
		u.Cost = int64(math.Round(obs.EstimateCost(s, m.catalog).TotalCost * 1e6))
	}
	return u, err
}
