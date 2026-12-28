package toolruntime

import (
	"context"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

type a2Model struct {
	temp, nativeTemp float64
	planMsgs         []reasoner.Message
}

func (f *a2Model) Generate(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
	f.temp = r.Temperature
	return reasoner.Response{Text: "正文"}, nil
}
func TestA2Temperature(t *testing.T) {
	f := new(a2Model)
	loop := &Loop{reasoner: f}
	loop.SetReplyTemperature(.86)
	loop.tools = &Registry{}
	loop.timeout = time.Second
	loop.maxSteps = 2
	// 原生工具调用单步直出终态正文，透传配置温度且不重复消耗第二次调用。
	if got := loop.Run(t.Context(), Request{Question: "你好"}); got.Text != "正文" || got.Steps != 1 || f.nativeTemp != .86 || got.Degraded {
		t.Fatal(got, f)
	}
	for i := 1; i < len(f.planMsgs); i++ {
		if f.planMsgs[i-1].Role == "user" && f.planMsgs[i].Role == "user" {
			t.Fatalf("runNative 消息不得出现相邻重复 user 角色：%+v", f.planMsgs)
		}
	}

	loop.fallback(t.Context(), Request{}, Result{}, "error")
	if f.temp != .86 {
		t.Error(f.temp)
	}
}
func TestA2Output(t *testing.T) {
	if !looksJSON("前缀 {\"action\":") || !looksJSON("前缀 \"tool_call\":") {
		t.Error("工具片段漏出")
	}
	if VerifyCommitmentReply("已经记下啦", "turn", nil) != "已经记下啦" {
		t.Error("不应改写")
	}
}

func (f *a2Model) GenerateTools(_ context.Context, r reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	f.nativeTemp = r.Temperature
	f.planMsgs = append([]reasoner.Message(nil), r.Messages...)
	return reasoner.ToolResponse{Text: "正文"}, nil
}

func TestA2PrivateReadTools(t *testing.T) {
	for _, name := range []string{"memory_search", "viewer_profile"} {
		called := false
		reg, err := NewRegistry(Tool{Name: name, Risk: "read", Description: "测试", Run: func(context.Context, string, Scope) (Output, error) { called = true; return Output{}, nil }})
		if err != nil {
			t.Fatal(err)
		}
		scope := Scope{ThreadID: "thread", ActorID: "a"}
		scope.ContextRequest.ThreadID = "thread"
		scope.ContextRequest.Audience = event.Audience{ActorID: "a", ThreadID: "thread", Private: true}
		_, _ = reg.execute(t.Context(), name, "", scope, nil)
		if called {
			t.Error(name, "未授权访问")
		}
		scope.ContextRequest.PrivateMemoryAuthorized = true
		if name == "viewer_profile" {
			_, _ = reg.execute(t.Context(), name, "other", scope, nil)
			if called {
				t.Error("跨用户档案")
			}
		}
		_, _ = reg.execute(t.Context(), name, "{}", scope, nil)
		if !called {
			t.Error("授权未生效")
		}
	}
}
