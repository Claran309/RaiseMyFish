package obs

import (
	"context"
	"testing"
	"time"
)

func TestNormalizeUsageRecordAndCacheSanitization(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

	t.Run("normal_with_cache", func(t *testing.T) {
		rec := NormalizeUsageRecord(LLMUsageRecord{
			TraceID: "trace-1", ContextID: "ctx-1", Model: "deepseek-chat", Purpose: "reply",
			ProviderScope: "llm:api.example:112233445566",
			RequestID:     "chatcmpl-1", PromptTokens: IntPtr(100), CompletionTokens: IntPtr(20),
			CachedPromptTokens: IntPtr(60), LatencyMS: 120, OK: true,
		}, now)
		if !rec.UsageKnown || !rec.PromptKnown || !rec.CompletionKnown || !rec.CachedKnown {
			t.Fatalf("有效用量标志错误：%+v", rec)
		}
		if rec.DedupeKey != "req:llm:api.example:112233445566:chatcmpl-1" || rec.Category != "reply" {
			t.Fatalf("去重键或分类错误：%+v", rec)
		}
		if got := rec.UncachedPromptTokens(); got != 40 {
			t.Fatalf("未命中输入 token 应为 40，实际 %d", got)
		}
	})

	t.Run("missing_usage_not_zero", func(t *testing.T) {
		rec := NormalizeUsageRecord(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "chatcmpl-miss", OK: true,
		}, now)
		if rec.UsageKnown || rec.PromptKnown || rec.CompletionKnown || rec.CachedKnown {
			t.Fatalf("缺少 usage 字段不得标为 known：%+v", rec)
		}
	})

	t.Run("embedding_prompt_only_is_known", func(t *testing.T) {
		rec := NormalizeUsageRecord(LLMUsageRecord{
			Model: "text-embedding-3-small", Purpose: "embed_index",
			PromptTokens: IntPtr(50), OK: true,
		}, now)
		if !rec.UsageKnown || !rec.PromptKnown || rec.CompletionKnown {
			t.Fatalf("embedding 仅有 prompt_tokens 应视为完整已知：%+v", rec)
		}
		if rec.Category != "background" {
			t.Fatalf("embedding 应归类为 background：%+v", rec)
		}
	})

	t.Run("cached_exceeds_prompt_dropped", func(t *testing.T) {
		badNeg := -5
		rec := NormalizeUsageRecord(LLMUsageRecord{
			Model: "m", Purpose: "reply",
			PromptTokens: IntPtr(10), CompletionTokens: &badNeg,
			CachedPromptTokens: IntPtr(25), OK: true,
		}, now)
		if rec.CompletionTokens != nil || rec.CompletionKnown {
			t.Fatalf("负数 completion_tokens 应被清为未知：%+v", rec)
		}
		if rec.CachedPromptTokens != nil || rec.CachedKnown {
			t.Fatalf("超过 prompt_tokens 的 cached_tokens 应被清为未知：%+v", rec)
		}
		if rec.UsageKnown {
			t.Fatalf("缺少有效 completion_tokens 时 usage_known 必须为 false：%+v", rec)
		}
	})
}

func TestEstimateCostSeparatesCachedUncachedAndPartial(t *testing.T) {
	summary := NewUsageSummary()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	records := []LLMUsageRecord{
		NormalizeUsageRecord(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "r1",
			PromptTokens: IntPtr(1_000_000), CachedPromptTokens: IntPtr(400_000), CompletionTokens: IntPtr(500_000), OK: true,
		}, now),
		NormalizeUsageRecord(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "r2", OK: true, // 缺失 usage
		}, now),
	}
	for _, rec := range records {
		summary.Total.AddRecord(rec)
		b := summary.ByModel[rec.Model]
		b.Key = rec.Model
		b.AddRecord(rec)
		summary.ByModel[rec.Model] = b
	}

	unpriced := EstimateCost(summary, PricingCatalog{Currency: "CNY"})
	if unpriced.Status != "unpriced" || unpriced.TotalCost != 0 || len(unpriced.UnpricedModels) != 1 {
		t.Fatalf("未配报价时应为 unpriced：%+v", unpriced)
	}

	cachedPrice := 0.5
	partial := EstimateCost(summary, PricingCatalog{
		Currency: "CNY",
		Prices: []ModelPrice{{
			Model: "deepseek-chat", InputPer1M: 2.0, CachedInputPer1M: &cachedPrice, OutputPer1M: 8.0,
		}},
	})
	// 未命中 600k * 2.0/1M = 1.2；缓存命中 400k * 0.5/1M = 0.2；输出 500k * 8.0/1M = 4.0；合计 5.4
	if partial.Status != "partial" || partial.UnknownUsageCalls != 1 {
		t.Fatalf("存在缺失 usage 调用时应为 partial：%+v", partial)
	}
	if partial.InputCost != 1.2 || partial.CachedInputCost != 0.2 || partial.OutputCost != 4.0 || partial.TotalCost != 5.4 {
		t.Fatalf("缓存/未命中/输出分项估算不符：%+v", partial)
	}
}

type fakeUsageStore struct {
	seen map[string]bool
	rows []LLMUsageRecord
}

func (f *fakeUsageStore) RecordUsage(_ context.Context, rec LLMUsageRecord) (bool, error) {
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	if rec.DedupeKey != "" {
		if f.seen[rec.DedupeKey] {
			return false, nil
		}
		f.seen[rec.DedupeKey] = true
	}
	f.rows = append(f.rows, rec)
	return true, nil
}

func (f *fakeUsageStore) SummarizeUsage(context.Context, UsageQuery) (UsageSummary, error) {
	return NewUsageSummary(), nil
}

func (f *fakeUsageStore) ListUsage(context.Context, UsageQuery) ([]LLMUsageRecord, error) {
	return f.rows, nil
}

func TestUsageRecorderDeduplicatesMetricsOnRetry(t *testing.T) {
	store := &fakeUsageStore{}
	metrics := NewMetrics(16)
	recorder := &UsageRecorder{Store: store, Metrics: metrics}
	rec := LLMUsageRecord{
		Model: "m1", Purpose: "tool_react", RequestID: "dup-req-1",
		PromptTokens: IntPtr(100), CachedPromptTokens: IntPtr(30), CompletionTokens: IntPtr(20), OK: true,
	}
	inserted1, err := recorder.Record(context.Background(), rec)
	if err != nil || !inserted1 {
		t.Fatalf("首次写入应成功：%v %v", inserted1, err)
	}
	inserted2, err := recorder.Record(context.Background(), rec)
	if err != nil || inserted2 {
		t.Fatalf("相同 request_id 重放应去重：%v %v", inserted2, err)
	}
	snap := metrics.Snapshot()
	got := snap.LLMTokens["tool_loop"]
	if got.Calls != 1 || got.Prompt != 100 || got.CachedPrompt != 30 || got.Completion != 20 {
		t.Fatalf("去重命中不得重复累加进程指标：%+v", got)
	}
}

func TestEstimateCostMissingCacheDetailsUnknownAndExplicitZero(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cachedRate := 0.5
	catalog := PricingCatalog{
		Currency: "CNY",
		Prices: []ModelPrice{{
			Model: "deepseek-chat", InputPer1M: 2.0, CachedInputPer1M: &cachedRate, OutputPer1M: 8.0,
		}},
	}
	summarize := func(records ...LLMUsageRecord) UsageSummary {
		s := NewUsageSummary()
		for _, rec := range records {
			n := NormalizeUsageRecord(rec, now)
			s.Total.AddRecord(n)
			b := s.ByModel[n.Model]
			b.Key = n.Model
			b.AddRecord(n)
			s.ByModel[n.Model] = b
		}
		return s
	}

	t.Run("missing_cache_details_returns_partial_range", func(t *testing.T) {
		summary := summarize(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "no-cache-field",
			PromptTokens: IntPtr(1_000_000), CompletionTokens: IntPtr(0), OK: true,
		})
		if summary.Total.UncachedPromptTokens != 0 || summary.Total.CacheUnknownPromptTokens != 1_000_000 ||
			summary.Total.CachedKnownCalls != 0 {
			t.Fatalf("缺缓存明细不得归入明确未命中：%+v", summary.Total)
		}
		est := EstimateCost(summary, catalog)
		if est.Status != "partial" || est.MinTotalCost != 0.5 || est.MaxTotalCost != 2.0 ||
			est.CacheUnknownCalls != 1 || est.CacheUnknownPromptTokens != 1_000_000 {
			t.Fatalf("缺缓存明细应返回部分估算区间 [0.5, 2.0]：%+v", est)
		}
	})

	t.Run("explicit_zero_cached_tokens_returns_complete_estimate", func(t *testing.T) {
		summary := summarize(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "zero-cache-field",
			PromptTokens: IntPtr(1_000_000), CachedPromptTokens: IntPtr(0), CompletionTokens: IntPtr(0), OK: true,
		})
		if summary.Total.UncachedPromptTokens != 1_000_000 || summary.Total.CacheUnknownPromptTokens != 0 ||
			summary.Total.CachedKnownCalls != 1 {
			t.Fatalf("明确缓存为 0 应归入明确未命中：%+v", summary.Total)
		}
		est := EstimateCost(summary, catalog)
		if est.Status != "estimated" || est.MinTotalCost != 2.0 || est.MaxTotalCost != 2.0 || est.TotalCost != 2.0 ||
			est.CacheUnknownCalls != 0 {
			t.Fatalf("明确缓存为 0 应返回完整估算 2.0：%+v", est)
		}
	})

	t.Run("all_missing_usage_returns_unknown_usage", func(t *testing.T) {
		summary := summarize(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "omit-usage", OK: true,
		})
		if summary.Total.PromptKnownCalls != 0 || summary.Total.CachedKnownCalls != 0 || summary.Total.CompletionKnownCalls != 0 {
			t.Fatalf("全缺失用量单项已知数必须为 0：%+v", summary.Total)
		}
		est := EstimateCost(summary, catalog)
		if est.Status != "unknown_usage" || est.TotalCost != 0 {
			t.Fatalf("全缺失用量时估算应为 unknown_usage：%+v", est)
		}
	})

	t.Run("cached_only_positive_returns_partial_with_known_cache_cost", func(t *testing.T) {
		summary := summarize(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "cached-only-pos",
			CachedPromptTokens: IntPtr(1_000_000), OK: true,
		})
		if summary.Total.PromptKnownCalls != 0 || summary.Total.CachedKnownCalls != 1 ||
			summary.Total.CompletionKnownCalls != 0 || summary.Total.UnknownUsageCalls != 1 {
			t.Fatalf("仅返回缓存用量时计数异常：%+v", summary.Total)
		}
		est := EstimateCost(summary, catalog)
		if est.Status != "partial" || est.CachedInputCost != 0.5 || est.TotalCost != 0.5 ||
			est.MinTotalCost != 0.5 || est.MaxTotalCost != 0.5 || est.UnknownUsageCalls != 1 {
			t.Fatalf("仅返回正数缓存用量时应为 partial 且保留 0.5 估算：%+v", est)
		}
	})

	t.Run("cached_only_explicit_zero_returns_partial_zero", func(t *testing.T) {
		summary := summarize(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "cached-only-zero",
			CachedPromptTokens: IntPtr(0), OK: true,
		})
		if summary.Total.PromptKnownCalls != 0 || summary.Total.CachedKnownCalls != 1 ||
			summary.Total.CompletionKnownCalls != 0 || summary.Total.UnknownUsageCalls != 1 {
			t.Fatalf("仅返回缓存 0 时计数异常：%+v", summary.Total)
		}
		est := EstimateCost(summary, catalog)
		if est.Status != "partial" || est.CachedInputCost != 0 || est.TotalCost != 0 ||
			est.UnknownUsageCalls != 1 {
			t.Fatalf("仅返回缓存 0（总输入/输出缺失）时应为 partial 0：%+v", est)
		}
	})

	t.Run("explicit_zero_tokens_returns_estimated_zero", func(t *testing.T) {
		summary := summarize(LLMUsageRecord{
			Model: "deepseek-chat", Purpose: "reply", RequestID: "explicit-zero",
			PromptTokens: IntPtr(0), CachedPromptTokens: IntPtr(0), CompletionTokens: IntPtr(0), OK: true,
		})
		if summary.Total.PromptKnownCalls != 1 || summary.Total.CachedKnownCalls != 1 || summary.Total.CompletionKnownCalls != 1 {
			t.Fatalf("明确返回 0 时单项已知数应为 1：%+v", summary.Total)
		}
		est := EstimateCost(summary, catalog)
		if est.Status != "estimated" || est.TotalCost != 0 || est.MinTotalCost != 0 || est.MaxTotalCost != 0 {
			t.Fatalf("明确返回 0 时估算应为 estimated 0：%+v", est)
		}
	})
}

func TestProviderScopeDeduplicationAcrossProviders(t *testing.T) {
	store := &fakeUsageStore{}
	metrics := NewMetrics(16)
	recorder := &UsageRecorder{Store: store, Metrics: metrics}
	chatScope := ProviderScopeFromEndpoint("llm", "http://127.0.0.1:18081/v1/chat/completions")
	visionScope := ProviderScopeFromEndpoint("vision", "http://127.0.0.1:18082/v1/chat/completions")

	chatRec := LLMUsageRecord{
		Model: "chat-m", Purpose: "reply", ProviderScope: chatScope, RequestID: "same-id-1",
		PromptTokens: IntPtr(100), CachedPromptTokens: IntPtr(0), CompletionTokens: IntPtr(10), OK: true,
	}
	visionRec := LLMUsageRecord{
		Model: "vision-m", Purpose: "vision", ProviderScope: visionScope, RequestID: "same-id-1",
		PromptTokens: IntPtr(200), CachedPromptTokens: IntPtr(0), CompletionTokens: IntPtr(20), OK: true,
	}
	if ok, err := recorder.Record(context.Background(), chatRec); err != nil || !ok {
		t.Fatalf("聊天写入失败：%v %v", ok, err)
	}
	if ok, err := recorder.Record(context.Background(), chatRec); err != nil || ok {
		t.Fatalf("同一供应商重放必须去重：%v %v", ok, err)
	}
	if ok, err := recorder.Record(context.Background(), visionRec); err != nil || !ok {
		t.Fatalf("不同供应商复用相同 request_id 不得误去重：%v %v", ok, err)
	}
	if len(store.rows) != 2 {
		t.Fatalf("不同供应商的相同 ID 应各自落库，实际 %d 条", len(store.rows))
	}
}
