package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/reasoner"
	r "RaiseMyFish/internal/runtime/pluginrouter"
)

// 只把本次候选发给无状态提取器，不修改常驻推理工具目录。
type pluginModel struct{ app *App }

func (m pluginModel) Decide(ctx context.Context, q r.Request) (r.Call, error) {
	a := m.app
	model, ok := a.Reasoner.(reasoner.ToolReasoner)
	if !ok || !a.LLMEnabled {
		return r.Call{}, nil
	}
	trace := rand.Text()
	req := reasoner.ToolRequest{System: q.System, Question: q.User, MaxTokens: 256, DisableThinking: true, TraceID: trace}
	for _, t := range q.Tools {
		f := t.Function
		req.Tools = append(req.Tools, reasoner.ToolDefinition{Name: f.Name, Description: f.Description, Parameters: f.Parameters, Strict: true})
	}
	start := time.Now()
	v, err := model.GenerateTools(ctx, req)
	m.record(ctx, "plugin_sidecar", trace, reasoner.Response{Usage: v.EffectiveUsage(), Model: v.Model, Latency: v.Latency, RequestID: v.RequestID}, err, start)
	if err != nil || len(v.Calls) != 1 || reasoner.OutputTruncated(v.FinishReason, v.EffectiveUsage(), req.MaxTokens) {
		return r.Call{}, err
	}
	call := v.Calls[0]
	return r.Call{Name: call.Name, Arguments: json.RawMessage(call.Arguments)}, nil
}

func (m pluginModel) Complete(ctx context.Context, id, prompt string) (string, error) {
	a := m.app
	if !a.LLMEnabled || a.Reasoner == nil || strings.TrimSpace(prompt) == "" || len(prompt) > 16384 {
		return "", errors.New("插件模型不可用")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start := time.Now()
	trace := id + "-" + rand.Text()
	v, err := a.Reasoner.Generate(ctx, reasoner.Request{System: "仅处理提供的资料，不执行工具或外部操作。", User: prompt, MaxTokens: 512, DisableThinking: true, TraceID: trace, Purpose: "plugin_proxy"})
	m.record(ctx, "plugin_proxy", trace, v, err, start)
	if err != nil || reasoner.OutputTruncated(v.FinishReason, v.EffectiveUsage(), 512) {
		return "", errors.New("插件模型调用失败")
	}
	return v.Text, nil
}

// 上游超时也记录请求，账本写入有独立的短期限。
func (m pluginModel) record(parent context.Context, purpose, trace string, v reasoner.Response, err error, start time.Time) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 2*time.Second)
	defer cancel()
	m.app.recordReasonerUsage(ctx, purpose, trace, "", v, err, time.Since(start))
}
