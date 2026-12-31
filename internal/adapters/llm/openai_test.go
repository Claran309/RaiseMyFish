package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"RaiseMyFish/internal/core/reasoner"
)

func TestOpenAICompatibleClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Errorf("缺少鉴权头")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求不是 JSON：%v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r1","model":"m","choices":[{"message":{"role":"assistant","content":"在"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
	}))
	defer srv.Close()
	client, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "test", Model: "m", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Generate(context.Background(), reasoner.Request{System: "s", User: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "在" || resp.RequestID != "r1" || resp.PromptTokens != 3 {
		t.Fatalf("响应解析错误：%+v", resp)
	}
}

func TestOpenAINativeToolCalling(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools []toolSpec `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Tools) != 1 || !body.Tools[0].Function.Strict {
			t.Errorf("原生工具定义缺失：%v %+v", err, body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r2","model":"m","choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"memory_search","arguments":"{\"query\":\"猫\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer srv.Close()
	client, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "test", Model: "m", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.GenerateTools(context.Background(), reasoner.ToolRequest{
		System: "s", Context: "c", Question: "q",
		Tools: []reasoner.ToolDefinition{{Strict: true, Name: "memory_search", Description: "查记忆", Parameters: json.RawMessage(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Calls) != 1 || resp.Calls[0].Name != "memory_search" || resp.PromptTokens != 5 {
		t.Fatalf("native tool 解析错误：%+v", resp)
	}
}

func TestOpenAIUsageCacheMissingAndErrorPreservation(t *testing.T) {
	t.Run("cached_tokens_and_deepseek_alias", func(t *testing.T) {
		bodies := []string{
			`{"id":"r-std","model":"m1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":60}}}`,
			`{"id":"r-ds","model":"m2","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":80,"completion_tokens":15,"prompt_cache_hit_tokens":30}}`,
		}
		idx := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(bodies[idx]))
			idx++
		}))
		defer srv.Close()
		client, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "test", Model: "m1", Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		r1, err := client.Generate(context.Background(), reasoner.Request{System: "s", User: "u"})
		if err != nil {
			t.Fatal(err)
		}
		u1 := r1.EffectiveUsage()
		if u1.PromptTokens == nil || *u1.PromptTokens != 100 || u1.CachedPromptTokens == nil || *u1.CachedPromptTokens != 60 || u1.CompletionTokens == nil || *u1.CompletionTokens != 20 {
			t.Fatalf("标准缓存用量解析错误：%+v", u1)
		}
		r2, err := client.Generate(context.Background(), reasoner.Request{System: "s", User: "u"})
		if err != nil {
			t.Fatal(err)
		}
		u2 := r2.EffectiveUsage()
		if u2.PromptTokens == nil || *u2.PromptTokens != 80 || u2.CachedPromptTokens == nil || *u2.CachedPromptTokens != 30 {
			t.Fatalf("DeepSeek 缓存用量解析错误：%+v", u2)
		}
	})

	t.Run("missing_usage_stays_nil_and_explicit_zero_is_known", func(t *testing.T) {
		bodies := []string{
			`{"id":"r-miss","model":"m1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`,
			`{"id":"r-zero","model":"m1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0}}`,
		}
		idx := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(bodies[idx]))
			idx++
		}))
		defer srv.Close()
		client, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "test", Model: "m1", Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		rMiss, err := client.Generate(context.Background(), reasoner.Request{System: "s", User: "u"})
		if err != nil {
			t.Fatal(err)
		}
		uMiss := rMiss.EffectiveUsage()
		if uMiss.PromptTokens != nil || uMiss.CompletionTokens != nil || uMiss.CachedPromptTokens != nil {
			t.Fatalf("缺失 usage 字段应保持 nil：%+v", uMiss)
		}
		rZero, err := client.Generate(context.Background(), reasoner.Request{System: "s", User: "u"})
		if err != nil {
			t.Fatal(err)
		}
		uZero := rZero.EffectiveUsage()
		if uZero.PromptTokens == nil || *uZero.PromptTokens != 0 || uZero.CompletionTokens == nil || *uZero.CompletionTokens != 0 {
			t.Fatalf("显式 0 token 应保持非 nil 0：%+v", uZero)
		}
	})

	t.Run("empty_output_and_http_error_preserve_metadata", func(t *testing.T) {
		step := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			step++
			if step == 1 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"r-empty","model":"m1","choices":[{"message":{"role":"assistant","content":"   "},"finish_reason":"stop"}],"usage":{"prompt_tokens":42,"completion_tokens":0}}`))
				return
			}
			w.Header().Set("X-Request-Id", "hdr-500")
			http.Error(w, "upstream boom", http.StatusInternalServerError)
		}))
		defer srv.Close()
		client, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "test", Model: "m1", Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		resp1, err1 := client.Generate(context.Background(), reasoner.Request{System: "s", User: "u"})
		if err1 == nil || resp1.RequestID != "r-empty" || resp1.EffectiveUsage().PromptTokens == nil || *resp1.EffectiveUsage().PromptTokens != 42 {
			t.Fatalf("空输出错误应保留已知用量与 request_id：resp=%+v err=%v", resp1, err1)
		}
		resp2, err2 := client.Generate(context.Background(), reasoner.Request{System: "s", User: "u"})
		if err2 == nil || resp2.RequestID != "hdr-500" || resp2.Model != "m1" {
			t.Fatalf("HTTP 500 应保留响应头 request_id 与模型名：resp=%+v err=%v", resp2, err2)
		}
	})

	t.Run("http_error_body_preserves_usage_for_text_and_tools", func(t *testing.T) {
		step := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			step++
			w.Header().Set("Content-Type", "application/json")
			if step == 1 {
				w.Header().Set("X-Request-Id", "err-text-1")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"message":"secret-err-body","type":"server_error"},"usage":{"prompt_tokens":42,"completion_tokens":0}}`))
				return
			}
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"id":"err-tool-1","model":"m-tool","error":{"message":"secret-tool-body"},"usage":{"prompt_tokens":33,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":10}}}`))
		}))
		defer srv.Close()
		client, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "test", Model: "m1", Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Generate(context.Background(), reasoner.Request{System: "s", User: "u"})
		if err == nil || err.Error() != "模型调用失败（http_500）" {
			t.Fatalf("文本 500 错误语义改变或泄露正文：%v", err)
		}
		u := resp.EffectiveUsage()
		if resp.RequestID != "err-text-1" || u.PromptTokens == nil || *u.PromptTokens != 42 ||
			u.CompletionTokens == nil || *u.CompletionTokens != 0 {
			t.Fatalf("文本 HTTP 500 响应体中的已知用量丢失：resp=%+v usage=%+v", resp, u)
		}

		toolResp, toolErr := client.GenerateTools(context.Background(), reasoner.ToolRequest{
			System: "s", Context: "c", Question: "q",
			Tools: []reasoner.ToolDefinition{{Name: "memory_search", Description: "查记忆"}},
		})
		if toolErr == nil || toolErr.Error() != "模型调用失败（http_502）" {
			t.Fatalf("工具 502 错误语义改变或泄露正文：%v", toolErr)
		}
		tu := toolResp.EffectiveUsage()
		if toolResp.RequestID != "err-tool-1" || toolResp.Model != "m-tool" ||
			tu.PromptTokens == nil || *tu.PromptTokens != 33 ||
			tu.CompletionTokens == nil || *tu.CompletionTokens != 5 ||
			tu.CachedPromptTokens == nil || *tu.CachedPromptTokens != 10 {
			t.Fatalf("工具 HTTP 502 响应体中的已知用量丢失：resp=%+v usage=%+v", toolResp, tu)
		}
	})
}
