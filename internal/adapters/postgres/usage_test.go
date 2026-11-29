package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"RaiseMyFish/internal/obs"
)

func TestPostgresUsageLedgerDedupeCacheMissingAndRestartQuery(t *testing.T) {
	ctx := context.Background()
	store := integrationStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := fmt.Sprint(now.UnixNano())
	modelChat := "pg-chat-" + suffix
	modelVision := "pg-vision-" + suffix
	modelEmbed := "pg-embed-" + suffix
	chatScope := obs.ProviderScopeFromEndpoint("llm", "http://127.0.0.1:19001/v1/chat/completions")
	visionScope := obs.ProviderScopeFromEndpoint("vision", "http://127.0.0.1:19002/v1/chat/completions")
	embedScope := obs.ProviderScopeFromEndpoint("embedding", "http://127.0.0.1:19003/v1/embeddings")

	// 1. 带缓存命中的正常调用 + 同供应商重试去重 + 不同供应商复用同一 request_id 不误去重
	sharedReqID := "pg-req-shared-" + suffix
	first := obs.LLMUsageRecord{
		TraceID: "trace-" + suffix, ContextID: "ctx-" + suffix, Model: modelChat, Purpose: "reply",
		ProviderScope: chatScope, RequestID: sharedReqID,
		PromptTokens: obs.IntPtr(120), CachedPromptTokens: obs.IntPtr(40),
		CompletionTokens: obs.IntPtr(30), LatencyMS: 85, OK: true, CreatedAt: now,
	}
	inserted, err := store.Usage.RecordUsage(ctx, first)
	if err != nil || !inserted {
		t.Fatalf("首次写入 llm_usage 失败：inserted=%v err=%v", inserted, err)
	}
	dupInserted, err := store.Usage.RecordUsage(ctx, first)
	if err != nil || dupInserted {
		t.Fatalf("同一供应商重复 request_id 必须去重：inserted=%v err=%v", dupInserted, err)
	}
	// 视觉供应商使用完全相同的 RequestID，且不返回缓存字段（检验缺失缓存明细单独统计）
	visionSameID := obs.LLMUsageRecord{
		TraceID: "trace-v-" + suffix, Model: modelVision, Purpose: "vision",
		ProviderScope: visionScope, RequestID: sharedReqID,
		PromptTokens: obs.IntPtr(500), CompletionTokens: obs.IntPtr(10),
		LatencyMS: 95, OK: true, CreatedAt: now.Add(500 * time.Millisecond),
	}
	if ok, err := store.Usage.RecordUsage(ctx, visionSameID); err != nil || !ok {
		t.Fatalf("不同供应商复用相同 request_id 不得误去重：ok=%v err=%v", ok, err)
	}

	// 2. 缺少用量字段（未知，不是 0）
	missing := obs.LLMUsageRecord{
		TraceID: "trace-" + suffix, Model: modelChat, Purpose: "reply_reflection",
		ProviderScope: chatScope, RequestID: "pg-req-miss-" + suffix, LatencyMS: 45, OK: true, CreatedAt: now.Add(time.Second),
	}
	if ok, err := store.Usage.RecordUsage(ctx, missing); err != nil || !ok {
		t.Fatalf("写入缺失 usage 记录失败：ok=%v err=%v", ok, err)
	}

	// 3. 后台 embedding（无 completion_tokens，仍应视作 usage_known=true）
	embed := obs.LLMUsageRecord{
		TraceID: "mem-" + suffix, Model: modelEmbed, Purpose: "embed_index",
		ProviderScope: embedScope, RequestID: "pg-req-emb-" + suffix, PromptTokens: obs.IntPtr(60), CachedPromptTokens: obs.IntPtr(20),
		LatencyMS: 20, OK: true, CreatedAt: now.Add(2 * time.Second),
	}
	if ok, err := store.Usage.RecordUsage(ctx, embed); err != nil || !ok {
		t.Fatalf("写入 embedding 用量失败：ok=%v err=%v", ok, err)
	}

	// 4. 失败调用（无 request_id 时允许写入多条失败重试）
	failRec := obs.LLMUsageRecord{
		TraceID: "trace-" + suffix, Model: modelChat, Purpose: "reply", ProviderScope: chatScope,
		LatencyMS: 1000, OK: false, ErrorCode: "timeout", CreatedAt: now.Add(3 * time.Second),
	}
	if ok, err := store.Usage.RecordUsage(ctx, failRec); err != nil || !ok {
		t.Fatalf("首次超时失败记录写入失败：ok=%v err=%v", ok, err)
	}
	if ok, err := store.Usage.RecordUsage(ctx, failRec); err != nil || !ok {
		t.Fatalf("第二次无 request_id 的独立超时失败不应误去重：ok=%v err=%v", ok, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// 5. 关闭连接池后重新连接（模拟进程重启后查询）
	reopened := integrationStore(t)
	defer reopened.Close()

	chatSummary, err := reopened.Usage.SummarizeUsage(ctx, obs.UsageQuery{Model: modelChat})
	if err != nil {
		t.Fatal(err)
	}
	if chatSummary.Total.Calls != 4 || chatSummary.Total.OKCalls != 2 || chatSummary.Total.FailedCalls != 2 ||
		chatSummary.Total.KnownUsageCalls != 1 || chatSummary.Total.UnknownUsageCalls != 3 ||
		chatSummary.Total.PromptKnownCalls != 1 || chatSummary.Total.CachedKnownCalls != 1 ||
		chatSummary.Total.CompletionKnownCalls != 1 || chatSummary.Total.CacheUnknownPromptCalls != 0 ||
		chatSummary.Total.PromptTokens != 120 || chatSummary.Total.CachedPromptTokens != 40 ||
		chatSummary.Total.UncachedPromptTokens != 80 || chatSummary.Total.CacheUnknownPromptTokens != 0 ||
		chatSummary.Total.CompletionTokens != 30 {
		t.Fatalf("重启后 chat 模型聚合不符：%+v", chatSummary.Total)
	}

	visionSummary, err := reopened.Usage.SummarizeUsage(ctx, obs.UsageQuery{Model: modelVision})
	if err != nil {
		t.Fatal(err)
	}
	if visionSummary.Total.Calls != 1 || visionSummary.Total.PromptKnownCalls != 1 ||
		visionSummary.Total.CachedKnownCalls != 0 || visionSummary.Total.CacheUnknownPromptCalls != 1 ||
		visionSummary.Total.UncachedPromptTokens != 0 || visionSummary.Total.CacheUnknownPromptTokens != 500 ||
		visionSummary.Total.CompletionTokens != 10 {
		t.Fatalf("重启后视觉复用 ID 与缺缓存明细聚合不符：%+v", visionSummary.Total)
	}

	embedSummary, err := reopened.Usage.SummarizeUsage(ctx, obs.UsageQuery{Model: modelEmbed})
	if err != nil {
		t.Fatal(err)
	}
	if embedSummary.Total.Calls != 1 || embedSummary.Total.KnownUsageCalls != 1 ||
		embedSummary.Total.PromptTokens != 60 || embedSummary.Total.CachedPromptTokens != 20 ||
		embedSummary.Total.UncachedPromptTokens != 40 || embedSummary.Total.CompletionTokens != 0 {
		t.Fatalf("重启后 embedding 模型聚合不符：%+v", embedSummary.Total)
	}

	rows, err := reopened.Usage.ListUsage(ctx, obs.UsageQuery{Model: modelChat, Limit: 10})
	if err != nil || len(rows) != 4 {
		t.Fatalf("重启后明细查询不符：len=%d err=%v", len(rows), err)
	}
	foundMissing := false
	for _, row := range rows {
		if row.RequestID == "pg-req-miss-"+suffix {
			foundMissing = true
			if row.PromptTokens != nil || row.CompletionTokens != nil || row.UsageKnown {
				t.Fatalf("缺失 usage 重读后必须仍为 nil/unknown：%+v", row)
			}
		}
	}
	if !foundMissing {
		t.Fatal("未找到缺失 usage 记录")
	}
}
