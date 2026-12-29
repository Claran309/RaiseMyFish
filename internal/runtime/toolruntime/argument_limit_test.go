package toolruntime

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/core/reasoner"
)

func TestRawArgumentLimit(t *testing.T) {
	var hits atomic.Int32
	r, err := NewRegistry(Tool{Name: "read", Run: func(context.Context, string, Scope) (Output, error) { hits.Add(1); return Output{Summary: "ok"}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"q":"` + strings.Repeat("鱼", 1362) + `xx"}`
	if len(raw) != 4096 {
		t.Fatal(len(raw))
	}
	if _, err = r.execute(t.Context(), "read", raw, Scope{}, nil); err != nil || hits.Load() != 1 {
		t.Fatal(err)
	}
	hits.Store(0)
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	check := func(err error) {
		t.Helper()
		var invalid parameterError
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "4096") || strings.Contains(err.Error(), "鱼") {
			t.Errorf("缺少脱敏参数错误: %v", err)
		}
	}
	_, err = r.execute(t.Context(), "read", raw+" ", Scope{}, nil)
	check(err)
	_, err = (ArgumentSchema{Strings: []string{"q"}}).Parse(raw + " ")
	check(err)
	loop := Loop{tools: r}
	for _, out := range loop.executeStep(t.Context(), []reasoner.ToolCall{{Name: "read", Arguments: " " + raw}, {Name: "read", Arguments: raw + " "}}, Scope{}, &toolBudgetTracker{}) {
		check(out.err)
	}
	if strings.Count(log.String(), "tool_arguments_rejected") != 3 || strings.Contains(log.String(), "鱼") {
		t.Error("超限观测缺失或泄漏原文")
	}
	if hits.Load() != 0 {
		t.Errorf("超限调用 %d 次", hits.Load())
	}
}

type oversizedJSON struct{}

func (oversizedJSON) Generate(context.Context, reasoner.Request) (reasoner.Response, error) {
	return reasoner.Response{Text: `{"action":"read","args":{"q":"` + strings.Repeat("x", 4089) + `"}}`}, nil
}

type oversizedNative struct {
	oversizedJSON
	feedback string
}

func (m *oversizedNative) GenerateTools(_ context.Context, req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	last := req.Messages[len(req.Messages)-1]
	if last.Role == "tool" {
		m.feedback = last.Content
		if req.Messages[len(req.Messages)-2].ToolCalls[0].Arguments != "{}" {
			m.feedback = "原始参数泄漏"
		}
		return reasoner.ToolResponse{Text: "完成"}, nil
	}
	return reasoner.ToolResponse{Calls: []reasoner.ToolCall{{ID: "read-1", Name: "read", Arguments: strings.Repeat("x", 4097)}}}, nil
}

func TestOversizedLoopFeedback(t *testing.T) {
	r, err := NewRegistry(Tool{Name: "read", Run: func(context.Context, string, Scope) (Output, error) {
		t.Error("不应执行工具")
		return Output{}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	native := &oversizedNative{}
	for _, model := range []reasoner.Reasoner{oversizedJSON{}, native} {
		loop, err := New(model, r, 2, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		result := loop.Run(t.Context(), Request{Question: "测试"})
		feedback := native.feedback
		if len(result.Evidence) > 0 {
			feedback = result.Evidence[0].Summary
		}
		if !strings.Contains(feedback, "invalid_arguments") || !strings.Contains(feedback, "4096") || strings.Contains(feedback, "xxxxx") {
			t.Errorf("%T 未收到脱敏错误", model)
		}
	}
}
