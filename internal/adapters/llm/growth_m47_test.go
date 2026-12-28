package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

func TestM47GrowthBudgetThinkingAndTruncationGuard(t *testing.T) {
	t.Run("default_max_tokens_cap_8000_and_deepseek_thinking_disabled", func(t *testing.T) {
		var reqs []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("解码请求失败: %v", err)
			}
			reqs = append(reqs, body)
			w.Header().Set("Content-Type", "application/json")
			if len(reqs) <= 2 {
				_, _ = w.Write([]byte(`{"id":"m1","model":"deepseek-chat","choices":[{"message":{"role":"assistant","content":"{\"status\":\"noop\",\"reason\":\"ok\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":12}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"m2","model":"deepseek-chat","choices":[{"message":{"role":"assistant","content":"{\"done\":true,\"proposals\":[]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":15}}`))
		}))
		defer srv.Close()

		client, err := NewGrowthClient(GrowthClientOptions{
			BaseURL: srv.URL + "/v1",
			APIKey:  "sk-" + "syntheticM47Key1234567890",
			Model:   "deepseek-chat",
			Timeout: 2 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Phase 1 默认预算 (>=2048) 与 8000 上限放行
		if _, err := client.Extract(context.Background(), c.GrowthExtractRequest{
			JobID: "j-p1-default", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
			WrappedInput: "普通对话", MaxInputTokens: 4000, MaxOutputTokens: 0,
		}); err != nil {
			t.Fatalf("Phase 1 默认请求失败: %v", err)
		}
		if _, err := client.Extract(context.Background(), c.GrowthExtractRequest{
			JobID: "j-p1-cap", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
			WrappedInput: "上限测试", MaxInputTokens: 4000, MaxOutputTokens: 8000,
		}); err != nil {
			t.Fatalf("Phase 1 8000 上限请求失败: %v", err)
		}
		// Phase 2 默认预算 (>=4096) 与 >8000 自动回退安全默认
		p2Jobs := []c.GrowthExtractionJob{{
			ID: "j-p2-default", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
			Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-1"},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"测试"}`),
		}}
		if _, err := client.ConsolidateStep(context.Background(), c.GrowthConsolidateStepRequest{
			OwnerPersonID: c.ConsolidationGlobalOwner, ConsolidationScope: c.ConsolidationScopeGlobal,
			Step: 1, MaxSteps: 3, MaxInputTokens: 40000, MaxOutputTokens: 0, Jobs: p2Jobs,
		}); err != nil {
			t.Fatalf("Phase 2 默认请求失败: %v", err)
		}
		if _, err := client.ConsolidateStep(context.Background(), c.GrowthConsolidateStepRequest{
			OwnerPersonID: c.ConsolidationGlobalOwner, ConsolidationScope: c.ConsolidationScopeGlobal,
			Step: 1, MaxSteps: 3, MaxInputTokens: 40000, MaxOutputTokens: 8001, Jobs: p2Jobs,
		}); err != nil {
			t.Fatalf("Phase 2 超限钳位请求失败: %v", err)
		}

		if len(reqs) != 4 {
			t.Fatalf("期望 4 次请求，实际 %d", len(reqs))
		}
		if got := int(reqs[0]["max_tokens"].(float64)); got < 2048 {
			t.Fatalf("Phase 1 默认 max_tokens 应 >= 2048，实际 %d", got)
		}
		if got := int(reqs[1]["max_tokens"].(float64)); got != 8000 {
			t.Fatalf("Phase 1 应允许配置到硬上限 8000，实际 %d", got)
		}
		if got := int(reqs[2]["max_tokens"].(float64)); got < 4096 {
			t.Fatalf("Phase 2 默认 max_tokens 应 >= 4096，实际 %d", got)
		}
		if got := int(reqs[3]["max_tokens"].(float64)); got > 8000 {
			t.Fatalf("Phase 2 超过硬上限 8000 应被钳位，实际 %d", got)
		}
		for idx, req := range reqs {
			th, ok := req["thinking"].(map[string]any)
			if !ok || th["type"] != "disabled" {
				t.Fatalf("DeepSeek 结构化请求[%d]应显式发送 thinking.type=disabled，实际 %#v", idx, req["thinking"])
			}
		}
	})

	t.Run("thinking_configurable_and_omitted_for_unsupported_endpoints", func(t *testing.T) {
		var seen []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			seen = append(seen, body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"th","model":"m","choices":[{"message":{"role":"assistant","content":"{\"status\":\"noop\",\"reason\":\"ok\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":10}}`))
		}))
		defer srv.Close()

		cases := []struct {
			name     string
			model    string
			thinking string
			wantType string
		}{
			{"generic_auto_omits", "gpt-4o-mini", "auto", ""},
			{"deepseek_omit_overrides", "deepseek-chat", "omit", ""},
			{"generic_explicit_disabled", "custom-compatible-model", "disabled", "disabled"},
			{"deepseek_explicit_enabled", "deepseek-chat", "enabled", "enabled"},
		}
		for idx, tc := range cases {
			client, err := NewGrowthClient(GrowthClientOptions{
				BaseURL: srv.URL + "/v1", APIKey: "sk-" + "syntheticTh1234567890", Model: tc.model, Thinking: tc.thinking, Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("%s 构造失败: %v", tc.name, err)
			}
			if _, err := client.Extract(context.Background(), c.GrowthExtractRequest{
				JobID: "j-th-" + tc.name, Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
				WrappedInput: "测试", MaxInputTokens: 4000, MaxOutputTokens: 2048,
			}); err != nil {
				t.Fatalf("%s 提取失败: %v", tc.name, err)
			}
			rawTh, exists := seen[idx]["thinking"]
			if tc.wantType == "" {
				if exists {
					t.Fatalf("%s 不应下发 thinking 参数，实际 %#v", tc.name, rawTh)
				}
			} else {
				th, ok := rawTh.(map[string]any)
				if !ok || th["type"] != tc.wantType {
					t.Fatalf("%s 期望 thinking.type=%q，实际 %#v", tc.name, tc.wantType, rawTh)
				}
			}
		}
		if _, err := NewGrowthClient(GrowthClientOptions{BaseURL: srv.URL + "/v1", Model: "m", Thinking: "invalid"}); err == nil {
			t.Fatal("非法 thinking 模式应拒绝构造")
		}
	})

	t.Run("truncation_rejected_for_phase1_and_phase2_preserving_usage", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			finish  string
			comp    int
			content string
			wantErr error
		}{
			{"finish_length", "length", 500, `{"status":"noop","reason":"looks_valid"}`, c.ErrGrowthOutputTruncated},
			{"finish_max_tokens", "max_tokens", 500, `{"status":"noop","reason":"looks_valid"}`, c.ErrGrowthOutputTruncated},
			{"empty_reason_full_budget", "", 2048, `{"status":"noop","reason":"looks_valid"}`, c.ErrGrowthOutputTruncated},
			{"empty_content", "stop", 10, `   `, c.ErrGrowthInvalidPayload},
			{"bad_json", "stop", 25, `{"status":"extracted",`, c.ErrGrowthInvalidPayload},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id":    "trunc-1",
						"model": "m",
						"choices": []map[string]any{{
							"message":       map[string]any{"role": "assistant", "content": tc.content},
							"finish_reason": tc.finish,
						}},
						"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": tc.comp},
					})
				}))
				defer srv.Close()

				client, err := NewGrowthClient(GrowthClientOptions{
					BaseURL: srv.URL + "/v1", APIKey: "sk-" + "syntheticTrunc1234567890", Model: "m", Timeout: 2 * time.Second,
				})
				if err != nil {
					t.Fatal(err)
				}
				res1, err := client.Extract(context.Background(), c.GrowthExtractRequest{
					JobID: "j-trunc", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
					WrappedInput: "截断测试", MaxInputTokens: 4000, MaxOutputTokens: 2048,
				})
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Phase 1 %s 期望 %v，实际 %v (res=%+v)", tc.name, tc.wantErr, err, res1)
				}
				if res1.InputTokens != 120 || res1.OutputTokens != tc.comp {
					t.Fatalf("Phase 1 %s 应保留准确 token 上报: got (%d,%d)", tc.name, res1.InputTokens, res1.OutputTokens)
				}

				res2, err := client.ConsolidateStep(context.Background(), c.GrowthConsolidateStepRequest{
					OwnerPersonID: c.ConsolidationGlobalOwner, ConsolidationScope: c.ConsolidationScopeGlobal,
					Step: 1, MaxSteps: 3, MaxInputTokens: 40000, MaxOutputTokens: 2048,
					Jobs: []c.GrowthExtractionJob{{
						ID: "j-p2-trunc", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
						Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-1"},
						ExtractedJSON: []byte(`{"status":"extracted","summary":"截断测试"}`),
					}},
				})
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Phase 2 %s 期望 %v，实际 %v (res=%+v)", tc.name, tc.wantErr, err, res2)
				}
				if res2.InputTokens != 120 || res2.OutputTokens != tc.comp {
					t.Fatalf("Phase 2 %s 应保留准确 token 上报: got (%d,%d)", tc.name, res2.InputTokens, res2.OutputTokens)
				}
			})
		}
	})

	t.Run("phase2_existing_relations_wire_and_target_ledger_validation", func(t *testing.T) {
		var seenUser, seenSystem string
		step := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenSystem = body.Messages[0].Content
			seenUser = body.Messages[1].Content
			step++
			w.Header().Set("Content-Type", "application/json")
			if step == 1 {
				_, _ = w.Write([]byte(`{"id":"r1","model":"m","choices":[{"message":{"role":"assistant","content":"{\"done\":true,\"proposals\":[{\"layer\":\"L3_RELATION\",\"canonical_key\":\"rel.azhe.codeword\",\"target_person_id\":\"person:azhe\",\"target_ledger_id\":\"pl-azhe-1\",\"operation\":\"reinforce\",\"statement\":\"对方说「星海起浪」时我回「小鱼归港」\",\"evidence_episode_ids\":[\"ep-dm-2\"],\"delta_confidence\":0.1}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":200,"completion_tokens":60}}`))
				return
			}
			// 尝试引用不在本作用域 existing_active_relations 内的跨作用域 target_ledger_id
			_, _ = w.Write([]byte(`{"id":"r2","model":"m","choices":[{"message":{"role":"assistant","content":"{\"done\":true,\"proposals\":[{\"layer\":\"L3_RELATION\",\"canonical_key\":\"rel.azhe.codeword\",\"target_person_id\":\"person:azhe\",\"target_ledger_id\":\"pl-other-scope-999\",\"operation\":\"update\",\"statement\":\"越权更新\",\"evidence_episode_ids\":[\"ep-dm-2\"]}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":210,"completion_tokens":55}}`))
		}))
		defer srv.Close()

		client, err := NewGrowthClient(GrowthClientOptions{
			BaseURL: srv.URL + "/v1", APIKey: "sk-" + "syntheticRel1234567890", Model: "m", Timeout: time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := c.GrowthConsolidateStepRequest{
			OwnerPersonID:      "person:azhe",
			ConsolidationScope: c.PrivateDMScope("person:azhe"),
			Step:               1, MaxSteps: 3, MaxInputTokens: 40000, MaxOutputTokens: 4096,
			ExistingRelations: []c.ActiveRelationSummary{{
				ID: "pl-azhe-1", CanonicalKey: "rel.azhe.codeword", TargetPersonID: "person:azhe",
				Summary: "对方说「星海起浪」时我回「小鱼归港」",
			}},
			Jobs: []c.GrowthExtractionJob{{
				ID: "j-dm-2", OwnerPersonID: "person:azhe", Scope: event.ScopeUserPrivate,
				ConsolidationScope: c.PrivateDMScope("person:azhe"), Status: c.GrowthJobExtracted,
				SourceExperienceIDs: []string{"ep-dm-2"},
				ExtractedJSON:       []byte(`{"status":"extracted","summary":"再次确认暗号星海起浪"}`),
			}},
		}
		res, err := client.ConsolidateStep(context.Background(), req)
		if err != nil || len(res.Proposals) != 1 || res.Proposals[0].TargetLedgerID != "pl-azhe-1" || res.Proposals[0].Operation != "reinforce" {
			t.Fatalf("合法 L3_RELATION reinforce 提案失败: res=%+v err=%v", res, err)
		}
		if !strings.Contains(seenSystem, "existing_active_relations") || !strings.Contains(seenUser, `"id":"pl-azhe-1"`) {
			t.Fatalf("Phase 2 wire 未注入 existing_active_relations 提示与摘要: sys=%s user=%s", seenSystem, seenUser)
		}
		resBad, err := client.ConsolidateStep(context.Background(), req)
		if !errors.Is(err, c.ErrGrowthScopeViolation) || resBad.InputTokens != 210 || resBad.OutputTokens != 55 {
			t.Fatalf("跨作用域/未知 target_ledger_id 必须返回 ErrGrowthScopeViolation 并保留 token 上报: res=%+v err=%v", resBad, err)
		}
	})

	t.Run("openai_structured_task_disables_thinking_for_deepseek_and_omits_for_generic", func(t *testing.T) {
		var seen []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			seen = append(seen, body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"s1","model":"m","choices":[{"message":{"role":"assistant","content":"{\"action\":\"SILENT\",\"utility_score\":0.1}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
		}))
		defer srv.Close()

		dsClient, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "k", Model: "deepseek-flash", Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dsClient.Generate(context.Background(), reasoner.Request{System: "sys", User: "u", Purpose: "gate_fast", MaxTokens: 384}); err != nil {
			t.Fatal(err)
		}
		if _, err := dsClient.Generate(context.Background(), reasoner.Request{System: "sys", User: "u", Purpose: "tool_react", MaxTokens: 320}); err != nil {
			t.Fatal(err)
		}
		if _, err := dsClient.Generate(context.Background(), reasoner.Request{System: "sys", User: "u", Purpose: "reply", MaxTokens: 300}); err != nil {
			t.Fatal(err)
		}
		genClient, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "k", Model: "gpt-4o-mini", Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := genClient.Generate(context.Background(), reasoner.Request{System: "sys", User: "u", Purpose: "gate_fast", MaxTokens: 384}); err != nil {
			t.Fatal(err)
		}
		if _, err := dsClient.Generate(t.Context(), reasoner.Request{Purpose: "reflection", User: "草稿"}); err != nil {
			t.Fatal(err)
		}
		if _, err := dsClient.GenerateTools(t.Context(), reasoner.ToolRequest{Question: "测试"}); err != nil {
			t.Fatal(err)
		}
		for _, idx := range []int{0, 1, 2, 4, 5} {
			if th, ok := seen[idx]["thinking"].(map[string]any); !ok || th["type"] != "disabled" {
				t.Fatalf("DeepSeek 结构化任务[%d]应显式关闭 thinking，实际: %#v", idx, seen[idx]["thinking"])
			}
		}
		if _, exists := seen[3]["thinking"]; exists {
			t.Fatalf("非 DeepSeek 接口默认不应下发未知 thinking 参数，实际: %#v", seen[3]["thinking"])
		}
	})
}
