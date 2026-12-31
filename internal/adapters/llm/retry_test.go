package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/core/reasoner"
)

func TestRetryCache(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-RMF-Cache-Breakpoints") != "0,1" {
			t.Error("断点缺失")
		}
		n++
		if n == 1 {
			w.WriteHeader(429)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	c, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Generate(t.Context(), reasoner.Request{CacheBreakpoints: []int{1, 0, 1, -1, 2}})
	if err != nil || resp.Text != "ok" {
		t.Fatal(resp, err)
	}
}

func TestToolWireRetryAndReasoning(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil || strings.Contains(string(raw), "cache_breakpoints") || r.Header.Get("X-RMF-Cache-Breakpoints") != "0,2" {
			t.Error("缓存断点协议", err)
		}
		var req chatRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Error(err)
			return
		}
		switch n.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(503)
		case 2:
			if req.Thinking == nil || req.Thinking.Type != "enabled" {
				t.Error("未启用思考")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"reasoning_content":"carry","tool_calls":[{"id":"c","function":{"name":"test","arguments":"{}"}}]}}],"usage":{"prompt_tokens":27}}`)
		case 3:
			if req.Thinking == nil || req.Thinking.Type != "disabled" || strings.Contains(string(raw), "history") || strings.Count(string(raw), "carry") != 1 {
				t.Error("思考字段边界错误")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"reasoning_content":"discard","content":"ok"}}]}`)
		}
	}))
	defer srv.Close()
	var waits []time.Duration
	var usage [][2]int
	c, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, Model: "deepseek-test", StructuredThinking: "enabled",
		Sleep:         func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil },
		OnPromptUsage: func(a, b int) { usage = append(usage, [2]int{a, b}) }})
	if err != nil {
		t.Fatal(err)
	}
	req := reasoner.ToolRequest{EstimatedPromptTokens: 22, Messages: []reasoner.Message{{Role: "system"}, {Role: "assistant", ToolCalls: []reasoner.ToolCall{{Name: "old"}}, ReasoningContent: "history"}, {Role: "user"}}, CacheBreakpoints: []int{2, 0, 2, -1}}
	resp, err := c.GenerateTools(t.Context(), req)
	if err != nil || resp.ReasoningContent != "carry" || len(waits) != 1 || waits[0] != 3*time.Second || len(usage) != 1 || usage[0] != [2]int{22, 27} {
		t.Fatal(err, waits, usage)
	}
	req.Messages = append(req.Messages, reasoner.Message{Role: "assistant", ToolCalls: resp.Calls, ReasoningContent: resp.ReasoningContent}, reasoner.Message{Role: "tool", ToolCallID: "c"})
	req.DisableThinking = true
	resp, err = c.GenerateTools(t.Context(), req)
	if err != nil || resp.Text != "ok" || resp.ReasoningContent != "" {
		t.Fatal(err, resp)
	}
}

func TestRetryLimitsAndCancellation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	if retryAfter(now.Add(time.Minute).Format(http.TimeFormat), now) != time.Minute {
		t.Fatal("HTTP-Date")
	}
	for _, tc := range []struct {
		status, want int
		cancel       bool
	}{{400, 1, false}, {401, 1, false}, {200, 1, false}, {502, 3, false}, {429, 1, true}} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(tc.status)
			fmt.Fprint(w, "{")
		}))
		ctx, cancel := context.WithCancel(t.Context())
		c, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, Model: "test", MaxRetries: 2, BaseBackoff: time.Second, Sleep: func(ctx context.Context, d time.Duration) error {
			base := time.Second << (hits.Load() - 1)
			if d < base || d > base+base/2 {
				t.Error("退避不在预期范围", d)
			}
			if tc.cancel {
				cancel()
			}
			return ctx.Err()
		}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Generate(ctx, reasoner.Request{})
		cancel()
		srv.Close()
		if err == nil || int(hits.Load()) != tc.want || tc.cancel && !errors.Is(err, context.Canceled) {
			t.Fatal(tc, err, hits.Load())
		}
	}
}

type flakyTransport struct{ hits int }

func (f *flakyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	f.hits++
	if f.hits == 1 {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok","reasoning_content":"discard"}}],"usage":{"prompt_tokens":5}}`))}, nil
}
func TestNetworkRetryAndTextUsage(t *testing.T) {
	tr := new(flakyTransport)
	var estimate, actual int
	c, err := NewOpenAI(OpenAIOptions{BaseURL: "http://example.invalid", Model: "test", Client: &http.Client{Transport: tr}, BaseBackoff: time.Nanosecond, OnPromptUsage: func(a, b int) { estimate, actual = a, b }})
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Generate(t.Context(), reasoner.Request{User: "测试文本"})
	if err != nil || r.Text != "ok" || r.ReasoningContent != "" || tr.hits != 2 || actual != 5 || estimate <= 0 {
		t.Fatal(err, r, tr.hits, estimate, actual)
	}
}

func TestGenerateRejectsOversizeResponse(t *testing.T) {
	const reply = `{"choices":[{"message":{"content":"ok"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, reply+strings.Repeat(" ", (2<<20)-len(reply))+"!")
	}))
	defer srv.Close()
	c, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Generate(t.Context(), reasoner.Request{User: "测试"})
	var failure *reasoner.Error
	if !errors.As(err, &failure) || failure.Retryable || failure.Code != "response_too_large" || resp.Text != "" {
		t.Fatalf("超限响应未拒绝，文本长度 %d，错误 %v", len(resp.Text), err)
	}
}

func TestW1Backoff(t *testing.T) {
	for _, status := range []int{429, 503} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); _, _ = w.Write([]byte("secret")) }))
		client, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, Model: "test"})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		var waits []time.Duration
		client.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
		out, err := client.Generate(t.Context(), reasoner.Request{})
		srv.Close()
		var failure *reasoner.Error
		if !errors.As(err, &failure) || !failure.Retryable || strings.Contains(err.Error(), "secret") || out.Text != "" || len(waits) != 2 || waits[0] <= 0 || waits[1] <= waits[0] {
			t.Fatal(out, err, waits)
		}
	}
}
