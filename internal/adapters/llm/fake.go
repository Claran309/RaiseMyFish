// Package llm 实现 OpenAI 兼容客户端与测试用 fake reasoner。
package llm

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/reasoner"
)

// Script 是 fake 模型的生成函数。
type Script func(reasoner.Request) (reasoner.Response, error)

// Fake 是可并发使用的脚本模型；只记录调用元信息，不保存 prompt。
type Fake struct {
	mu      sync.Mutex
	script  Script
	calls   int
	last    reasoner.Response
	purpose map[string]int
}

// NewFake 构造脚本模型。
func NewFake(script Script) *Fake {
	return &Fake{script: script, purpose: map[string]int{}}
}

// Rule 是子串匹配回复规则。
type Rule struct {
	Contains string
	Reply    string
}

// RuleReplier 按顺序匹配用户上下文；未命中返回兜底。
func RuleReplier(rules []Rule, fallback string) Script {
	return func(req reasoner.Request) (reasoner.Response, error) {
		for _, rule := range rules {
			if rule.Contains != "" && strings.Contains(req.User, rule.Contains) {
				return reasoner.Response{Text: rule.Reply, Model: "fake", FinishReason: "stop"}, nil
			}
		}
		if fallback == "" {
			fallback = "嗯，我在。"
		}
		return reasoner.Response{Text: fallback, Model: "fake", FinishReason: "stop"}, nil
	}
}

// Generate 实现 reasoner.Reasoner。
func (f *Fake) Generate(ctx context.Context, req reasoner.Request) (reasoner.Response, error) {
	if f == nil || f.script == nil {
		return reasoner.Response{}, &reasoner.Error{Code: "not_configured", Cause: errors.New("fake 模型未配置")}
	}
	if err := ctx.Err(); err != nil {
		return reasoner.Response{}, &reasoner.Error{Code: "timeout", Retryable: true, Cause: err}
	}
	start := time.Now()
	resp, err := f.script(req)
	f.mu.Lock()
	f.calls++
	f.purpose[req.Purpose]++
	if err == nil {
		f.last = resp
	}
	f.mu.Unlock()
	if err != nil {
		return reasoner.Response{}, err
	}
	if strings.TrimSpace(resp.Text) == "" {
		return reasoner.Response{}, &reasoner.Error{Code: "empty_output", Retryable: true, Cause: reasoner.ErrNoOutput}
	}
	resp.Latency = time.Since(start)
	if resp.Model == "" {
		resp.Model = "fake"
	}
	return resp, nil
}

// Calls 返回调用次数。
func (f *Fake) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// Purposes 返回按用途统计的调用次数。
func (f *Fake) Purposes() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]int, len(f.purpose))
	for k, v := range f.purpose {
		out[k] = v
	}
	return out
}
