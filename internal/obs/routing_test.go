package obs

import (
	"math"
	"testing"
	"time"
)

func TestTierFromPurposeAndUsageCategory(t *testing.T) {
	cases := []struct {
		purpose  string
		wantTier string
		wantCat  string
		wantMet  string
	}{
		{"reply_fast", TierFast, "reply", "reply"},
		{"reply_degraded_fast", TierFast, "reply", "reply"},
		{"reply_strong", TierStrong, "reply", "reply"},
		{"tool_fast", TierFast, "tool_loop", "tool_loop"},
		{"tool_react_fast", TierFast, "tool_loop", "tool_loop"},
		{"tool_fallback_fast", TierFast, "tool_loop", "tool_loop"},
		{"tool_strong", TierStrong, "tool_loop", "tool_loop"},
		{"tool_react_strong", TierStrong, "tool_loop", "tool_loop"},
		{"tool_fallback_strong", TierStrong, "tool_loop", "tool_loop"},
		{"reply", "", "reply", "reply"},
		{"vision", "", "vision", "vision"},
		{"summary", "", "background", "summary"},
	}
	for _, tc := range cases {
		if got := TierFromPurpose(tc.purpose); got != tc.wantTier {
			t.Errorf("TierFromPurpose(%q) = %q, want %q", tc.purpose, got, tc.wantTier)
		}
		if got := UsageCategory(tc.purpose); got != tc.wantCat {
			t.Errorf("UsageCategory(%q) = %q, want %q", tc.purpose, got, tc.wantCat)
		}
		if got := MetricsPurpose(tc.purpose); got != tc.wantMet {
			t.Errorf("MetricsPurpose(%q) = %q, want %q", tc.purpose, got, tc.wantMet)
		}
	}
}

func TestSummarizeTierRoutingEmptySamplesNoPanic(t *testing.T) {
	var nilMetrics *Metrics
	rt := nilMetrics.RoutingSnapshot()
	tiers := SummarizeTierRouting(nil, NewUsageSummary(), PricingCatalog{Currency: "CNY"}, rt)
	for _, tier := range []string{TierFast, TierStrong} {
		st, ok := tiers[tier]
		if !ok {
			t.Fatalf("缺少档位 %s", tier)
		}
		if st.Turns != 0 || st.LatencyP50MS != 0 || st.LatencyP95MS != 0 || st.LatencySamples != 0 {
			t.Fatalf("空样本延迟/轮次应为 0：%+v", st)
		}
		if st.ToolTriggerRate != nil || st.ToolEffectiveHitRate != nil || st.PromptCacheHitRate != nil || st.AvgTurnTokenCost != nil {
			t.Fatalf("空样本比率与成本必须保持 nil 而不伪造 0：%+v", st)
		}
	}
}

func TestSummarizeTierRoutingPercentilesCacheHitCostAndDegraded(t *testing.T) {
	m := NewMetrics(64)
	// Fast 档：4 轮，延迟 100/200/300/1000ms，其中 1 轮触发工具 1 次有效命中
	for i, d := range []time.Duration{
		100 * time.Millisecond,
		200 * time.Millisecond,
		300 * time.Millisecond,
		1000 * time.Millisecond,
	} {
		m.RecordRoutingTurn(RoutingTurnOutcome{
			Tier:           TierFast,
			Latency:        d,
			ToolsTriggered: i == 0,
			ToolCalls:      map[bool]int{true: 1, false: 0}[i == 0],
			ToolEffective:  map[bool]int{true: 1, false: 0}[i == 0],
		})
	}
	// Strong 档：2 轮，1 轮触发工具 2 次（1 次有效、1 次空并触发无进展熔断），1 轮发生降级
	m.RecordRoutingTurn(RoutingTurnOutcome{
		Tier:           TierStrong,
		Latency:        800 * time.Millisecond,
		ToolsTriggered: true,
		ToolCalls:      2,
		ToolEffective:  1,
		NoProgressTrip: true,
	})
	m.RecordRoutingTurn(RoutingTurnOutcome{
		Tier:     TierStrong,
		Latency:  2400 * time.Millisecond,
		Degraded: true,
	})

	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	records := []LLMUsageRecord{
		// Fast：缓存已知，1000 prompt 中 600 cached
		{
			Model: "fast-model", Purpose: "reply_fast", OK: true,
			PromptTokens: IntPtr(1000), CachedPromptTokens: IntPtr(600), CompletionTokens: IntPtr(200),
			CreatedAt: now,
		},
		// Fast：混入一条缓存未知样本（CachedPromptTokens == nil），分母不得计入这 500 token
		{
			Model: "fast-model", Purpose: "reply_fast", OK: true,
			PromptTokens: IntPtr(500), CachedPromptTokens: nil, CompletionTokens: IntPtr(100),
			CreatedAt: now,
		},
		// Strong：全部缓存未知 → PromptCacheHitRate 必须为 nil，绝不伪造 0
		{
			Model: "strong-model", Purpose: "reply_strong", OK: true,
			PromptTokens: IntPtr(2000), CachedPromptTokens: nil, CompletionTokens: IntPtr(400),
			CreatedAt: now,
		},
	}

	cachedPrice := 0.5
	catalog := PricingCatalog{
		Currency: "CNY",
		Prices: []ModelPrice{
			{Model: "fast-model", InputPer1M: 2.0, CachedInputPer1M: &cachedPrice, OutputPer1M: 8.0},
			// 故意不给 strong-model 定价，验证未定价时 AvgTurnTokenCost 保持 nil
		},
	}

	tiers := SummarizeTierRouting(records, NewUsageSummary(), catalog, m.RoutingSnapshot())
	fast := tiers[TierFast]
	// 同一轮工具与回复共用 TraceID，进程轮次与账本窗口可不同。
	sample := []LLMUsageRecord{records[0], records[0]}
	sample[0].Purpose = "tool_fast"
	sample[0].TraceID, sample[1].TraceID = "turn-a", "turn-a"
	avg := SummarizeTierRouting(sample, NewUsageSummary(), catalog, m.RoutingSnapshot())[TierFast].AvgTurnTokenCost
	if avg == nil || *avg != 0.0054 {
		t.Fatalf("两次调用应按同一账本轮次计费，实际 %v", avg)
	}
	if fast.Turns != 4 || fast.LatencyP50MS != 200 || fast.LatencyP95MS != 300 {
		t.Fatalf("Fast 延迟分位数错误：%+v", fast)
	}
	if fast.ToolTriggerRate == nil || math.Abs(*fast.ToolTriggerRate-0.25) > 1e-4 {
		t.Fatalf("Fast 工具触发率应为 0.25：%+v", fast)
	}
	if fast.ToolEffectiveHitRate == nil || math.Abs(*fast.ToolEffectiveHitRate-1.0) > 1e-4 {
		t.Fatalf("Fast 工具有效命中率应为 1.0：%+v", fast)
	}
	if fast.CacheKnownPromptTokens != 1000 || fast.CacheUnknownCalls != 1 {
		t.Fatalf("Fast 缓存已知样本统计错误：%+v", fast)
	}
	if fast.PromptCacheHitRate == nil || math.Abs(*fast.PromptCacheHitRate-0.6) > 1e-4 {
		t.Fatalf("Fast Prompt Cache 命中率应仅基于已知样本 600/1000=0.6：%+v", fast)
	}
	if fast.AvgTurnTokenCost == nil || *fast.AvgTurnTokenCost <= 0 {
		t.Fatalf("Fast 已定价模型应算出单轮平均成本：%+v", fast)
	}

	strong := tiers[TierStrong]
	if strong.Turns != 2 || strong.NoProgressTrips != 1 || strong.DegradedCount != 1 {
		t.Fatalf("Strong 熔断/降级统计错误：%+v", strong)
	}
	if strong.ToolTriggerRate == nil || math.Abs(*strong.ToolTriggerRate-0.5) > 1e-4 {
		t.Fatalf("Strong 工具触发率应为 0.5：%+v", strong)
	}
	if strong.ToolEffectiveHitRate == nil || math.Abs(*strong.ToolEffectiveHitRate-0.5) > 1e-4 {
		t.Fatalf("Strong 工具有效命中率应为 0.5：%+v", strong)
	}
	if strong.PromptCacheHitRate != nil {
		t.Fatalf("Strong 全未知缓存样本不得伪造 0，实际 %v", *strong.PromptCacheHitRate)
	}
	if strong.AvgTurnTokenCost != nil || strong.CostStatus != "unpriced" {
		t.Fatalf("Strong 未定价模型成本必须为 nil 且状态为 unpriced：%+v", strong)
	}
}
