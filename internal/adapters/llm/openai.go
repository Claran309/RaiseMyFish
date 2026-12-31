package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/reasoner"
)

// OpenAIOptions 是 OpenAI 兼容客户端配置。
type OpenAIOptions struct {
	// MaxRetries 默认为 2，负值禁用，最多 3 次。Sleep 必须响应上下文取消。
	MaxRetries         int
	BaseBackoff        time.Duration
	Sleep              func(context.Context, time.Duration) error
	OnPromptUsage      func(estimatedTokens, actualPromptTokens int)
	BaseURL            string
	APIKey             string
	Model              string
	StructuredThinking string
	Timeout            time.Duration
	Client             *http.Client
}

// OpenAI 实现 reasoner.Reasoner；日志与错误不包含 prompt 或响应正文。
type OpenAI struct {
	retries            int
	backoff            time.Duration
	sleep              func(context.Context, time.Duration) error
	onPromptUsage      func(int, int)
	timeout            time.Duration
	endpoint           string
	apiKey             string
	model              string
	structuredThinking string
	client             *http.Client
}

// NewOpenAI 构造客户端。
func NewOpenAI(opts OpenAIOptions) (*OpenAI, error) {
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		return nil, errors.New("LLM base URL 不能为空")
	}
	if opts.Model == "" {
		return nil, errors.New("LLM 模型不能为空")
	}
	thinkingMode, err := normalizeThinkingMode(opts.StructuredThinking)
	if err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 60 * time.Second
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: opts.Timeout}
	}
	endpoint := base
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	if opts.MaxRetries == 0 {
		opts.MaxRetries = 2
	}
	if opts.BaseBackoff <= 0 {
		opts.BaseBackoff = 150 * time.Millisecond
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepContext
	}
	return &OpenAI{
		retries: min(3, max(0, opts.MaxRetries)), backoff: min(opts.BaseBackoff, time.Minute), sleep: opts.Sleep, onPromptUsage: opts.OnPromptUsage, timeout: opts.Timeout,
		endpoint:           endpoint,
		apiKey:             opts.APIKey,
		model:              opts.Model,
		structuredThinking: thinkingMode,
		client:             client,
	}, nil
}

type thinkingOption struct {
	Type string `json:"type"`
}

func normalizeThinkingMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "auto":
		return "auto", nil
	case "disabled", "enabled", "omit":
		return strings.ToLower(strings.TrimSpace(mode)), nil
	default:
		return "", errors.New("thinking 模式无效，仅允许 auto/disabled/enabled/omit")
	}
}

func supportsDeepSeekThinking(endpoint, model string) bool {
	host := ""
	if u, err := url.Parse(strings.TrimSpace(endpoint)); err == nil && u != nil {
		host = strings.ToLower(strings.TrimSpace(u.Hostname()))
	}
	if host == "api.deepseek.com" || strings.HasSuffix(host, ".deepseek.com") {
		return true
	}
	if host == "api.openai.com" || strings.HasSuffix(host, ".openai.com") {
		return false
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "deepseek")
}

func resolveStructuredThinking(mode, endpoint, model string) *thinkingOption {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "omit":
		return nil
	case "disabled":
		return &thinkingOption{Type: "disabled"}
	case "enabled":
		return &thinkingOption{Type: "enabled"}
	default:
		if supportsDeepSeekThinking(endpoint, model) {
			return &thinkingOption{Type: "disabled"}
		}
		return nil
	}
}

func isStructuredReasonerPurpose(purpose string) bool {
	switch strings.ToLower(strings.TrimSpace(purpose)) {
	case "reply", "reply_fast", "reply_strong", "reflection", "reply_reflection", "summary", "gate_strong", "tool_fallback", "gate_fast", "tool_react", "tool_react_fast", "tool_react_strong":
		return true
	default:
		return false
	}
}

// Endpoint 返回客户端实际连接的接口地址，供账本构建稳定的供应商命名空间。
func (c *OpenAI) Endpoint() string {
	if c == nil {
		return ""
	}
	return c.endpoint
}

const maxErrorResponseBytes = 64 << 10

type chatRequest struct {
	Model       string          `json:"model"`
	Messages    []chatMessage   `json:"messages"`
	MaxTokens   int             `json:"max_tokens,omitempty"`
	Temperature float64         `json:"temperature,omitempty"`
	Thinking    *thinkingOption `json:"thinking,omitempty"`
	Tools       []toolSpec      `json:"tools,omitempty"`
	ToolChoice  string          `json:"tool_choice,omitempty"`
}

type chatMessage struct {
	ImageURLs        []string       `json:"-"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	Role             string         `json:"role"`
	Content          string         `json:"content,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	ToolCalls        []toolCallWire `json:"tool_calls,omitempty"`
}

type toolSpec struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
		Strict      bool            `json:"strict,omitempty"`
	} `json:"function"`
}

type toolCallWire struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatUsage struct {
	PromptTokens         *int `json:"prompt_tokens"`
	CompletionTokens     *int `json:"completion_tokens"`
	PromptCacheHitTokens *int `json:"prompt_cache_hit_tokens"`
	PromptTokensDetails  *struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

type chatResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Message      chatMessage `json:"message"`
		FinishReason string      `json:"finish_reason"`
	} `json:"choices"`
	Usage *chatUsage `json:"usage"`
	Error *struct {
		Code string `json:"code"`
		Type string `json:"type"`
	} `json:"error,omitempty"`
}

func extractChatUsage(raw *chatUsage) (reasoner.Usage, int, int) {
	if raw == nil {
		return reasoner.Usage{}, 0, 0
	}
	prompt := sanitizeTokenPtr(raw.PromptTokens)
	completion := sanitizeTokenPtr(raw.CompletionTokens)
	var cached *int
	if raw.PromptTokensDetails != nil && raw.PromptTokensDetails.CachedTokens != nil {
		cached = sanitizeTokenPtr(raw.PromptTokensDetails.CachedTokens)
	} else if raw.PromptCacheHitTokens != nil {
		cached = sanitizeTokenPtr(raw.PromptCacheHitTokens)
	}
	if prompt != nil && cached != nil && *cached > *prompt {
		cached = nil
	}
	pVal, cVal := 0, 0
	if prompt != nil {
		pVal = *prompt
	}
	if completion != nil {
		cVal = *completion
	}
	return reasoner.Usage{
		PromptTokens:       prompt,
		CompletionTokens:   completion,
		CachedPromptTokens: cached,
	}, pVal, cVal
}

func sanitizeTokenPtr(v *int) *int {
	if v == nil || *v < 0 || int64(*v) > 2147483647 {
		return nil
	}
	cp := *v
	return &cp
}

func extractRequestID(bodyID string, header http.Header) string {
	if id := strings.TrimSpace(bodyID); id != "" {
		return id
	}
	if header != nil {
		if id := strings.TrimSpace(header.Get("X-Request-Id")); id != "" {
			return id
		}
	}
	return ""
}

func parseErrorResponseMeta(data []byte, header http.Header, fallbackModel string) (model, requestID string, usage reasoner.Usage, promptVal, completionVal int) {
	model = fallbackModel
	requestID = extractRequestID("", header)
	if len(data) == 0 {
		return model, requestID, reasoner.Usage{}, 0, 0
	}
	if len(data) > maxErrorResponseBytes {
		data = data[:maxErrorResponseBytes]
	}
	var parsed chatResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return model, requestID, reasoner.Usage{}, 0, 0
	}
	if m := strings.TrimSpace(parsed.Model); m != "" {
		model = m
	}
	requestID = extractRequestID(parsed.ID, header)
	usage, promptVal, completionVal = extractChatUsage(parsed.Usage)
	return model, requestID, usage, promptVal, completionVal
}

// GenerateTools 调用 OpenAI 兼容 native tool calling；优先于文本 JSON ReAct。
func (c *OpenAI) GenerateTools(ctx context.Context, req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	if c == nil || c.client == nil {
		return reasoner.ToolResponse{}, &reasoner.Error{Code: "not_configured", Cause: errors.New("LLM 客户端未初始化")}
	}
	if err := ctx.Err(); err != nil {
		return reasoner.ToolResponse{}, &reasoner.Error{Code: "timeout", Retryable: true, Cause: err}
	}
	model := c.model
	tools := make([]toolSpec, 0, len(req.Tools))
	for _, definition := range req.Tools {
		params := definition.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		var spec toolSpec
		spec.Type = "function"
		spec.Function.Name = definition.Name
		spec.Function.Description = definition.Description
		spec.Function.Parameters = params
		spec.Function.Strict = definition.Strict
		tools = append(tools, spec)
	}
	messages := nativeMessages(req)
	body := chatRequest{
		Model: model, Messages: messages,
		MaxTokens: req.MaxTokens, Temperature: req.Temperature,
		Tools: tools, ToolChoice: "auto", Thinking: resolveStructuredThinking(c.structuredThinking, c.endpoint, model),
	}
	return c.chat(ctx, body, req.CacheBreakpoints, req.EstimatedPromptTokens, req.DisableThinking)
}

func (c *OpenAI) chat(ctx context.Context, body chatRequest, points []int, estimate int, disable bool) (reasoner.ToolResponse, error) {
	model := body.Model
	if disable && (supportsDeepSeekThinking(c.endpoint, model) || body.Thinking != nil) && c.structuredThinking != "omit" {
		body.Thinking = &thinkingOption{Type: "disabled"}
	}
	if estimate <= 0 && c.onPromptUsage != nil {
		estimate = 0
		for _, m := range body.Messages {
			estimate += corecontext.EstimateTokens(m.Content)
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return reasoner.ToolResponse{}, fmt.Errorf("编码 LLM 请求：%w", err)
	}
	start := time.Now()
	data, header, err := c.post(ctx, raw, breakpointHeader(points, len(body.Messages)), estimate)
	if err != nil {
		m, id, u, p, n := parseErrorResponseMeta(data, header, model)
		return reasoner.ToolResponse{Model: m, RequestID: id, Usage: u, PromptTokens: p, CompletionTokens: n, Latency: time.Since(start)}, err
	}
	var parsed chatResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return reasoner.ToolResponse{Model: model, RequestID: extractRequestID("", header), Latency: time.Since(start)},
			&reasoner.Error{Code: "parse_response", Retryable: false, Cause: err}
	}
	usage, promptVal, completionVal := extractChatUsage(parsed.Usage)
	c.reportPrompt(estimate, promptVal)
	respModel := strings.TrimSpace(parsed.Model)
	if respModel == "" {
		respModel = model
	}
	baseResp := reasoner.ToolResponse{
		Model: respModel, PromptTokens: promptVal, CompletionTokens: completionVal,
		Usage: usage, Latency: time.Since(start), RequestID: extractRequestID(parsed.ID, header),
	}
	if parsed.Error != nil {
		code := strings.TrimSpace(parsed.Error.Code)
		if code == "" {
			code = strings.TrimSpace(parsed.Error.Type)
		}
		return baseResp, &reasoner.Error{Code: "provider_" + safeToken(code), Retryable: false}
	}
	if len(parsed.Choices) == 0 {
		return baseResp, &reasoner.Error{Code: "no_choices", Retryable: true, Cause: reasoner.ErrNoOutput}
	}
	calls := make([]reasoner.ToolCall, 0, len(parsed.Choices[0].Message.ToolCalls))
	for _, call := range parsed.Choices[0].Message.ToolCalls {
		calls = append(calls, reasoner.ToolCall{ID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
	}
	baseResp.Text = cognition.StripThinking(parsed.Choices[0].Message.Content)
	if len(calls) > 0 {
		baseResp.ReasoningContent = parsed.Choices[0].Message.ReasoningContent
	}
	baseResp.Calls = calls
	baseResp.FinishReason = parsed.Choices[0].FinishReason
	return baseResp, nil
}

func toChatMessages(messages []reasoner.Message) []chatMessage {
	out := make([]chatMessage, 0, len(messages))
	for _, message := range messages {
		wire := chatMessage{
			Role: message.Role, Content: message.Content, ImageURLs: message.ImageURLs,
			ToolCallID: message.ToolCallID,
		}
		for _, call := range message.ToolCalls {
			var item toolCallWire
			item.ID = call.ID
			item.Type = "function"
			item.Function.Name = call.Name
			item.Function.Arguments = call.Arguments
			wire.ToolCalls = append(wire.ToolCalls, item)
		}
		out = append(out, wire)
	}
	return out
}

func nativeMessages(req reasoner.ToolRequest) []chatMessage {
	if len(req.Messages) > 0 {
		out := toChatMessages(req.Messages)
		// 只有最后一条用户消息之后的工具调用属于当前轮。
		for i := len(out) - 1; i >= 0; i-- {
			if out[i].Role == "user" {
				break
			}
			if out[i].Role == "assistant" && len(out[i].ToolCalls) > 0 {
				out[i].ReasoningContent = req.Messages[i].ReasoningContent
			}
		}
		return out
	}
	user := strings.TrimSpace(req.Context)
	if question := strings.TrimSpace(req.Question); question != "" {
		if user != "" {
			user += "\n\n"
		}
		user += "本次要处理：\n" + question
	}
	if len(req.Observations) > 0 {
		user += "\n\n已经查到的资料：\n- " + strings.Join(req.Observations, "\n- ")
	}
	return []chatMessage{
		{Role: "system", Content: req.System},
		{Role: "user", Content: user},
	}
}

// Generate 调用 OpenAI 兼容接口。
func (c *OpenAI) Generate(ctx context.Context, req reasoner.Request) (reasoner.Response, error) {
	if c == nil || c.client == nil {
		return reasoner.Response{}, &reasoner.Error{Code: "not_configured", Cause: errors.New("LLM 客户端未初始化")}
	}
	if err := ctx.Err(); err != nil {
		return reasoner.Response{}, &reasoner.Error{Code: "timeout", Retryable: true, Cause: err}
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = c.model
	}
	messages := []chatMessage{
		{Role: "system", Content: req.System},
		{Role: "user", Content: req.User},
	}
	if len(req.Messages) > 0 {
		messages = toChatMessages(req.Messages)
	}
	if len(req.ImageURLs) > 0 {
		for i := len(messages) - 1; i >= 0; i-- {
			if messages[i].Role == "user" {
				messages[i].ImageURLs = req.ImageURLs
				break
			}
		}
	}
	body := chatRequest{
		Model:     model,
		Messages:  messages,
		MaxTokens: req.MaxTokens, Temperature: req.Temperature,
	}
	if isStructuredReasonerPurpose(req.Purpose) {
		body.Thinking = resolveStructuredThinking(c.structuredThinking, c.endpoint, model)
	}
	r, err := c.chat(ctx, body, req.CacheBreakpoints, req.EstimatedPromptTokens, req.DisableThinking)
	result := reasoner.Response{Text: r.Text, Model: r.Model, PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens, Usage: r.Usage, Latency: r.Latency, FinishReason: r.FinishReason, RequestID: r.RequestID}
	if err == nil && r.Text == "" {
		err = &reasoner.Error{Code: "empty_output", Retryable: true, Cause: reasoner.ErrNoOutput}
	}
	return result, err
}

func classifyNet(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "network"
}

func safeToken(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
		if b.Len() >= 32 {
			break
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

var _ reasoner.ToolReasoner = (*OpenAI)(nil)

// HasPromptUsageCallback 避免上层重复校准已上报的用量。
func (c *OpenAI) HasPromptUsageCallback() bool { return c.onPromptUsage != nil }
