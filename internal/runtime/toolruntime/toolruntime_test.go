package toolruntime_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/runtime/toolruntime"
)

func TestJSONFallbackExecutesToolAndKeepsEvidence(t *testing.T) {
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{
		Name: "memory_search", Risk: "read",
		Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "喜欢猫", SourceID: "m1", Verified: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			if len(req.User) < 10 || !contains(req.User, "已经查到") {
				return reasoner.Response{Text: `{"action":"memory_search","args":"猫"}`}, nil
			}
			return reasoner.Response{Text: `{"action":"final","final":"记得你喜欢猫。"}`}, nil
		}
		return reasoner.Response{Text: "fallback"}, nil
	})
	loop, err := toolruntime.New(model, registry, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	result := loop.Run(context.Background(), toolruntime.Request{
		System: "system", Context: "context", Question: "我喜欢什么？",
	})
	if result.Text != "记得你喜欢猫。" || len(result.Evidence) != 1 ||
		result.Evidence[0].SourceID != "m1" {
		t.Fatalf("JSON ReAct 结果错误：%+v", result)
	}
}

func TestNativeToolCallingPreferred(t *testing.T) {
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{
		Name: "viewer_profile", Risk: "read",
		Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "常客", SourceID: "u1", Verified: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	native := &nativeFake{}
	loop, err := toolruntime.New(native, registry, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	result := loop.Run(context.Background(), toolruntime.Request{System: "s", Context: "c", Question: "q"})
	if result.Text != "查到了。" || len(result.Evidence) != 1 {
		t.Fatalf("native 工具结果错误：%+v", result)
	}
	if native.calls != 2 {
		t.Fatalf("native 路径应两步收尾，实际 %d", native.calls)
	}
}

func TestNativeProtocolRoundTripCarriesToolCallIDsAndResults(t *testing.T) {
	registry, err := toolruntime.NewRegistry(
		toolruntime.Tool{
			Name: "memory_search", Risk: "read",
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				return toolruntime.Output{Summary: "喜欢猫", SourceID: "m1", Verified: true}, nil
			},
		},
		toolruntime.Tool{
			Name: "viewer_profile", Risk: "read",
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				return toolruntime.Output{Summary: "常客", SourceID: "u1", Verified: true}, nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	type message struct {
		Role       string `json:"role"`
		Content    string `json:"content"`
		ToolCallID string `json:"tool_call_id"`
		ToolCalls  []struct {
			ID       string `json:"id"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tool_calls"`
	}
	var calls []struct {
		Messages []message `json:"messages"`
		Tools    []any     `json:"tools"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []message `json:"messages"`
			Tools    []any     `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("解析请求失败：%v", err)
		}
		calls = append(calls, struct {
			Messages []message `json:"messages"`
			Tools    []any     `json:"tools"`
		}{Messages: body.Messages, Tools: body.Tools})
		w.Header().Set("Content-Type", "application/json")
		if len(calls) == 1 {
			_, _ = w.Write([]byte(`{"id":"r1","model":"m","choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"memory_search","arguments":"{\"q\":\"猫\"}"}},{"id":"c2","type":"function","function":{"name":"viewer_profile","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"r2","model":"m","choices":[{"message":{"role":"assistant","content":"记得你，也喜欢猫。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":4}}`))
	}))
	defer srv.Close()
	client, err := llm.NewOpenAI(llm.OpenAIOptions{
		BaseURL: srv.URL, APIKey: "test", Model: "m", Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	loop, err := toolruntime.New(client, registry, 3, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	result := loop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "查我的猫和档案",
	})
	if result.Text != "记得你，也喜欢猫。" || len(result.Evidence) != 2 || result.Steps != 2 {
		t.Fatalf("native 多工具闭环失败：%+v", result)
	}
	if len(calls) != 2 {
		t.Fatalf("应发生两轮请求，得到 %d", len(calls))
	}
	second := calls[1].Messages
	assistantFound := false
	toolIDs := map[string]bool{}
	toolContent := map[string]string{}
	for _, msg := range second {
		if msg.Role == "assistant" && len(msg.ToolCalls) == 2 {
			assistantFound = msg.ToolCalls[0].ID == "c1" && msg.ToolCalls[1].ID == "c2"
		}
		if msg.Role == "tool" {
			toolIDs[msg.ToolCallID] = true
			toolContent[msg.ToolCallID] = msg.Content
		}
	}
	if !assistantFound || !toolIDs["c1"] || !toolIDs["c2"] ||
		!strings.Contains(toolContent["c1"], "喜欢猫") ||
		!strings.Contains(toolContent["c2"], "常客") {
		t.Fatalf("第二轮未回填完整 tool 消息：%+v", second)
	}
	if len(calls[1].Tools) > 12 {
		t.Fatalf("tools schema 超预算：%d", len(calls[1].Tools))
	}
}

func TestFallbackKeepsSuccessfulEvidence(t *testing.T) {
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{
		Name: "memory_search", Risk: "read",
		Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "喜欢猫", SourceID: "m1", Verified: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		switch req.Purpose {
		case "tool_react":
			calls++
			if calls == 1 {
				return reasoner.Response{Text: `{"action":"memory_search","args":"猫"}`}, nil
			}
			return reasoner.Response{}, errors.New("second step failed")
		case "tool_fallback":
			if !strings.Contains(req.User, "喜欢猫") {
				t.Fatalf("fallback 丢失工具证据：%s", req.User)
			}
			return reasoner.Response{Text: "记得你喜欢猫。"}, nil
		default:
			return reasoner.Response{Text: "fallback"}, nil
		}
	})
	loop, err := toolruntime.New(model, registry, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	result := loop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "我喜欢什么？",
	})
	if result.Text != "记得你喜欢猫。" || len(result.Evidence) != 1 || !result.Degraded {
		t.Fatalf("工具失败降级未保留证据：%+v", result)
	}
}

func TestWriteOrExternalToolCannotBypassApproval(t *testing.T) {
	executed := false
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{
		Name: "send_dm", Risk: "external",
		Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			executed = true
			return toolruntime.Output{Summary: "sent"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	model := llm.NewFake(func(reasoner.Request) (reasoner.Response, error) {
		calls++
		if calls == 1 {
			return reasoner.Response{Text: `{"action":"send_dm","args":"hi"}`}, nil
		}
		if calls == 2 {
			return reasoner.Response{Text: `{"action":"final","final":"没有审批，不能发。"}`}, nil
		}
		return reasoner.Response{Text: "没有审批，不能发。"}, nil
	})
	loop, err := toolruntime.New(model, registry, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = loop.Run(context.Background(), toolruntime.Request{System: "s", Context: "c", Question: "q"})
	if executed {
		t.Fatal("外发工具不得绕过 operator 审批")
	}
}

func TestNativeUnsupportedFallsBackToJSONReAct(t *testing.T) {
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{
		Name: "memory_search", Risk: "read",
		Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "喜欢猫", SourceID: "m1", Verified: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	model := &unsupportedNative{}
	loop, err := toolruntime.New(model, registry, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	result := loop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "我喜欢什么？",
	})
	if !result.Degraded || result.Text != "记得你喜欢猫。" ||
		len(result.Evidence) != 1 || model.nativeCalls == 0 {
		t.Fatalf("native 不支持时应明确降级 JSON ReAct：%+v native=%d", result, model.nativeCalls)
	}
}

type nativeFake struct{ calls int }

func (f *nativeFake) Generate(context.Context, reasoner.Request) (reasoner.Response, error) {
	return reasoner.Response{Text: "unused"}, nil
}

type unsupportedNative struct {
	nativeCalls int
	jsonCalls   int
}

func (f *unsupportedNative) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	if req.Purpose == "tool_react" {
		f.jsonCalls++
		if f.jsonCalls == 1 {
			return reasoner.Response{Text: `{"action":"memory_search","args":"猫"}`}, nil
		}
		return reasoner.Response{Text: `{"action":"final","final":"记得你喜欢猫。"}`}, nil
	}
	return reasoner.Response{Text: "fallback"}, nil
}

func (f *unsupportedNative) GenerateTools(context.Context, reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	f.nativeCalls++
	return reasoner.ToolResponse{}, &reasoner.Error{Code: "http_400", Retryable: false}
}

func (f *nativeFake) GenerateTools(context.Context, reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	f.calls++
	if f.calls == 1 {
		return reasoner.ToolResponse{Calls: []reasoner.ToolCall{{Name: "viewer_profile", Arguments: "u1"}}}, nil
	}
	return reasoner.ToolResponse{Text: "查到了。"}, nil
}

func contains(text, part string) bool {
	return len(part) == 0 || strings.Contains(text, part)
}
