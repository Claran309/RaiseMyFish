package app

import (
	"context"
	"errors"
	"strings"
	"time"

	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/reasoner"
	coreembedding "RaiseMyFish/internal/embedding"
	"RaiseMyFish/internal/llmmeta"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/watch"
)

func pricingCatalogFromConfig(cfg configv2.Billing) obs.PricingCatalog {
	currency := strings.TrimSpace(cfg.Currency)
	if currency == "" {
		currency = "CNY"
	}
	prices := make([]obs.ModelPrice, 0, len(cfg.Prices))
	for _, p := range cfg.Prices {
		item := obs.ModelPrice{PeakMultiplier: p.PeakMultiplier, PerCall: p.PerCall,
			Model:       strings.TrimSpace(p.Model),
			InputPer1M:  p.InputPer1M,
			OutputPer1M: p.OutputPer1M,
		}
		if p.CachedInputPer1M != nil {
			v := *p.CachedInputPer1M
			item.CachedInputPer1M = &v
		}
		prices = append(prices, item)
	}
	return obs.PricingCatalog{Currency: currency, Prices: prices}
}

func (a *App) defaultLLMModel() string {
	if a == nil {
		return ""
	}
	if a.LLMEnabled && strings.TrimSpace(a.Config.LLM.Model) != "" {
		return strings.TrimSpace(a.Config.LLM.Model)
	}
	return "fake"
}

type endpointAware interface {
	Endpoint() string
}

func reasonerProviderScope(model reasoner.Reasoner, fallbackBaseURL string) string {
	if aware, ok := model.(endpointAware); ok {
		if endpoint := strings.TrimSpace(aware.Endpoint()); endpoint != "" {
			return obs.ProviderScopeFromEndpoint("llm", endpoint)
		}
	}
	if base := strings.TrimSpace(fallbackBaseURL); base != "" {
		return obs.ProviderScopeFromEndpoint("llm", base)
	}
	return "llm:fake"
}

// recordReasonerUsage 统一把后台摘要、反思等 App 层 Reasoner 调用落入 llm_usage 账本与指标。
func (a *App) recordReasonerUsage(ctx context.Context, purpose, traceID, contextID string, resp reasoner.Response, err error, elapsed time.Duration) {
	if a == nil {
		return
	}
	model := strings.TrimSpace(resp.Model)
	if model == "" {
		model = a.defaultLLMModel()
	}
	latency := resp.Latency
	if latency <= 0 {
		latency = elapsed
	}
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	usage := resp.EffectiveUsage()
	rec := obs.LLMUsageRecord{
		TraceID:            traceID,
		ContextID:          contextID,
		Model:              model,
		Purpose:            purpose,
		ProviderScope:      reasonerProviderScope(a.Reasoner, a.Config.LLM.BaseURL),
		RequestID:          resp.RequestID,
		PromptTokens:       usage.PromptTokens,
		CompletionTokens:   usage.CompletionTokens,
		CachedPromptTokens: usage.CachedPromptTokens,
		LatencyMS:          int(latency.Milliseconds()),
		OK:                 err == nil,
		ErrorCode:          reasonerUsageErrorCode(err),
		CreatedAt:          now().UTC(),
	}
	if a.Usage != nil {
		_, _ = a.Usage.Record(ctx, rec)
		return
	}
	if a.Metrics != nil {
		normalized := obs.NormalizeUsageRecord(rec, now().UTC())
		prompt, cached, completion := 0, 0, 0
		if normalized.PromptTokens != nil {
			prompt = *normalized.PromptTokens
		}
		if normalized.CachedPromptTokens != nil {
			cached = *normalized.CachedPromptTokens
		}
		if normalized.CompletionTokens != nil {
			completion = *normalized.CompletionTokens
		}
		a.Metrics.AddLLMUsage(obs.MetricsPurpose(purpose), prompt, cached, completion, normalized.UsageKnown)
	}
}

func toolStepUsageCallback(recorder *obs.UsageRecorder, defaultModel, providerScope string) func(context.Context, toolruntime.StepUsage) {
	if recorder == nil {
		return nil
	}
	return func(ctx context.Context, step toolruntime.StepUsage) {
		model := strings.TrimSpace(step.Model)
		if model == "" {
			model = strings.TrimSpace(defaultModel)
		}
		_, _ = recorder.Record(ctx, obs.LLMUsageRecord{
			TraceID:            step.TraceID,
			ContextID:          step.ContextID,
			Model:              model,
			Purpose:            step.Purpose,
			ProviderScope:      providerScope,
			RequestID:          step.RequestID,
			PromptTokens:       step.Usage.PromptTokens,
			CompletionTokens:   step.Usage.CompletionTokens,
			CachedPromptTokens: step.Usage.CachedPromptTokens,
			LatencyMS:          int(step.Latency.Milliseconds()),
			OK:                 step.OK,
			ErrorCode:          step.ErrorCode,
		})
	}
}

// visionUsageSink 把 OpenAIDescriber 每次视觉调用落账到 llm_usage 与进程指标。
func visionUsageSink(recorder *obs.UsageRecorder, fallbackModel string, fallbackEndpoint ...string) watch.UsageSink {
	if recorder == nil {
		return nil
	}
	fallbackEP := ""
	if len(fallbackEndpoint) > 0 {
		fallbackEP = strings.TrimSpace(fallbackEndpoint[0])
	}
	return func(ctx context.Context, usage watch.VisionUsage, ok bool, elapsed time.Duration) {
		model := strings.TrimSpace(usage.Model)
		if model == "" {
			model = strings.TrimSpace(fallbackModel)
		}
		endpoint := strings.TrimSpace(usage.Endpoint)
		if endpoint == "" {
			endpoint = fallbackEP
		}
		meta := llmmeta.From(ctx)
		traceID := meta.CorrelationID
		if traceID == "" {
			traceID = obs.TraceID(ctx)
		}
		_, _ = recorder.Record(ctx, obs.LLMUsageRecord{
			TraceID:            traceID,
			Model:              model,
			Purpose:            string(llmmeta.PurposeVision),
			ProviderScope:      obs.ProviderScopeFromEndpoint("vision", endpoint),
			RequestID:          usage.RequestID,
			PromptTokens:       usage.InputTokens,
			CompletionTokens:   usage.OutputTokens,
			CachedPromptTokens: usage.CachedInputTokens,
			LatencyMS:          int(elapsed.Milliseconds()),
			OK:                 ok,
			ErrorCode:          usage.ErrorCode,
		})
	}
}

// embeddingUsageSink 把 embedding HTTP 尝试（后台索引回填与查询检索）落账到 llm_usage 与指标。
func embeddingUsageSink(recorder *obs.UsageRecorder, fallbackModel string, fallbackEndpoint ...string) coreembedding.UsageSink {
	if recorder == nil {
		return nil
	}
	fallbackEP := ""
	if len(fallbackEndpoint) > 0 {
		fallbackEP = strings.TrimSpace(fallbackEndpoint[0])
	}
	return func(ctx context.Context, usage coreembedding.Usage) {
		meta := llmmeta.From(ctx)
		purpose := string(meta.Purpose)
		if purpose == "" {
			purpose = string(llmmeta.PurposeEmbedQuery)
		}
		traceID := meta.CorrelationID
		if traceID == "" {
			traceID = obs.TraceID(ctx)
		}
		model := strings.TrimSpace(usage.Model)
		if model == "" {
			model = strings.TrimSpace(fallbackModel)
		}
		endpoint := strings.TrimSpace(usage.Endpoint)
		if endpoint == "" {
			endpoint = fallbackEP
		}
		_, _ = recorder.Record(ctx, obs.LLMUsageRecord{
			TraceID:            traceID,
			Model:              model,
			Purpose:            purpose,
			ProviderScope:      obs.ProviderScopeFromEndpoint("embedding", endpoint),
			RequestID:          usage.RequestID,
			PromptTokens:       usage.InputTokens,
			CachedPromptTokens: usage.CachedInputTokens,
			LatencyMS:          usage.Milliseconds,
			OK:                 usage.OK,
			ErrorCode:          usage.ErrorCode,
			CreatedAt:          usage.At,
		})
	}
}

func reasonerUsageErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var typed *reasoner.Error
	if errors.As(err, &typed) {
		return typed.ErrorCode()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "llm_error"
}
