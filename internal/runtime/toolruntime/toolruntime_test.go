package toolruntime_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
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

func TestTierMaxStepsFastAndStrong(t *testing.T) {
	var toolCalls int
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{
		Name: "recall_experiences", Risk: "read", Timeout: toolruntime.DefaultDBToolTimeout, MaxRunes: toolruntime.DefaultToolMaxRunes,
		Run: func(_ context.Context, args string, _ toolruntime.Scope) (toolruntime.Output, error) {
			toolCalls++
			return toolruntime.Output{Summary: "命中经历:" + args, SourceID: "e1", Verified: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	native := &scriptedNative{
		toolFn: func(step int) (reasoner.ToolResponse, error) {
			return reasoner.ToolResponse{
				Calls: []reasoner.ToolCall{{
					Name:      "recall_experiences",
					Arguments: `{"query":"q` + strconv.Itoa(step) + `"}`,
				}},
			}, nil
		},
		fallbackText: "基于已查到证据回复。",
	}
	loop, err := toolruntime.New(native, registry, toolruntime.StrongMaxSteps, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	// 显式指定步数覆盖默认值。
	resFast := loop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "q",
		Tier: toolruntime.TierFast, MaxSteps: 3,
	})
	if toolCalls != 3 || resFast.Text != "基于已查到证据回复。" || len(resFast.Evidence) != 3 {
		t.Fatalf("Fast 档应限制最多 3 步工具调用并基于证据回复，toolCalls=%d res=%+v", toolCalls, resFast)
	}

	// Strong 档默认 4 步
	toolCalls = 0
	native.toolCalls = 0
	resStrong := loop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "q",
		Tier: toolruntime.TierStrong,
	})
	if toolCalls != 4 || resStrong.Text != "基于已查到证据回复。" || len(resStrong.Evidence) != 4 {
		t.Fatalf("Strong 档应允许最多 4 步工具调用，toolCalls=%d res=%+v", toolCalls, resStrong)
	}
}

func TestNoProgressDuplicateCallInterceptedNativeAndJSON(t *testing.T) {
	t.Run("native", func(t *testing.T) {
		var execCount int
		registry, err := toolruntime.NewRegistry(toolruntime.Tool{
			Name: "recall_experiences", Risk: "read", Timeout: toolruntime.DefaultDBToolTimeout, MaxRunes: toolruntime.DefaultToolMaxRunes,
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				execCount++
				return toolruntime.Output{Summary: "拉面记录", SourceID: "e1", Verified: true}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		native := &scriptedNative{
			toolFn: func(step int) (reasoner.ToolResponse, error) {
				if step == 1 {
					return reasoner.ToolResponse{
						Calls: []reasoner.ToolCall{{Name: "recall_experiences", Arguments: `{"limit": 5, "query": "拉面   好香"}`}},
					}, nil
				}
				// key 顺序与空白不同，但语义完全等价
				return reasoner.ToolResponse{
					Calls: []reasoner.ToolCall{{Name: "recall_experiences", Arguments: `{"query":"拉面 好香","limit":5}`}},
				}, nil
			},
			fallbackText: "已根据拉面记录回复。",
		}
		loop, err := toolruntime.New(native, registry, 3, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		res := loop.Run(context.Background(), toolruntime.Request{System: "s", Context: "c", Question: "拉面"})
		if execCount != 1 || !res.Degraded || res.Reason != "duplicate_tool_call" || res.Text != "已根据拉面记录回复。" {
			t.Fatalf("native 重复调用应被拦截且不再执行第二次：exec=%d res=%+v", execCount, res)
		}
	})

	t.Run("json_fallback", func(t *testing.T) {
		var execCount int
		registry, err := toolruntime.NewRegistry(toolruntime.Tool{
			Name: "recall_experiences", Risk: "read", Timeout: toolruntime.DefaultDBToolTimeout, MaxRunes: toolruntime.DefaultToolMaxRunes,
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				execCount++
				return toolruntime.Output{Summary: "拉面记录", SourceID: "e1", Verified: true}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		step := 0
		model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "tool_react" {
				step++
				if step == 1 {
					return reasoner.Response{Text: `{"action":"recall_experiences","args":"{\"b\":1,\"a\":\"猫   罐头\"}"}`}, nil
				}
				return reasoner.Response{Text: `{"action":"recall_experiences","args":"{\"a\": \"猫 罐头\", \"b\": 1}"}`}, nil
			}
			return reasoner.Response{Text: "根据已有记录回复。"}, nil
		})
		loop, err := toolruntime.New(model, registry, 3, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		res := loop.Run(context.Background(), toolruntime.Request{System: "s", Context: "c", Question: "猫罐头"})
		if execCount != 1 || !res.Degraded || res.Reason != "duplicate_tool_call" || res.Text != "根据已有记录回复。" {
			t.Fatalf("JSON fallback 重复调用应被拦截：exec=%d res=%+v", execCount, res)
		}
	})
}

func TestNoProgressConsecutiveEmptyOrErrorExitsNativeAndJSON(t *testing.T) {
	t.Run("native", func(t *testing.T) {
		var execCount int
		registry, err := toolruntime.NewRegistry(toolruntime.Tool{
			Name: "recall_experiences", Risk: "read", Timeout: toolruntime.DefaultDBToolTimeout, MaxRunes: toolruntime.DefaultToolMaxRunes,
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				execCount++
				if execCount == 1 {
					return toolruntime.Output{Summary: "没有查到", Empty: true, Verified: true}, nil
				}
				return toolruntime.Output{}, errors.New("db timeout")
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		native := &scriptedNative{
			toolFn: func(step int) (reasoner.ToolResponse, error) {
				return reasoner.ToolResponse{
					Calls: []reasoner.ToolCall{{
						Name:      "recall_experiences",
						Arguments: `{"query":"q` + strconv.Itoa(step) + `"}`,
					}},
				}, nil
			},
			fallbackText: "没查到相关记录。",
		}
		loop, err := toolruntime.New(native, registry, 3, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		res := loop.Run(context.Background(), toolruntime.Request{System: "s", Context: "c", Question: "q"})
		if execCount != 2 || !res.Degraded || res.Reason != "no_progress_empty" || res.Text != "没查到相关记录。" {
			t.Fatalf("native 连续 2 次空/错应触发无进展熔断：exec=%d res=%+v", execCount, res)
		}
	})

	t.Run("json_fallback", func(t *testing.T) {
		var execCount int
		registry, err := toolruntime.NewRegistry(toolruntime.Tool{
			Name: "recall_experiences", Risk: "read", Timeout: toolruntime.DefaultDBToolTimeout, MaxRunes: toolruntime.DefaultToolMaxRunes,
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				execCount++
				return toolruntime.Output{Summary: "没有查到", Empty: true, Verified: true}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		step := 0
		model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "tool_react" {
				step++
				return reasoner.Response{Text: `{"action":"recall_experiences","args":"q` + strconv.Itoa(step) + `"}`}, nil
			}
			return reasoner.Response{Text: "记不清了，没查到。"}, nil
		})
		loop, err := toolruntime.New(model, registry, 3, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		res := loop.Run(context.Background(), toolruntime.Request{System: "s", Context: "c", Question: "q"})
		if execCount != 2 || !res.Degraded || res.Reason != "no_progress_empty" || res.Text != "记不清了，没查到。" {
			t.Fatalf("JSON fallback 连续 2 次空结果应触发无进展熔断：exec=%d res=%+v", execCount, res)
		}
	})
}

func TestToolWallBudgetAndMaxRunesTruncation(t *testing.T) {
	longText := strings.Repeat("猫", 620)
	var calls int
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{
		Name: "recall_experiences", Risk: "read", Timeout: 2 * time.Second, MaxRunes: toolruntime.DefaultToolMaxRunes,
		Run: func(ctx context.Context, _ string, _ toolruntime.Scope) (toolruntime.Output, error) {
			calls++
			select {
			case <-time.After(70 * time.Millisecond):
				return toolruntime.Output{Summary: longText, SourceID: "e1", Verified: true}, nil
			case <-ctx.Done():
				return toolruntime.Output{}, ctx.Err()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	step := 0
	model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			step++
			return reasoner.Response{Text: `{"action":"recall_experiences","args":"q` + strconv.Itoa(step) + `"}`}, nil
		}
		return reasoner.Response{Text: "预算耗尽，基于已有证据回复。"}, nil
	})
	loop, err := toolruntime.New(model, registry, 3, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	loop.SetToolWallBudget(110 * time.Millisecond)

	res := loop.Run(context.Background(), toolruntime.Request{System: "s", Context: "c", Question: "q"})
	if !res.Degraded || res.Reason != "tool_wall_budget" || res.Text != "预算耗尽，基于已有证据回复。" {
		t.Fatalf("应触发单轮工具总墙钟预算熔断：calls=%d res=%+v", calls, res)
	}
	if len(res.Evidence) != 1 {
		t.Fatalf("第一条成功证据应保留：%+v", res.Evidence)
	}
	if gotRunes := len([]rune(res.Evidence[0].Summary)); gotRunes > toolruntime.DefaultToolMaxRunes {
		t.Fatalf("单次工具输出必须严格截断 <= 500 runes，实际 %d", gotRunes)
	}
}

type scriptedNative struct {
	toolCalls    int
	toolFn       func(step int) (reasoner.ToolResponse, error)
	fallbackText string
}

func (s *scriptedNative) Generate(_ context.Context, _ reasoner.Request) (reasoner.Response, error) {
	return reasoner.Response{Text: s.fallbackText}, nil
}

func (s *scriptedNative) GenerateTools(_ context.Context, _ reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	s.toolCalls++
	return s.toolFn(s.toolCalls)
}

type failedSearch struct {
	prompt string
	count  int
}

func (m *failedSearch) GenerateTools(context.Context, reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	m.count++
	return reasoner.ToolResponse{Calls: []reasoner.ToolCall{{ID: "search", Name: "web_search", Arguments: `{"query":"fixture"}`}}}, nil
}
func (m *failedSearch) Generate(_ context.Context, q reasoner.Request) (reasoner.Response, error) {
	m.prompt = q.User
	return reasoner.Response{Text: "本轮未核验"}, nil
}
func TestSearchFallbackEvidence(t *testing.T) {
	r, err := toolruntime.NewRegistry(toolruntime.Tool{Name: "web_search", Risk: "read", Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
		return toolruntime.Output{}, errors.New("fixture-private")
	}})
	if err != nil {
		t.Fatal(err)
	}
	m := new(failedSearch)
	l, err := toolruntime.New(m, r, 4, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	res := l.Run(t.Context(), toolruntime.Request{Question: "查一下天气"})
	if !res.Degraded || m.count < 2 || !strings.Contains(m.prompt, "本轮搜索失败") || !strings.Contains(m.prompt, "历史") || strings.Contains(m.prompt, "fixture-private") {
		t.Fatal(m.count, m.prompt)
	}
}

func TestNativeMidLoopFailureDoesNotRestartJSON(t *testing.T) {
	var toolExecCount int
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{
		Name: "recall_experiences", Risk: "read", Timeout: toolruntime.DefaultDBToolTimeout, MaxRunes: toolruntime.DefaultToolMaxRunes,
		Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			toolExecCount++
			return toolruntime.Output{Summary: "已有证据：喜欢拉面", SourceID: "e1", Verified: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	model := &midFailNative{}
	loop, err := toolruntime.New(model, registry, 3, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	res := loop.Run(context.Background(), toolruntime.Request{System: "s", Context: "c", Question: "拉面"})
	if model.reactCalls != 0 {
		t.Fatalf("native 中途失败绝不允许回落重跑 JSON ReAct，reactCalls=%d", model.reactCalls)
	}
	if toolExecCount != 1 || !res.Degraded || res.Reason != "native_error" || res.Text != "基于拉面证据降级回复。" || len(res.Evidence) != 1 {
		t.Fatalf("native 中途失败应直接 fallback 并保留已有证据：exec=%d res=%+v", toolExecCount, res)
	}
}

type midFailNative struct {
	nativeCalls int
	reactCalls  int
}

func (m *midFailNative) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	if req.Purpose == "tool_react" {
		m.reactCalls++
		return reasoner.Response{Text: `{"action":"recall_experiences","args":"q"}`}, nil
	}
	if !strings.Contains(req.User, "喜欢拉面") {
		return reasoner.Response{}, errors.New("fallback 缺少已有证据")
	}
	return reasoner.Response{Text: "基于拉面证据降级回复。"}, nil
}

func (m *midFailNative) GenerateTools(_ context.Context, _ reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	m.nativeCalls++
	if m.nativeCalls == 1 {
		return reasoner.ToolResponse{Calls: []reasoner.ToolCall{{Name: "recall_experiences", Arguments: `{"query":"拉面"}`}}}, nil
	}
	return reasoner.ToolResponse{}, errors.New("upstream 502 on step 2")
}

func TestExemptWallBudgetNotKilledByWallBudget(t *testing.T) {
	registry, err := toolruntime.NewRegistry(
		toolruntime.Tool{
			Name: "watch_stream", Risk: "read", Timeout: 2 * time.Second, ExemptWallBudget: true,
			Run: func(ctx context.Context, _ string, _ toolruntime.Scope) (toolruntime.Output, error) {
				select {
				case <-time.After(150 * time.Millisecond):
					return toolruntime.Output{Summary: "画面清晰", SourceID: "w1", Verified: true}, nil
				case <-ctx.Done():
					return toolruntime.Output{}, ctx.Err()
				}
			},
		},
		toolruntime.Tool{
			Name: "recall_experiences", Risk: "read", Timeout: 2 * time.Second,
			Run: func(ctx context.Context, _ string, _ toolruntime.Scope) (toolruntime.Output, error) {
				select {
				case <-time.After(150 * time.Millisecond):
					return toolruntime.Output{Summary: "慢检索", SourceID: "e1", Verified: true}, nil
				case <-ctx.Done():
					return toolruntime.Output{}, ctx.Err()
				}
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// 1. ExemptWallBudget=true 的工具即使显式设置 req.ToolWallBudget=80ms 也不被误杀
	watchStep := 0
	watchModel := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			watchStep++
			if watchStep == 1 {
				return reasoner.Response{Text: `{"action":"watch_stream","args":"live:1"}`}, nil
			}
			return reasoner.Response{Text: `{"action":"final","final":"看播成功。"}`}, nil
		}
		return reasoner.Response{Text: "fallback"}, nil
	})
	loop, err := toolruntime.New(watchModel, registry, 3, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resWatch := loop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "看播",
		ToolWallBudget: 80 * time.Millisecond,
	})
	if resWatch.Degraded || resWatch.Text != "看播成功。" || len(resWatch.Evidence) != 1 {
		t.Fatalf("ExemptWallBudget=true 工具不应被墙钟预算误杀：%+v", resWatch)
	}

	// 2. 未豁免常规工具在 req.ToolWallBudget=80ms 下严格触发 tool_wall_budget 熔断
	dbModel := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			return reasoner.Response{Text: `{"action":"recall_experiences","args":"q1"}`}, nil
		}
		return reasoner.Response{Text: "检索超时降级。"}, nil
	})
	dbLoop, err := toolruntime.New(dbModel, registry, 3, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resDB := dbLoop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "查经历",
		ToolWallBudget: 80 * time.Millisecond,
	})
	if !resDB.Degraded || resDB.Reason != "tool_wall_budget" || resDB.Text != "检索超时降级。" {
		t.Fatalf("常规只读工具应严格受墙钟预算约束：%+v", resDB)
	}
}

func TestResultTracksToolCallsEffectiveHitsNoProgressAndTierPurpose(t *testing.T) {
	registry, err := toolruntime.NewRegistry(
		toolruntime.Tool{
			Name: "hit_tool", Risk: "read",
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				return toolruntime.Output{Summary: "查到有效经历", SourceID: "e1", Verified: true}, nil
			},
		},
		toolruntime.Tool{
			Name: "empty_tool", Risk: "read",
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				return toolruntime.Output{Summary: "未查到", Empty: true, Verified: true}, nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	step := 0
	model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			step++
			switch step {
			case 1:
				return reasoner.Response{Text: `{"action":"hit_tool","args":"q1"}`}, nil
			case 2:
				return reasoner.Response{Text: `{"action":"empty_tool","args":"q2"}`}, nil
			default:
				return reasoner.Response{Text: `{"action":"empty_tool","args":"q3"}`}, nil
			}
		}
		return reasoner.Response{Text: "降级收尾。"}, nil
	})
	loop, err := toolruntime.New(model, registry, 3, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	res := loop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "q", Tier: toolruntime.TierStrong, MaxSteps: 3,
	})
	if res.ToolCalls != 3 || res.EffectiveToolCalls != 1 || !res.NoProgressTripped {
		t.Fatalf("工具计数/有效命中/熔断标记错误：%+v", res)
	}
	if len(res.StepUsages) < 2 || res.StepUsages[0].Purpose != "tool_react_strong" || res.StepUsages[len(res.StepUsages)-1].Purpose != "tool_fallback_strong" {
		t.Fatalf("Strong 档工具步用途未按 tier 标记：%+v", res.StepUsages)
	}

	// 验证 Fast 档用途与 LastErr 透传
	errModel := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{}, &reasoner.Error{Code: "http_503", Retryable: true}
	})
	fastLoop, err := toolruntime.New(errModel, registry, 1, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	fastRes := fastLoop.Run(context.Background(), toolruntime.Request{
		System: "s", Context: "c", Question: "q", Tier: toolruntime.TierFast, MaxSteps: 1,
	})
	if fastRes.LastErr == nil {
		t.Fatalf("上游 503 失败应保留 LastErr：%+v", fastRes)
	}
	if len(fastRes.StepUsages) == 0 || fastRes.StepUsages[0].Purpose != "tool_react_fast" {
		t.Fatalf("Fast 档工具步用途未按 tier 标记：%+v", fastRes.StepUsages)
	}
}
