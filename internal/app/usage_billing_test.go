package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	embeddingadapter "RaiseMyFish/internal/adapters/embedding"
	"RaiseMyFish/internal/adapters/llm"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	coreembedding "RaiseMyFish/internal/embedding"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/watch"
	webv2 "RaiseMyFish/internal/web"
)

// TestUsageAndBillingEndToEndWithMockProvider 使用模拟供应商分别在内存与隔离 PostgreSQL 上验证：
// 回复、工具循环（多步）、视觉、后台任务（摘要/反思/Embedding）、重试去重、缺失 usage、缓存命中、
// 重启后查询，以及面板区分「已记录用量」「估算金额」「供应商实际账单（未接入）」。
func TestUsageAndBillingEndToEndWithMockProvider(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			if backend == "postgres" && os.Getenv("FISH_REFACTOR_DSN") == "" {
				t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 用量与计费端到端测试")
			}
			runUsageAndBillingScenario(t, backend)
		})
	}
}

func runUsageAndBillingScenario(t *testing.T, backend string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := fmt.Sprint(now.UnixNano())

	chatModel := "mock-chat-" + suffix
	visionModel := "mock-vision-" + suffix
	embedModel := "mock-embed-" + suffix
	sharedSuccessID := "shared-provider-req-" + suffix

	var mu sync.Mutex
	toolStep := 0
	replyCalls := 0
	mockChat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		var joined strings.Builder
		for _, m := range req.Messages {
			joined.WriteString(m.Content)
			joined.WriteByte('\n')
		}
		allText := joined.String()
		// Fast 直答也有固定工具目录，只有完整目录才演练多步记忆检索。
		hasMemorySearch := false
		for _, tool := range req.Tools {
			if tool.Function.Name == "memory_search" {
				hasMemorySearch = true
			}
		}
		w.Header().Set("Content-Type", "application/json")

		mu.Lock()
		defer mu.Unlock()
		switch {
		case hasMemorySearch:
			toolStep++
			if toolStep == 1 {
				_, _ = fmt.Fprintf(w, `{"id":"tool-step-1-%s","model":%q,"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"call-1","type":"function","function":{"name":"memory_search","arguments":"{\"query\":\"猫\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":200,"completion_tokens":30,"prompt_tokens_details":{"cached_tokens":50}}}`, suffix, chatModel)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":"tool-step-2-%s","model":%q,"choices":[{"message":{"role":"assistant","content":"记得你喜欢猫。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":260,"completion_tokens":35,"prompt_tokens_details":{"cached_tokens":100}}}`, suffix, chatModel)
		case strings.Contains(allText, "即将发送的回复草稿"):
			// 回复反思故意不返回 usage 字段，验证缺失用量字段不被伪造成 0。
			_, _ = fmt.Fprintf(w, `{"id":"reply-reflect-%s","model":%q,"choices":[{"message":{"role":"assistant","content":"记得你喜欢猫。"},"finish_reason":"stop"}]}`, suffix, chatModel)
		case strings.Contains(allText, "第一人称日摘要"):
			_, _ = fmt.Fprintf(w, `{"id":"bg-summary-%s","model":%q,"choices":[{"message":{"role":"assistant","content":"今天和大家聊了猫。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":150,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":30}}}`, suffix, chatModel)
		case strings.Contains(allText, "第一人称自我反思"):
			_, _ = fmt.Fprintf(w, `{"id":"bg-reflect-%s","model":%q,"choices":[{"message":{"role":"assistant","content":"我确认自己今天在线陪伴大家。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":180,"completion_tokens":40,"prompt_tokens_details":{"cached_tokens":60}}}`, suffix, chatModel)
		default:
			replyCalls++
			if replyCalls == 1 {
				// 首次直接回复模拟 HTTP 500 且错误体携带已知用量（42 输入、0 输出、0 缓存），验证保留用量且触发重试。
				w.Header().Set("X-Request-Id", "reply-fail-"+suffix)
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprintf(w, `{"error":{"type":"server_error"},"usage":{"prompt_tokens":42,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":0}}}`)
				return
			}
			// 与视觉模拟服务故意返回同一个 request_id，验证跨供应商不误去重、同供应商重放仍去重。
			_, _ = fmt.Fprintf(w, `{"id":%q,"model":%q,"choices":[{"message":{"role":"assistant","content":"你好呀，我在。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":25,"prompt_tokens_details":{"cached_tokens":40}}}`, sharedSuccessID, chatModel)
		}
	}))
	defer mockChat.Close()

	mockVision := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%q,"model":%q,"choices":[{"message":{"content":"画面里有一只橘猫"}}],"usage":{"prompt_tokens":300,"completion_tokens":45,"prompt_cache_hit_tokens":80}}`, sharedSuccessID, visionModel)
	}))
	defer mockVision.Close()

	embedCalls := 0
	mockEmbed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		embedCalls++
		callNo := embedCalls
		mu.Unlock()
		vec := make([]float64, 1024)
		vec[0] = 0.25
		rawVec, _ := json.Marshal(vec)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"embed-%d-%s","model":%q,"data":[{"embedding":%s}],"usage":{"prompt_tokens":64,"prompt_tokens_details":{"cached_tokens":16}}}`, callNo, suffix, embedModel, rawVec)
	}))
	defer mockEmbed.Close()

	cachedChatPrice := 0.5
	cachedVisionPrice := 1.0
	cachedEmbedPrice := 0.1
	billingCfg := configv2.Billing{
		Currency: "CNY",
		Prices: []configv2.ModelPrice{
			{Model: chatModel, InputPer1M: 2.0, CachedInputPer1M: &cachedChatPrice, OutputPer1M: 8.0},
			{Model: visionModel, InputPer1M: 4.0, CachedInputPer1M: &cachedVisionPrice, OutputPer1M: 12.0},
			{Model: embedModel, InputPer1M: 0.5, CachedInputPer1M: &cachedEmbedPrice, OutputPer1M: 0},
		},
	}

	var a *App
	var cfg configv2.Config
	var err error
	if backend == "postgres" {
		cfg = postgresTestConfig(t)
		cfg.Identity.SelfID = "fish-usage-" + suffix
		cfg.Action.AutoApproveLive = true
		cfg.Action.AutoApproveDM = true
		cfg.Watch.Enabled = false
		cfg.Web.Enabled = true
		cfg.Web.Addr = "127.0.0.1:0"
		cfg.LLM.Enabled = true
		cfg.LLM.BaseURL = mockChat.URL + "/v1"
		cfg.LLM.Model = chatModel
		cfg.LLM.APIKeyEnv = "FISH_USAGE_TEST_LLM_KEY"
		cfg.Memory.EmbeddingEnabled = true
		cfg.Memory.EmbeddingBaseURL = mockEmbed.URL + "/v1"
		cfg.Memory.EmbeddingModel = embedModel
		cfg.Memory.EmbeddingAPIKeyEnv = "FISH_USAGE_TEST_EMBED_KEY"
		cfg.Billing = billingCfg
		t.Setenv(cfg.LLM.APIKeyEnv, "synthetic")
		t.Setenv(cfg.Memory.EmbeddingAPIKeyEnv, "synthetic")
		a, err = New(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		client, clientErr := llm.NewOpenAI(llm.OpenAIOptions{
			BaseURL: mockChat.URL + "/v1", APIKey: "synthetic", Model: chatModel, Timeout: 5 * time.Second,
		})
		if clientErr != nil {
			t.Fatal(clientErr)
		}
		memBackend := newTestBackend(now)
		metrics := obs.NewMetrics(1024)
		usageRecorder := &obs.UsageRecorder{Store: memBackend.Usage, Metrics: metrics, Now: func() time.Time { return now }}
		embedder, embErr := embeddingadapter.New(coreembedding.Options{
			URL: mockEmbed.URL + "/v1/embeddings", Model: embedModel, APIKey: "synthetic",
			Dimension: 1024, BatchSize: 8, Timeout: 5 * time.Second,
			OnUsage: embeddingUsageSink(usageRecorder, embedModel),
		})
		if embErr != nil {
			t.Fatal(embErr)
		}
		a, err = NewDemo(ctx, DemoOptions{
			SelfID: "fish-usage-" + suffix, SelfName: "鱼", Now: func() time.Time { return now },
			Backend: memBackend, Metrics: metrics, Reasoner: client, Embedder: embedder, LLMEnabled: true,
			AutoApproveDM: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		a.Config.LLM.Model = chatModel
		a.Config.Billing = billingCfg
		a.Web, err = webv2.New(webv2.Deps{
			Addr: "127.0.0.1:0", Token: "secret", Operator: a.Operator, Events: a.Stores.Events,
			Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts, Actions: a.Stores.Actions,
			Attention: a.Stores.Attention, Approvals: a.Stores.Operator, Audit: a.Stores.Audit,
			Usage: a.Stores.Usage, Billing: pricingCatalogFromConfig(billingCfg),
			Metrics: a.Metrics, Now: a.Now,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	closedFirst := false
	defer func() {
		if !closedFirst {
			_ = a.Close(ctx)
		}
	}()

	// 1. 直接回复（首轮 HTTP 500 失败 + 重试后成功）
	liveThread := "live:usage-" + suffix
	ingest(t, ctx, a, event.Event{
		ID: "live-u1-" + suffix, ThreadID: liveThread, Channel: event.ChannelLive,
		ActorID: "u-live", ActorName: "甲", AddresseeID: a.Config.Identity.SelfID,
		Kind: event.KindMessage, Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, liveThread); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// 手动推进重试到期并再次 Evaluate 触发第 2 次真实请求
	dueRetries, err := a.Stores.Attention.DueRetries(ctx, now.Add(time.Hour), 10)
	if err != nil || len(dueRetries) == 0 {
		t.Fatalf("首次回复 500 后应进入重试队列：%v %+v", err, dueRetries)
	}
	sc, err := a.Room.Snapshot(ctx, liveThread)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Workers.Submit(ctx, dueRetries[0], sc); err != nil {
		t.Fatal(err)
	}
	if err := a.Workers.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	// 2. 私信多步工具循环 + 回复反思（反思缺 usage 字段）
	dmThread := "dm:usage-" + suffix
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "dm-u1-" + suffix, ThreadID: dmThread, Channel: event.ChannelDM,
		ActorID: "u-dm", ActorName: "乙", AddresseeID: a.Config.Identity.SelfID,
		Kind: event.KindMessage, Text: "你还记得我喜欢什么吗？",
		Scope: event.ScopeUserPrivate, Salience: 1, OccurredAt: now.Add(time.Second),
	}, a.Config.Identity.SelfID, "u-dm", "dm-u1-"+suffix))
	if err := a.Room.Wait(ctx, dmThread); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}

	// 3. 视觉调用（带 DeepSeek 风格 prompt_cache_hit_tokens）
	frame := filepath.Join(t.TempDir(), "frame.jpg")
	if err := os.WriteFile(frame, []byte("jpeg"), 0600); err != nil {
		t.Fatal(err)
	}
	describer, err := watch.NewOpenAIDescriber(mockVision.URL+"/v1", "synthetic", visionModel,
		mockVision.Client(), 5*time.Second, visionUsageSink(a.Usage, visionModel))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := describer.Describe(ctx, []string{frame}, watch.DefaultPrompt); err != nil {
		t.Fatal(err)
	}

	// 4. 后台任务：日摘要 + 自我反思 + Embedding 回填
	if err := a.handleSummaryJob(ctx, jobsJob()); err != nil {
		t.Fatal(err)
	}
	// 写入一条归属本测试专属 SelfID 的已确认公开发言，使反思自述绑定本测试主体，
	// 避免多轮同库回归时与其他测试的共享反思冷却期互相影响。
	if _, err := a.Stores.Events.Append(ctx, event.Event{
		ID: "usage-public-sent-" + suffix, DedupeKey: "usage-public-sent-" + suffix,
		Source: "action_ledger", Channel: event.ChannelLive, ThreadID: liveThread,
		ActorID: a.Config.Identity.SelfID, ActorName: a.Config.Identity.SelfName,
		Kind: event.KindActionSent, Text: "本轮公开发言用于反思归属。", Scope: event.ScopePublic,
		OccurredAt: now.Add(2 * time.Second), ReceivedAt: now.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.handleReflectionJob(ctx, jobsJob()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Stores.Memory.Upsert(ctx, memory.Item{
		ID: "mem-usage-" + suffix, Kind: memory.KindFact, Scope: event.ScopeRoom,
		OwnerID: "u-live", ThreadID: liveThread, Content: "甲喜欢橘猫",
		ContentHash: "hash-" + suffix, Authority: memory.AuthorityFact,
		Importance: 0.8, Confidence: 0.9, Strength: 1, ValidFrom: now, Status: memory.StatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.enqueuePendingEmbeddings(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Jobs.Step(ctx, 10); err != nil {
		t.Fatal(err)
	}

	// 5. 重试去重：同一聊天供应商重复提交相同 request_id 不得双计
	insertedDup, err := a.Usage.Record(ctx, obs.LLMUsageRecord{
		Model: chatModel, Purpose: "reply",
		ProviderScope: reasonerProviderScope(a.Reasoner, mockChat.URL+"/v1"),
		RequestID:     sharedSuccessID,
		PromptTokens:  obs.IntPtr(120), CachedPromptTokens: obs.IntPtr(40), CompletionTokens: obs.IntPtr(25), OK: true,
	})
	if err != nil || insertedDup {
		t.Fatalf("同一供应商重复提交相同 request_id 必须去重：inserted=%v err=%v", insertedDup, err)
	}

	// 6. 重启后查询验证（PostgreSQL 关闭原实例并用同一 DSN 启动新实例）
	verifyApp := a
	if backend == "postgres" {
		if err := a.Close(ctx); err != nil {
			t.Fatal(err)
		}
		closedFirst = true
		restarted, err := New(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer restarted.Close(ctx)
		verifyApp = restarted
	}

	// 验证四类调用全部入账（分别查三个本次测试专属模型避免受同库历史夹具干扰）
	chatSum, err := verifyApp.Stores.Usage.SummarizeUsage(ctx, obs.UsageQuery{Model: chatModel})
	if err != nil {
		t.Fatal(err)
	}
	// chatModel 共有：
	// - reply 失败 1 次（HTTP 500 错误体带 42/0/0）+ reply 成功 1 次（120/40/25）
	// - tool_loop 2 步（200/50/30 + 260/100/35）
	// - reply_reflection 1 次（缺失 usage）
	// - summary 1 次（150/30/20）+ self_reflection 1 次（180/60/40）
	// 总计 7 次调用，已知 6 次，未知 1 次；prompt=952, cached=280, uncached=672, completion=150
	if chatSum.Total.Calls != 7 || chatSum.Total.OKCalls != 6 || chatSum.Total.FailedCalls != 1 ||
		chatSum.Total.KnownUsageCalls != 6 || chatSum.Total.UnknownUsageCalls != 1 ||
		chatSum.Total.PromptTokens != 952 || chatSum.Total.CachedPromptTokens != 280 ||
		chatSum.Total.UncachedPromptTokens != 672 || chatSum.Total.CompletionTokens != 150 {
		t.Fatalf("[%s] chat 模型持久化汇总不符：%+v", backend, chatSum.Total)
	}
	if chatSum.ByCategory["reply"].Calls != 3 || chatSum.ByCategory["tool_loop"].Calls != 2 ||
		chatSum.ByCategory["background"].Calls != 2 {
		t.Fatalf("[%s] chat 分类拆解不符：%+v", backend, chatSum.ByCategory)
	}

	visionSum, err := verifyApp.Stores.Usage.SummarizeUsage(ctx, obs.UsageQuery{Model: visionModel})
	if err != nil {
		t.Fatal(err)
	}
	if visionSum.Total.Calls != 1 || visionSum.Total.PromptTokens != 300 ||
		visionSum.Total.CachedPromptTokens != 80 || visionSum.Total.UncachedPromptTokens != 220 ||
		visionSum.Total.CompletionTokens != 45 || visionSum.ByCategory["vision"].Calls != 1 {
		t.Fatalf("[%s] vision 持久化汇总不符：%+v", backend, visionSum)
	}

	embedSum, err := verifyApp.Stores.Usage.SummarizeUsage(ctx, obs.UsageQuery{Model: embedModel})
	if err != nil {
		t.Fatal(err)
	}
	embedIndex := embedSum.ByPurpose["embed_index"]
	embedQuery := embedSum.ByPurpose["embed_query"]
	if embedIndex.Calls < 1 || embedQuery.Calls < 1 ||
		embedSum.Total.Calls != embedIndex.Calls+embedQuery.Calls ||
		embedSum.Total.KnownUsageCalls != embedSum.Total.Calls ||
		embedSum.Total.PromptTokens != embedSum.Total.Calls*64 ||
		embedSum.Total.CachedPromptTokens != embedSum.Total.Calls*16 ||
		embedSum.Total.UncachedPromptTokens != embedSum.Total.Calls*48 {
		t.Fatalf("[%s] embedding 持久化汇总不符：%+v", backend, embedSum)
	}

	// 7. 验证面板与 API 区分「已记录用量」「估算金额」「供应商实际账单（未接入）」
	handler := verifyApp.Web.Handler()
	reqUsage := httptest.NewRequest(http.MethodGet, "/api/usage?model="+chatModel, nil)
	reqUsage.Host = "127.0.0.1:8090"
	reqUsage.RemoteAddr = "127.0.0.1:50000"
	if backend == "inmem" {
		reqUsage.Header.Set("X-Operator-Token", "secret")
	}
	recUsage := httptest.NewRecorder()
	handler.ServeHTTP(recUsage, reqUsage)
	if recUsage.Code != http.StatusOK {
		t.Fatalf("[%s] /api/usage 返回 %d：%s", backend, recUsage.Code, recUsage.Body.String())
	}
	var apiPayload struct {
		Persistent      bool                 `json:"persistent"`
		Recorded        obs.UsageSummary     `json:"recorded"`
		Estimate        obs.CostEstimate     `json:"estimate"`
		ProviderBilling obs.ProviderBilling  `json:"provider_billing"`
		Recent          []obs.LLMUsageRecord `json:"recent"`
	}
	if err := json.Unmarshal(recUsage.Body.Bytes(), &apiPayload); err != nil {
		t.Fatalf("解析 /api/usage 失败：%v", err)
	}
	if !apiPayload.Persistent || apiPayload.Recorded.Total.Calls != 7 || apiPayload.Recorded.Total.CachedPromptTokens != 280 {
		t.Fatalf("[%s] /api/usage 已记录用量不符：%+v", backend, apiPayload.Recorded.Total)
	}
	// 估算金额：uncached 672 * 2.0/1M = 0.001344; cached 280 * 0.5/1M = 0.00014; output 150 * 8.0/1M = 0.0012 -> 0.002684
	// 因为有 1 次缺失 usage（reply_reflection 无 usage），状态必须为 partial！
	if apiPayload.Estimate.Status != "partial" || apiPayload.Estimate.UnknownUsageCalls != 1 ||
		apiPayload.Estimate.TotalCost != 0.002684 {
		t.Fatalf("[%s] /api/usage 估算金额不符：%+v", backend, apiPayload.Estimate)
	}
	if apiPayload.ProviderBilling.Connected || apiPayload.ProviderBilling.Label != "未接入" {
		t.Fatalf("[%s] 供应商实际账单应继续显示未接入：%+v", backend, apiPayload.ProviderBilling)
	}

	reqPage := httptest.NewRequest(http.MethodGet, "/", nil)
	reqPage.Host = "127.0.0.1:8090"
	reqPage.RemoteAddr = "127.0.0.1:50000"
	if backend == "inmem" {
		reqPage.Header.Set("X-Operator-Token", "secret")
	}
	recPage := httptest.NewRecorder()
	handler.ServeHTTP(recPage, reqPage)
	pageHTML := recPage.Body.String()
	for _, want := range []string{"已记录用量（持久化）", "估算金额（本地报价）", "供应商实际账单", "未接入"} {
		if !strings.Contains(pageHTML, want) {
			t.Fatalf("[%s] 概览页缺少 %q", backend, want)
		}
	}
}
