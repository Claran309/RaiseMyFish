// Package reasoner 定义模型推理端口，不绑定具体 LLM 供应商。
package reasoner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Request 是一次生成请求；Prompt 可能含隐私，禁止直接写日志。
type Request struct {
	ImageURLs             []string `json:"-"`
	System                string
	User                  string
	Messages              []Message
	CacheBreakpoints      []int
	DisableThinking       bool
	EstimatedPromptTokens int
	Model                 string
	MaxTokens             int
	Temperature           float64
	Purpose               string
	TraceID               string
	ContextID             string
	Metadata              map[string]string
}

// Usage 是供应商实际返回的 token 用量；nil 表示服务端未返回（未知），不是 0。
type Usage struct {
	PromptTokens       *int
	CompletionTokens   *int
	CachedPromptTokens *int
}

// OutputTruncated reports an explicit length stop or, if the provider omits
// the finish reason, a completion that used the entire output budget.
func OutputTruncated(finishReason string, usage Usage, maxTokens int) bool {
	switch strings.ToLower(strings.TrimSpace(finishReason)) {
	case "length", "max_tokens":
		return true
	case "":
		return maxTokens > 0 && usage.CompletionTokens != nil && *usage.CompletionTokens >= maxTokens
	default:
		return false
	}
}

// Response 是模型输出与用量。
type Response struct {
	// ReasoningContent 仅供同轮工具往返，禁止序列化到历史或日志。
	ReasoningContent string `json:"-"`
	Text             string
	Model            string
	PromptTokens     int
	CompletionTokens int
	Usage            Usage
	Latency          time.Duration
	FinishReason     string
	RequestID        string
}

// EffectiveUsage 返回带未知语义的用量：优先使用指针字段，兼容旧测试仅填写 int 字段的写法。
func (r Response) EffectiveUsage() Usage {
	return resolveUsage(r.Usage, r.PromptTokens, r.CompletionTokens)
}

// ToolDefinition 是 OpenAI 兼容 native tool calling 的函数定义。
type ToolDefinition struct {
	Strict      bool
	Name        string
	Description string
	Parameters  json.RawMessage
}

// ToolCall 是模型请求执行的一次工具调用。
type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// Message 是 OpenAI 兼容工具对话中的一条消息，保留 assistant tool_calls
// 与 tool_call_id 的完整顺序。
type Message struct {
	ImageURLs []string `json:"-"`
	// ReasoningContent 仅供同轮工具往返，禁止序列化到历史或日志。
	ReasoningContent string `json:"-"`
	Role             string
	Content          string
	ToolCallID       string
	ToolCalls        []ToolCall
}

// ToolRequest 是带工具定义的单步模型请求；Observations 是已执行工具的结果。
type ToolRequest struct {
	System                string
	Context               string
	Question              string
	Observations          []string
	Messages              []Message
	CacheBreakpoints      []int
	DisableThinking       bool
	EstimatedPromptTokens int
	Tools                 []ToolDefinition
	MaxTokens             int
	Temperature           float64
	TraceID               string
	ContextID             string
}

// ToolResponse 是 native tool calling 的响应。
type ToolResponse struct {
	// ReasoningContent 仅供同轮工具往返，禁止序列化到历史或日志。
	ReasoningContent string `json:"-"`
	Text             string
	Calls            []ToolCall
	Model            string
	PromptTokens     int
	CompletionTokens int
	Usage            Usage
	Latency          time.Duration
	FinishReason     string
	RequestID        string
}

// EffectiveUsage 返回带未知语义的用量。
func (r ToolResponse) EffectiveUsage() Usage {
	return resolveUsage(r.Usage, r.PromptTokens, r.CompletionTokens)
}

func resolveUsage(u Usage, prompt, completion int) Usage {
	if u.PromptTokens != nil || u.CompletionTokens != nil || u.CachedPromptTokens != nil {
		return u
	}
	if prompt > 0 || completion > 0 {
		p, c := prompt, completion
		return Usage{PromptTokens: &p, CompletionTokens: &c}
	}
	return Usage{}
}

// ToolReasoner 是支持 native tool calling 的可选能力。
type ToolReasoner interface {
	GenerateTools(context.Context, ToolRequest) (ToolResponse, error)
}

// Reasoner 是 OpenAI 兼容或 fake 模型的最小端口。
type Reasoner interface {
	Generate(context.Context, Request) (Response, error)
}

// Error 区分可重试与不可重试错误。
type Error struct {
	Code      string
	Retryable bool
	Cause     error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return "模型调用失败"
	}
	return "模型调用失败（" + e.Code + "）"
}

func (e *Error) Unwrap() error { return e.Cause }

// ErrorCode 实现动作层的安全错误分类。
func (e *Error) ErrorCode() string {
	if e == nil || e.Code == "" {
		return "llm_error"
	}
	return e.Code
}

// ErrNoOutput 表示模型返回空输出。
var ErrNoOutput = errors.New("模型输出为空")

// BillingOrAuthStatus 仅接受模型端口的结构化错误，零表示无需短路。
func BillingOrAuthStatus(err error) int {
	var e *Error
	if errors.As(err, &e) && e != nil {
		switch e.Code {
		case "http_401":
			return 401
		case "http_402":
			return 402
		case "http_403":
			return 403
		}
	}
	return 0
}
