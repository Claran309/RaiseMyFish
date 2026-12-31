package obs

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// ModelPrice 定义单个模型的本地估算单价（每百万 token）。
// CachedInputPer1M 为 nil 时，缓存命中输入按 InputPer1M 计算（无缓存折扣差价）。
type ModelPrice struct {
	PeakMultiplier   float64  `json:"peak_multiplier"`
	PerCall          float64  `json:"per_call"`
	Model            string   `json:"model"`
	InputPer1M       float64  `json:"input_per_1m"`
	CachedInputPer1M *float64 `json:"cached_input_per_1m,omitempty"`
	OutputPer1M      float64  `json:"output_per_1m"`
}

// PricingCatalog 是本地配置的模型报价表；只用于估算金额，不代表供应商实际账单。
type PricingCatalog struct {
	Currency string       `json:"currency"`
	Prices   []ModelPrice `json:"prices"`
}

// ModelCostEstimate 是单个模型的估算明细。
type ModelCostEstimate struct {
	Model                    string  `json:"model"`
	Priced                   bool    `json:"priced"`
	Calls                    int64   `json:"calls"`
	KnownUsageCalls          int64   `json:"known_usage_calls"`
	UnknownUsageCalls        int64   `json:"unknown_usage_calls"`
	CacheUnknownCalls        int64   `json:"cache_unknown_calls"`
	PromptTokens             int64   `json:"prompt_tokens"`
	CachedPromptTokens       int64   `json:"cached_prompt_tokens"`
	UncachedPromptTokens     int64   `json:"uncached_prompt_tokens"`
	CacheUnknownPromptTokens int64   `json:"cache_unknown_prompt_tokens"`
	CompletionTokens         int64   `json:"completion_tokens"`
	InputCost                float64 `json:"input_cost"`
	CachedInputCost          float64 `json:"cached_input_cost"`
	OutputCost               float64 `json:"output_cost"`
	MinTotalCost             float64 `json:"min_total_cost"`
	MaxTotalCost             float64 `json:"max_total_cost"`
	TotalCost                float64 `json:"total_cost"`
}

// CostEstimate 是按本地单价与已记录用量算出的估算金额，明确区别于供应商实际账单。
// 当有缓存折扣单价但供应商未返回缓存命中明细时，通过 MinTotalCost/MaxTotalCost 给出区间并将 Status 标为 partial。
type CostEstimate struct {
	Status                   string              `json:"status"` // "unpriced" | "no_usage" | "unknown_usage" | "partial" | "estimated"
	Currency                 string              `json:"currency"`
	TotalCost                float64             `json:"total_cost"`
	MinTotalCost             float64             `json:"min_total_cost"`
	MaxTotalCost             float64             `json:"max_total_cost"`
	InputCost                float64             `json:"input_cost"`
	CachedInputCost          float64             `json:"cached_input_cost"`
	OutputCost               float64             `json:"output_cost"`
	PricedCalls              int64               `json:"priced_calls"`
	UnpricedCalls            int64               `json:"unpriced_calls"`
	UnpricedModels           []string            `json:"unpriced_models,omitempty"`
	UnknownUsageCalls        int64               `json:"unknown_usage_calls"`
	CacheUnknownCalls        int64               `json:"cache_unknown_calls"`
	CacheUnknownPromptTokens int64               `json:"cache_unknown_prompt_tokens"`
	Note                     string              `json:"note"`
	ByModel                  []ModelCostEstimate `json:"by_model,omitempty"`
}

// ProviderBilling 表示供应商实际账单数据源接入状态。
type ProviderBilling struct {
	Connected bool   `json:"connected"`
	Status    string `json:"status"`
	Label     string `json:"label"`
	Note      string `json:"note"`
}

// UsageReport 统一向面板与 API 区分：已记录用量、估算金额、供应商实际账单。
type UsageReport struct {
	Persistent      bool            `json:"persistent"`
	Recorded        UsageSummary    `json:"recorded"`
	Estimate        CostEstimate    `json:"estimate"`
	ProviderBilling ProviderBilling `json:"provider_billing"`
}

// UnconnectedProviderBilling 返回尚无供应商账单数据源时的明确声明。
func UnconnectedProviderBilling() ProviderBilling {
	return ProviderBilling{
		Connected: false,
		Status:    "unconnected",
		Label:     "未接入",
		Note:      "尚无供应商实际账单数据源，实际扣费以供应商控制台账单为准。",
	}
}

// EstimateCost 根据持久化用量汇总和本地报价表估算金额。
func EstimateCost(summary UsageSummary, catalog PricingCatalog) CostEstimate {
	currency := strings.TrimSpace(catalog.Currency)
	if currency == "" {
		currency = "CNY"
	}
	exact := map[string]ModelPrice{}
	lower := map[string]ModelPrice{}
	for _, price := range catalog.Prices {
		name := strings.TrimSpace(price.Model)
		if name == "" {
			continue
		}
		exact[name] = price
		lower[strings.ToLower(name)] = price
	}
	out := CostEstimate{
		Currency:          currency,
		UnknownUsageCalls: summary.Total.UnknownUsageCalls,
	}
	if summary.Total.Calls == 0 {
		if len(exact) == 0 {
			out.Status = "unpriced"
			out.Note = "尚未配置模型单价，且暂无已记录用量。"
		} else {
			out.Status = "no_usage"
			out.Note = "已配置本地单价，暂无已记录用量。"
		}
		return out
	}

	models := make([]string, 0, len(summary.ByModel))
	for model := range summary.ByModel {
		models = append(models, model)
	}
	sort.Strings(models)

	hasKnownPricedUsage := false
	for _, model := range models {
		bucket := summary.ByModel[model]
		displayModel := strings.TrimSpace(model)
		if displayModel == "" {
			displayModel = "<unknown>"
		}
		price, ok := exact[strings.TrimSpace(model)]
		if !ok {
			price, ok = lower[strings.ToLower(strings.TrimSpace(model))]
		}
		item := ModelCostEstimate{
			Model:                    displayModel,
			Priced:                   ok,
			Calls:                    bucket.Calls,
			KnownUsageCalls:          bucket.KnownUsageCalls,
			UnknownUsageCalls:        bucket.UnknownUsageCalls,
			CacheUnknownCalls:        bucket.CacheUnknownPromptCalls,
			PromptTokens:             bucket.PromptTokens,
			CachedPromptTokens:       bucket.CachedPromptTokens,
			UncachedPromptTokens:     bucket.UncachedPromptTokens,
			CacheUnknownPromptTokens: bucket.CacheUnknownPromptTokens,
			CompletionTokens:         bucket.CompletionTokens,
		}
		if ok {
			if price.PerCall > 0 && bucket.OKCalls > 0 || bucket.PromptKnownCalls > 0 || bucket.CachedKnownCalls > 0 || bucket.CompletionKnownCalls > 0 {
				hasKnownPricedUsage = true
			}
			cachedRate := price.InputPer1M
			if price.CachedInputPer1M != nil {
				cachedRate = *price.CachedInputPer1M
			}
			lowRate := math.Min(price.InputPer1M, cachedRate)
			highRate := math.Max(price.InputPer1M, cachedRate)

			// 原始用量保留整数，仅按本次查询内的高峰子集补差价。
			peak := summary.PeakByModel[model]
			weighted := func(total, high int64) float64 {
				if price.PeakMultiplier == 0 {
					return float64(total)
				}
				return float64(total-high) + float64(high)*price.PeakMultiplier
			}
			uncachedKnownCost := weighted(bucket.UncachedPromptTokens, peak.UncachedPromptTokens) / 1_000_000.0 * price.InputPer1M
			cachedKnownCost := weighted(bucket.CachedPromptTokens, peak.CachedPromptTokens) / 1_000_000.0 * cachedRate
			minUnknownCacheCost := weighted(bucket.CacheUnknownPromptTokens, peak.CacheUnknownPromptTokens) / 1_000_000.0 * lowRate
			maxUnknownCacheCost := weighted(bucket.CacheUnknownPromptTokens, peak.CacheUnknownPromptTokens) / 1_000_000.0 * highRate
			outputCost := weighted(bucket.CompletionTokens, peak.CompletionTokens) / 1_000_000.0 * price.OutputPer1M

			uncachedKnownCost += float64(bucket.OKCalls) * price.PerCall
			item.InputCost = roundCost(uncachedKnownCost + maxUnknownCacheCost)
			item.CachedInputCost = roundCost(cachedKnownCost)
			item.OutputCost = roundCost(outputCost)
			item.MinTotalCost = roundCost(uncachedKnownCost + minUnknownCacheCost + cachedKnownCost + outputCost)
			item.MaxTotalCost = roundCost(uncachedKnownCost + maxUnknownCacheCost + cachedKnownCost + outputCost)
			item.TotalCost = item.MaxTotalCost

			out.PricedCalls += bucket.Calls
			out.InputCost = roundCost(out.InputCost + item.InputCost)
			out.CachedInputCost = roundCost(out.CachedInputCost + item.CachedInputCost)
			out.OutputCost = roundCost(out.OutputCost + item.OutputCost)
			out.MinTotalCost = roundCost(out.MinTotalCost + item.MinTotalCost)
			out.MaxTotalCost = roundCost(out.MaxTotalCost + item.MaxTotalCost)
			out.TotalCost = roundCost(out.TotalCost + item.TotalCost)

			// 仅当缓存单价与普通输入单价存在差价且存在缺失缓存明细的输入 token 时，金额存在区间不确定性。
			if bucket.CacheUnknownPromptTokens > 0 && cachedRate != price.InputPer1M {
				out.CacheUnknownCalls += bucket.CacheUnknownPromptCalls
				out.CacheUnknownPromptTokens += bucket.CacheUnknownPromptTokens
			}
		} else {
			out.UnpricedCalls += bucket.Calls
			out.UnpricedModels = append(out.UnpricedModels, displayModel)
		}
		out.ByModel = append(out.ByModel, item)
	}

	switch {
	case out.PricedCalls == 0:
		out.Status = "unpriced"
		out.Note = "已记录模型均未配置本地报价，无法估算金额。"
	case !hasKnownPricedUsage:
		out.Status = "unknown_usage"
		out.Note = fmt.Sprintf("已有 %d 次调用，但供应商均未返回用量字段，暂无可估算用量。", summary.Total.Calls)
	case out.UnpricedCalls > 0 || out.UnknownUsageCalls > 0 || out.CacheUnknownCalls > 0:
		out.Status = "partial"
		parts := []string{}
		if out.CacheUnknownCalls > 0 && out.MaxTotalCost > out.MinTotalCost {
			parts = append(parts, fmt.Sprintf("部分估算（区间 %s %.4f ~ %.4f）", currency, out.MinTotalCost, out.MaxTotalCost))
		} else {
			parts = append(parts, "部分估算（仅包含已配报价且带用量字段的调用）")
		}
		if out.UnpricedCalls > 0 {
			parts = append(parts, fmt.Sprintf("%d 次调用缺少模型报价", out.UnpricedCalls))
		}
		if out.UnknownUsageCalls > 0 {
			parts = append(parts, fmt.Sprintf("%d 次调用缺少供应商用量字段", out.UnknownUsageCalls))
		}
		if out.CacheUnknownCalls > 0 {
			parts = append(parts, fmt.Sprintf("%d 次调用缺少缓存命中明细", out.CacheUnknownCalls))
		}
		out.Note = strings.Join(parts, "；") + "。"
	default:
		out.Status = "estimated"
		out.Note = "按本地配置单价与缓存口径估算，仅供参考，不代表供应商实际账单。"
	}
	return out
}

func roundCost(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return math.Round(v*1e6) / 1e6
}

// BeijingPeak 与持久化聚合统一使用北京时间，左闭右开。
func BeijingPeak(at time.Time) bool {
	local := at.UTC().Add(8 * time.Hour)
	h := local.Hour()
	return local.Weekday() != time.Saturday && local.Weekday() != time.Sunday && (h >= 9 && h < 12 || h >= 14 && h < 18)
}
