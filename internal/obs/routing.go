package obs

import (
	"math"
	"sort"
	"strings"
	"time"
)

const (
	// TierFast 快速档标识。
	TierFast = "fast"
	// TierStrong 强检索档标识。
	TierStrong = "strong"
)

// RoutingTurnOutcome 记录单轮路由的执行观测结果。
type RoutingTurnOutcome struct {
	Tier           string
	Latency        time.Duration
	ToolsTriggered bool
	ToolCalls      int
	ToolEffective  int
	NoProgressTrip bool
	Degraded       bool
}

// RoutingRuntimeStats 是进程内按 tier 累计的实时路由指标。
type RoutingRuntimeStats struct {
	Tier               string  `json:"tier"`
	Turns              int64   `json:"turns"`
	LatencyP50MS       float64 `json:"latency_p50_ms"`
	LatencyP95MS       float64 `json:"latency_p95_ms"`
	LatencySamples     int     `json:"latency_samples"`
	ToolTriggeredTurns int64   `json:"tool_triggered_turns"`
	ToolCalls          int64   `json:"tool_calls"`
	ToolEffectiveCalls int64   `json:"tool_effective_calls"`
	NoProgressTrips    int64   `json:"no_progress_trips"`
	DegradedCount      int64   `json:"degraded_count"`
}

// RoutingTierStats 是结合进程实时指标与持久化账本的按 tier 综合观测快照。
// 比率与成本字段使用指针以严格区分「未知/无样本（nil）」与「真实 0」。
type RoutingTierStats struct {
	Tier                   string   `json:"tier"`
	Turns                  int64    `json:"turns"`
	LatencyP50MS           float64  `json:"latency_p50_ms"`
	LatencyP95MS           float64  `json:"latency_p95_ms"`
	LatencySamples         int      `json:"latency_samples"`
	ToolTriggeredTurns     int64    `json:"tool_triggered_turns"`
	ToolTriggerRate        *float64 `json:"tool_trigger_rate"`
	ToolCalls              int64    `json:"tool_calls"`
	ToolEffectiveCalls     int64    `json:"tool_effective_calls"`
	ToolEffectiveHitRate   *float64 `json:"tool_effective_hit_rate"`
	NoProgressTrips        int64    `json:"no_progress_trips"`
	DegradedCount          int64    `json:"degraded_count"`
	LLMCalls               int64    `json:"llm_calls"`
	PromptTokens           int64    `json:"prompt_tokens"`
	CachedPromptTokens     int64    `json:"cached_prompt_tokens"`
	CacheKnownPromptTokens int64    `json:"cache_known_prompt_tokens"`
	CacheUnknownCalls      int64    `json:"cache_unknown_calls"`
	PromptCacheHitRate     *float64 `json:"prompt_cache_hit_rate"`
	AvgTurnTokenCost       *float64 `json:"avg_turn_token_cost"`
	CostCurrency           string   `json:"cost_currency,omitempty"`
	CostStatus             string   `json:"cost_status"`
}

type routingCounters struct {
	turns              int64
	latencies          []time.Duration
	toolTriggeredTurns int64
	toolCalls          int64
	toolEffectiveCalls int64
	noProgressTrips    int64
	degradedCount      int64
}

// NormalizeRoutingTier 规范化档位名称；仅认可 fast 与 strong。
func NormalizeRoutingTier(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case TierFast:
		return TierFast
	case TierStrong:
		return TierStrong
	default:
		return ""
	}
}

// TierFromPurpose 将账本 Purpose 映射到对应路由档位；非双档用途返回空字符串。
func TierFromPurpose(purpose string) string {
	switch strings.TrimSpace(purpose) {
	case "reply_fast", "reply_degraded_fast", "tool_fast", "tool_react_fast", "tool_fallback_fast":
		return TierFast
	case "reply_strong", "tool_strong", "tool_react_strong", "tool_fallback_strong":
		return TierStrong
	default:
		return ""
	}
}

// RecordRoutingTurn 记录一轮路由执行统计（延迟、工具触发/命中/熔断与降级）。
func (m *Metrics) RecordRoutingTurn(outcome RoutingTurnOutcome) {
	if m == nil {
		return
	}
	tier := NormalizeRoutingTier(outcome.Tier)
	if tier == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.routing == nil {
		m.routing = map[string]*routingCounters{}
	}
	c := m.routing[tier]
	if c == nil {
		c = &routingCounters{}
		m.routing[tier] = c
	}
	c.turns++
	if outcome.Latency >= 0 {
		c.latencies = append(c.latencies, outcome.Latency)
		if len(c.latencies) > m.maxSample {
			c.latencies = c.latencies[len(c.latencies)-m.maxSample:]
		}
	}
	if outcome.ToolsTriggered || outcome.ToolCalls > 0 {
		c.toolTriggeredTurns++
	}
	if outcome.ToolCalls > 0 {
		c.toolCalls += int64(outcome.ToolCalls)
	}
	if outcome.ToolEffective > 0 {
		effective := outcome.ToolEffective
		if outcome.ToolCalls > 0 && effective > outcome.ToolCalls {
			effective = outcome.ToolCalls
		}
		c.toolEffectiveCalls += int64(effective)
	}
	if outcome.NoProgressTrip {
		c.noProgressTrips++
	}
	if outcome.Degraded {
		c.degradedCount++
	}
}

// RoutingSnapshot 返回进程内 fast / strong 两档实时路由统计快照。
func (m *Metrics) RoutingSnapshot() map[string]RoutingRuntimeStats {
	if m == nil {
		return map[string]RoutingRuntimeStats{
			TierFast:   {Tier: TierFast},
			TierStrong: {Tier: TierStrong},
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.routingSnapshotLocked()
}

func (m *Metrics) routingSnapshotLocked() map[string]RoutingRuntimeStats {
	out := map[string]RoutingRuntimeStats{
		TierFast:   {Tier: TierFast},
		TierStrong: {Tier: TierStrong},
	}
	for _, tier := range []string{TierFast, TierStrong} {
		c := m.routing[tier]
		if c == nil {
			continue
		}
		p50, p95 := latencyPercentilesMS(c.latencies)
		out[tier] = RoutingRuntimeStats{
			Tier:               tier,
			Turns:              c.turns,
			LatencyP50MS:       p50,
			LatencyP95MS:       p95,
			LatencySamples:     len(c.latencies),
			ToolTriggeredTurns: c.toolTriggeredTurns,
			ToolCalls:          c.toolCalls,
			ToolEffectiveCalls: c.toolEffectiveCalls,
			NoProgressTrips:    c.noProgressTrips,
			DegradedCount:      c.degradedCount,
		}
	}
	return out
}

// SummarizeTierRouting 汇总 fast / strong 两档的延迟、工具命中、Prompt Cache 命中率与单轮平均成本。
// records 为持久化账本明细（优先用于按模型精确计费与缓存汇总）；若为空则自动回退到 summary.ByPurpose。
func SummarizeTierRouting(
	records []LLMUsageRecord,
	summary UsageSummary,
	catalog PricingCatalog,
	runtime map[string]RoutingRuntimeStats,
) map[string]RoutingTierStats {
	currency := strings.TrimSpace(catalog.Currency)
	if currency == "" {
		currency = "CNY"
	}

	// 按 tier 构建账本聚合桶。
	tierSummaries := map[string]UsageSummary{
		TierFast:   NewUsageSummary(),
		TierStrong: NewUsageSummary(),
	}
	tierDegradedFromLedger := map[string]int64{}
	traces := map[string]map[string]bool{TierFast: {}, TierStrong: {}}
	untraced := map[string]int64{}
	hasRecordsByTier := map[string]bool{}

	for _, raw := range records {
		rec := NormalizeUsageRecord(raw, raw.CreatedAt)
		tier := TierFromPurpose(rec.Purpose)
		if tier == "" {
			continue
		}
		hasRecordsByTier[tier] = true
		ts := tierSummaries[tier]
		ts.Total.AddRecord(rec)
		byPurpose := ts.ByPurpose[rec.Purpose]
		byPurpose.Key = rec.Purpose
		byPurpose.AddRecord(rec)
		ts.ByPurpose[rec.Purpose] = byPurpose
		byModel := ts.ByModel[rec.Model]
		byModel.Key = rec.Model
		byModel.AddRecord(rec)
		ts.ByModel[rec.Model] = byModel
		tierSummaries[tier] = ts

		if rec.Purpose == "reply_degraded_fast" {
			tierDegradedFromLedger[TierStrong]++
		}
		if rec.TraceID != "" {
			traces[tier][rec.TraceID] = true
		} else {
			untraced[tier]++
		}
	}

	// 若未传入明细记录，则从 summary.ByPurpose 合并已有按用途聚合（不伪造按模型拆分）。
	for purpose, bucket := range summary.ByPurpose {
		tier := TierFromPurpose(purpose)
		if tier == "" || hasRecordsByTier[tier] {
			continue
		}
		ts := tierSummaries[tier]
		mergeUsageBucket(&ts.Total, bucket)
		byPurpose := ts.ByPurpose[purpose]
		byPurpose.Key = purpose
		mergeUsageBucket(&byPurpose, bucket)
		ts.ByPurpose[purpose] = byPurpose
		tierSummaries[tier] = ts

		if purpose == "reply_degraded_fast" {
			tierDegradedFromLedger[TierStrong] += bucket.Calls
		}
	}

	out := make(map[string]RoutingTierStats, 2)
	for _, tier := range []string{TierFast, TierStrong} {
		rt := runtime[tier]
		ts := tierSummaries[tier]
		stats := RoutingTierStats{
			Tier:                   tier,
			Turns:                  rt.Turns,
			LatencyP50MS:           rt.LatencyP50MS,
			LatencyP95MS:           rt.LatencyP95MS,
			LatencySamples:         rt.LatencySamples,
			ToolTriggeredTurns:     rt.ToolTriggeredTurns,
			ToolCalls:              rt.ToolCalls,
			ToolEffectiveCalls:     rt.ToolEffectiveCalls,
			NoProgressTrips:        rt.NoProgressTrips,
			DegradedCount:          rt.DegradedCount,
			LLMCalls:               ts.Total.Calls,
			PromptTokens:           ts.Total.PromptTokens,
			CachedPromptTokens:     ts.Total.CachedPromptTokens,
			CacheKnownPromptTokens: ts.Total.CachedPromptTokens + ts.Total.UncachedPromptTokens,
			CacheUnknownCalls:      ts.Total.CacheUnknownPromptCalls,
			CostCurrency:           currency,
			CostStatus:             "no_usage",
		}
		if stats.DegradedCount == 0 && tierDegradedFromLedger[tier] > 0 {
			stats.DegradedCount = tierDegradedFromLedger[tier]
		}
		if stats.Turns > 0 {
			rate := roundRatio(float64(stats.ToolTriggeredTurns) / float64(stats.Turns))
			stats.ToolTriggerRate = &rate
		}
		if stats.ToolCalls > 0 {
			rate := roundRatio(float64(stats.ToolEffectiveCalls) / float64(stats.ToolCalls))
			stats.ToolEffectiveHitRate = &rate
		}
		// Prompt Cache 命中率仅在缓存已知样本上计算；无已知样本时保持 nil，绝不伪造 0。
		if stats.CacheKnownPromptTokens > 0 {
			rate := roundRatio(float64(stats.CachedPromptTokens) / float64(stats.CacheKnownPromptTokens))
			stats.PromptCacheHitRate = &rate
		}

		// 计算单轮平均 Token 成本。
		switch {
		case hasRecordsByTier[tier]:
			est := EstimateCost(ts, catalog)
			stats.CostStatus = est.Status
			if est.Status == "estimated" || est.Status == "partial" {
				// 只使用同一账本窗口的轮次，缺少追踪标识的记录按独立调用估算。
				denom := int64(len(traces[tier])) + untraced[tier]
				if denom > 0 {
					avg := roundCost(est.TotalCost / float64(denom))
					stats.AvgTurnTokenCost = &avg
				}
			}
		case stats.LLMCalls > 0 || len(catalog.Prices) == 0:
			stats.CostStatus = "unpriced"
		}

		out[tier] = stats
	}
	return out
}

func mergeUsageBucket(dst *UsageBucket, src UsageBucket) {
	dst.Calls += src.Calls
	dst.OKCalls += src.OKCalls
	dst.FailedCalls += src.FailedCalls
	dst.KnownUsageCalls += src.KnownUsageCalls
	dst.UnknownUsageCalls += src.UnknownUsageCalls
	dst.PromptKnownCalls += src.PromptKnownCalls
	dst.CachedKnownCalls += src.CachedKnownCalls
	dst.CompletionKnownCalls += src.CompletionKnownCalls
	dst.CacheUnknownPromptCalls += src.CacheUnknownPromptCalls
	dst.PromptTokens += src.PromptTokens
	dst.CachedPromptTokens += src.CachedPromptTokens
	dst.UncachedPromptTokens += src.UncachedPromptTokens
	dst.CacheUnknownPromptTokens += src.CacheUnknownPromptTokens
	dst.CompletionTokens += src.CompletionTokens
	dst.TotalTokens += src.TotalTokens
}

func latencyPercentilesMS(values []time.Duration) (p50, p95 float64) {
	if len(values) == 0 {
		return 0, 0
	}
	cp := append([]time.Duration(nil), values...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	p50 = roundMS(float64(percentile(cp, 0.50)) / float64(time.Millisecond))
	p95 = roundMS(float64(percentile(cp, 0.95)) / float64(time.Millisecond))
	return p50, p95
}

func roundMS(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return math.Round(v*100) / 100
}

func roundRatio(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 1 {
		v = 1
	}
	return math.Round(v*1e4) / 1e4
}
