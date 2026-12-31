// Package pluginrouter 在当前请求权限内选择插件。
package pluginrouter

import (
	"context"
	"encoding/json"
	"time"
)

const (
	Direct      = "direct"
	PersonaWrap = "persona_wrap"
)

type Descriptor struct {
	Name, Description, Mode             string
	Examples, Commands, Patterns, Hints []string
	Positive, Negative                  [][]float32
	Threshold                           float64
	Schema                              json.RawMessage
}
type Input struct {
	Text      string
	Mentioned bool
	// 可信命令解析结果，仍走权限和校验。
	Command *Call
	// 仅提供当前受众可见的历史和槽位。
	Recent []string
	Slots  string
}
type Call struct {
	Name      string
	Arguments json.RawMessage
}
type Tool struct {
	Type     string   `json:"type"`
	Function Function `json:"function"`
}
type Function struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      bool            `json:"strict"`
}
type Request struct {
	System, User string
	Tools        []Tool
}

// Sidecar 仅返回单个调用，零值拒调。实现须响应 ctx。
type Sidecar interface {
	Decide(context.Context, Request) (Call, error)
}
type Ports struct {
	Sidecar                      Sidecar
	Embed                        func(context.Context, string) ([]float32, error)
	EmbedTimeout, SidecarTimeout time.Duration
	Lambda                       float64
	Count                        func(string)
	// 闭包绑定当前请求，默认拒绝。Validate 只返回可公开的参数修正提示。
	Allowed  func(string) bool
	Validate func(Call) string
	Invoke   func(context.Context, Call) (string, error)
}
type Result struct {
	Plugin, Direct, Fact string
	Terminal             bool
}
