// Package toolruntime 执行受预算约束的只读工具循环。
package toolruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
)

// Scope 是本轮工具查询的隐私边界。
type Scope struct {
	ContextRequest corecontext.Request
	ThreadID       string
	ActorID        string
	SelfID         string
	Topic          string
}

// Output 是工具结果进入下一轮 prompt 的最小载荷。
type Output struct {
	Summary  string
	SourceID string
	Verified bool
}

// Tool 是一个只读工具。
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage
	Risk        policy.Risk
	MaxRunes    int
	Timeout     time.Duration
	Run         func(context.Context, string, Scope) (Output, error)
}

// Registry 是稳定顺序的工具集合。
type Registry struct {
	tools map[string]Tool
	order []string
}

// NewRegistry 校验工具名、风险和回调。
func NewRegistry(tools ...Tool) (*Registry, error) {
	registry := &Registry{tools: map[string]Tool{}}
	for _, tool := range tools {
		tool.Name = strings.TrimSpace(tool.Name)
		if tool.Name == "" || tool.Run == nil {
			return nil, errors.New("工具缺少名称或执行器")
		}
		if _, exists := registry.tools[tool.Name]; exists {
			return nil, fmt.Errorf("工具重名：%s", tool.Name)
		}
		if tool.Risk == "" {
			tool.Risk = policy.RiskRead
		}
		if tool.MaxRunes <= 0 {
			tool.MaxRunes = 500
		}
		if tool.Timeout <= 0 {
			tool.Timeout = 6 * time.Second
		}
		registry.tools[tool.Name] = tool
		registry.order = append(registry.order, tool.Name)
	}
	return registry, nil
}

// Names 返回注册顺序。
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	return append([]string(nil), r.order...)
}

// Has 判断工具是否存在。
func (r *Registry) Has(name string) bool {
	if r == nil {
		return false
	}
	_, ok := r.tools[strings.TrimSpace(name)]
	return ok
}

// MaxTimeout 返回所有工具中最大的单次预算。
func (r *Registry) MaxTimeout() time.Duration {
	if r == nil {
		return 0
	}
	var maxTimeout time.Duration
	for _, tool := range r.tools {
		if tool.Timeout > maxTimeout {
			maxTimeout = tool.Timeout
		}
	}
	return maxTimeout
}

// SchemaText 使用与原生调用相同的注册顺序与参数定义。
func (l *Loop) SchemaText() string {
	var b strings.Builder
	for _, d := range l.tools.Definitions() {
		fmt.Fprintf(&b, "- %s：%s 参数 %s\n", d.Name, d.Description, d.Parameters)
	}
	return strings.TrimSpace(b.String())
}

// Definitions 生成 native tool schema。
func (r *Registry) Definitions() []reasoner.ToolDefinition {
	if r == nil {
		return nil
	}
	out := make([]reasoner.ToolDefinition, 0, len(r.order))
	for _, name := range r.order {
		tool := r.tools[name]
		params := tool.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, reasoner.ToolDefinition{
			Name: tool.Name, Description: tool.Description, Parameters: params,
		})
	}
	return out
}

// Descriptions 生成 JSON ReAct fallback 的工具清单。
func (r *Registry) Descriptions() string {
	if r == nil || len(r.order) == 0 {
		return "（无可用工具）"
	}
	var b strings.Builder
	for _, name := range r.order {
		fmt.Fprintf(&b, "- %s：%s\n", name, r.tools[name].Description)
	}
	return b.String()
}

func (r *Registry) execute(ctx context.Context, name, args string, scope Scope) (Evidence, error) {
	tool, ok := r.tools[strings.TrimSpace(name)]
	if !ok {
		return Evidence{}, fmt.Errorf("未知工具：%s", name)
	}
	if tool.Risk != policy.RiskRead {
		return Evidence{}, fmt.Errorf("工具 %s 需要审批，不能在只读循环内执行", tool.Name)
	}
	runCtx, cancel := context.WithTimeout(ctx, tool.Timeout)
	defer cancel()
	output, err := tool.Run(runCtx, strings.TrimSpace(args), scope)
	if err != nil {
		return Evidence{}, err
	}
	summary := clip(strings.TrimSpace(output.Summary), tool.MaxRunes)
	if summary == "" {
		summary = "没有查到相关内容"
	}
	return Evidence{
		Tool: tool.Name, Args: clip(strings.TrimSpace(args), 100),
		Summary: summary, SourceID: output.SourceID, Verified: output.Verified,
	}, nil
}

// Evidence 是工具查证结果；失败工具不会进入 Evidence。
type Evidence struct {
	Tool     string
	Args     string
	Summary  string
	SourceID string
	Verified bool
}

// Request 是一次工具循环输入。
type Request struct {
	System    string
	Context   string
	Question  string
	TraceID   string
	ContextID string
	Scope     Scope
}

// StepUsage 是工具循环中单次模型调用的完整用量与状态。
type StepUsage struct {
	Purpose   string
	TraceID   string
	ContextID string
	Model     string
	RequestID string
	Usage     reasoner.Usage
	Latency   time.Duration
	OK        bool
	ErrorCode string
}

// Result 是工具循环输出；即使降级也保留 Evidence。
type Result struct {
	Text             string
	TextTruncated    bool
	Evidence         []Evidence
	Tools            []string
	Steps            int
	Degraded         bool
	Reason           string
	PromptTokens     int
	CompletionTokens int
	StepUsages       []StepUsage
}

// Loop 执行 native tool calling，失败则使用 JSON ReAct fallback。
type Loop struct {
	reasoner reasoner.Reasoner
	tools    *Registry
	maxSteps int
	timeout  time.Duration
	onStep   func(context.Context, StepUsage)
}

// SetUsageCallback 设置单步模型调用的实时记账回调。
func (l *Loop) SetUsageCallback(fn func(context.Context, StepUsage)) {
	if l == nil {
		return
	}
	l.onStep = fn
}

// HasUsageCallback 返回是否已装配实时单步记账回调。
func (l *Loop) HasUsageCallback() bool {
	return l != nil && l.onStep != nil
}

func (l *Loop) emitStep(ctx context.Context, result *Result, step StepUsage) {
	result.StepUsages = append(result.StepUsages, step)
	if l != nil && l.onStep != nil {
		l.onStep(ctx, step)
	}
}

// New 构造工具循环。
func New(r reasoner.Reasoner, tools *Registry, maxSteps int, timeout time.Duration) (*Loop, error) {
	if r == nil {
		return nil, errors.New("工具循环缺少模型")
	}
	if tools == nil || len(tools.Names()) == 0 {
		return nil, errors.New("工具循环没有可用工具")
	}
	if maxSteps <= 0 {
		maxSteps = 3
	}
	if maxSteps > 6 {
		maxSteps = 6
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &Loop{reasoner: r, tools: tools, maxSteps: maxSteps, timeout: timeout}, nil
}

// HasTool 判断某个工具是否可用。
func (l *Loop) HasTool(name string) bool {
	return l != nil && l.tools.Has(name)
}

// Run 执行一次工具循环；任何模型/解析失败都用已有证据单步降级。
func (l *Loop) Run(ctx context.Context, req Request) Result {
	if l == nil {
		return Result{}
	}
	runCtx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	result := Result{}
	if native, ok := l.reasoner.(reasoner.ToolReasoner); ok {
		nativeResult, ok := l.runNative(runCtx, req, native, result)
		result = nativeResult
		if ok && strings.TrimSpace(result.Text) != "" {
			return result
		}
	}
	return l.runJSON(runCtx, req, result)
}

func (l *Loop) runNative(ctx context.Context, req Request, native reasoner.ToolReasoner, result Result) (Result, bool) {
	const maxTokens = 300
	messages := initialMessages(req)
	maxCalls := l.maxSteps * 4
	calls := 0
	for step := 0; step < l.maxSteps; step++ {
		callStart := time.Now()
		response, err := native.GenerateTools(ctx, reasoner.ToolRequest{
			System: req.System, Context: req.Context, Question: req.Question,
			Messages: messages, Tools: l.tools.Definitions(),
			MaxTokens: maxTokens, Temperature: 0.3, TraceID: req.TraceID, ContextID: req.ContextID,
		})
		latency := response.Latency
		if latency <= 0 {
			latency = time.Since(callStart)
		}
		result.Steps++
		result.PromptTokens += response.PromptTokens
		result.CompletionTokens += response.CompletionTokens
		l.emitStep(ctx, &result, StepUsage{
			Purpose:   "tool_loop",
			TraceID:   req.TraceID,
			ContextID: req.ContextID,
			Model:     response.Model,
			RequestID: response.RequestID,
			Usage:     response.EffectiveUsage(),
			Latency:   latency,
			OK:        err == nil,
			ErrorCode: reasonerErrorCode(err),
		})
		if err != nil {
			result.Degraded = true
			result.Reason = "native_fallback"
			return result, false
		}
		if len(response.Calls) == 0 {
			result.Text = strings.TrimSpace(response.Text)
			result.TextTruncated = reasoner.OutputTruncated(response.FinishReason, response.EffectiveUsage(), maxTokens)
			if result.Text == "" {
				result.Degraded = true
				result.Reason = "empty_final"
				return result, false
			}
			return result, true
		}
		messages = append(messages, reasoner.Message{
			Role: "assistant", Content: strings.TrimSpace(response.Text),
			ToolCalls: append([]reasoner.ToolCall(nil), response.Calls...),
		})
		for _, call := range response.Calls {
			if calls >= maxCalls {
				result.Degraded = true
				result.Reason = "tool_calls_budget"
				result.Text = strings.TrimSpace(response.Text)
				result.TextTruncated = reasoner.OutputTruncated(response.FinishReason, response.EffectiveUsage(), maxTokens)
				return result, result.Text != ""
			}
			calls++
			if strings.TrimSpace(call.ID) == "" {
				call.ID = fmt.Sprintf("call-%d-%d", step+1, calls)
			}
			result.Tools = append(result.Tools, call.Name)
			output, toolErr := l.tools.execute(ctx, call.Name, call.Arguments, req.Scope)
			content := ""
			if toolErr != nil {
				content = "工具执行失败：" + toolErr.Error()
			} else {
				result.Evidence = append(result.Evidence, output)
				content = fmt.Sprintf("工具 %s 结果：\n%s", call.Name, output.Summary)
			}
			messages = append(messages, reasoner.Message{
				Role: "tool", ToolCallID: call.ID, Content: clip(content, 1200),
			})
		}
	}
	result.Degraded = true
	result.Reason = "native_steps"
	return result, false
}

func (l *Loop) runJSON(ctx context.Context, req Request, result Result) Result {
	for step := 0; step < l.maxSteps; step++ {
		decision, u, stepUsage, err := l.next(ctx, req, result.Evidence)
		result.Steps++
		result.PromptTokens += u.PromptTokens
		result.CompletionTokens += u.CompletionTokens
		l.emitStep(ctx, &result, stepUsage)
		if err != nil {
			return l.fallback(ctx, req, result, "model_error")
		}
		if decision.action == "final" {
			text := strings.TrimSpace(decision.final)
			if text == "" {
				text = strings.TrimSpace(decision.args)
			}
			if text != "" {
				result.Text = text
				result.TextTruncated = decision.truncated
				return result
			}
			return l.fallback(ctx, req, result, "empty_final")
		}
		if decision.action == "" {
			if text := strings.TrimSpace(decision.final); text != "" {
				result.Text = text
				result.TextTruncated = decision.truncated
				return result
			}
			return l.fallback(ctx, req, result, "parse_error")
		}
		evidence, toolErr := l.tools.execute(ctx, decision.action, decision.args, req.Scope)
		result.Tools = append(result.Tools, decision.action)
		if toolErr != nil {
			result.Evidence = append(result.Evidence, Evidence{
				Tool: decision.action, Args: clip(strings.TrimSpace(decision.args), 100),
				Summary: "工具执行失败：" + toolErr.Error(), Verified: false,
			})
			continue
		}
		result.Evidence = append(result.Evidence, evidence)
	}
	return l.fallback(ctx, req, result, "steps")
}

func initialMessages(req Request) []reasoner.Message {
	messages := []reasoner.Message{{Role: "system", Content: req.System}}
	user := strings.TrimSpace(req.Context)
	if question := strings.TrimSpace(req.Question); question != "" {
		if user != "" {
			user += "\n\n"
		}
		user += "本次要处理：\n" + question
	}
	messages = append(messages, reasoner.Message{Role: "user", Content: user})
	return messages
}

type usage struct {
	PromptTokens     int
	CompletionTokens int
}

type decision struct {
	action    string
	args      string
	final     string
	truncated bool
}

func (l *Loop) next(ctx context.Context, req Request, evidence []Evidence) (decision, usage, StepUsage, error) {
	const maxTokens = 320
	prompt := l.jsonPrompt(req, evidence)
	callStart := time.Now()
	response, err := l.reasoner.Generate(ctx, reasoner.Request{
		System: req.System, User: prompt, Purpose: "tool_react",
		TraceID: req.TraceID, ContextID: req.ContextID, MaxTokens: maxTokens, Temperature: 0.2,
	})
	latency := response.Latency
	if latency <= 0 {
		latency = time.Since(callStart)
	}
	step := StepUsage{
		Purpose:   "tool_react",
		TraceID:   req.TraceID,
		ContextID: req.ContextID,
		Model:     response.Model,
		RequestID: response.RequestID,
		Usage:     response.EffectiveUsage(),
		Latency:   latency,
		OK:        err == nil,
		ErrorCode: reasonerErrorCode(err),
	}
	u := usage{PromptTokens: response.PromptTokens, CompletionTokens: response.CompletionTokens}
	if err != nil {
		return decision{}, u, step, err
	}
	truncated := reasoner.OutputTruncated(response.FinishReason, response.EffectiveUsage(), maxTokens)
	parsed, err := parseDecision(response.Text)
	if err != nil {
		text := strings.TrimSpace(response.Text)
		if text != "" && !looksJSON(text) {
			return decision{action: "final", final: text, truncated: truncated}, u, step, nil
		}
		return decision{}, u, step, err
	}
	parsed.truncated = truncated
	return parsed, u, step, nil
}

func (l *Loop) jsonPrompt(req Request, evidence []Evidence) string {
	var b strings.Builder
	if strings.TrimSpace(req.Context) != "" {
		b.WriteString(strings.TrimSpace(req.Context))
		b.WriteString("\n\n")
	}
	if req.Scope.ContextRequest.ToolSchemas == "" {
		b.WriteString("## 可用工具\n")
		b.WriteString(l.tools.Descriptions())
	}
	b.WriteString("\n## 问题\n")
	b.WriteString(strings.TrimSpace(req.Question))
	if len(evidence) > 0 {
		b.WriteString("\n\n## 已经查到\n")
		for _, item := range evidence {
			b.WriteString("- " + item.Tool + "：" + item.Summary + "\n")
		}
	}
	b.WriteString("\n只输出一行 JSON，不要 thought 字段，不要 Markdown：\n")
	b.WriteString(`{"action":"工具名或final","args":"工具参数","final":"action=final时的回复正文"}`)
	b.WriteString("\n不确定时直接 action=final；不要编造未查到的内容。")
	return b.String()
}

func parseDecision(raw string) (decision, error) {
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "```") {
		text = strings.TrimPrefix(text, "```")
		text = strings.TrimPrefix(text, "json")
		text = strings.TrimSuffix(strings.TrimSpace(text), "```")
	}
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return decision{}, errors.New("缺少 JSON 决策")
	}
	var parsed struct {
		Action string `json:"action"`
		Args   string `json:"args"`
		Final  string `json:"final"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &parsed); err != nil {
		return decision{}, err
	}
	parsed.Action = strings.TrimSpace(parsed.Action)
	if parsed.Action == "" {
		return decision{}, errors.New("缺少 action")
	}
	return decision{action: parsed.Action, args: parsed.Args, final: parsed.Final}, nil
}

func (l *Loop) fallback(ctx context.Context, req Request, result Result, reason string) Result {
	const maxTokens = 300
	result.Degraded = true
	result.Reason = reason
	var b strings.Builder
	b.WriteString(strings.TrimSpace(req.Context))
	b.WriteString("\n\n## 本次问题\n")
	b.WriteString(strings.TrimSpace(req.Question))
	if len(result.Evidence) > 0 {
		b.WriteString("\n\n## 已查证资料\n")
		for _, item := range result.Evidence {
			b.WriteString("- " + item.Tool + "：" + item.Summary + "\n")
		}
	}
	b.WriteString("\n只输出要发送的原话，不要解释工具过程，不要编造未查到的内容。")
	callStart := time.Now()
	response, err := l.reasoner.Generate(ctx, reasoner.Request{
		System: req.System, User: b.String(), Purpose: "tool_fallback",
		TraceID: req.TraceID, ContextID: req.ContextID, MaxTokens: maxTokens, Temperature: 0.7,
	})
	latency := response.Latency
	if latency <= 0 {
		latency = time.Since(callStart)
	}
	result.Steps++
	result.PromptTokens += response.PromptTokens
	result.CompletionTokens += response.CompletionTokens
	l.emitStep(ctx, &result, StepUsage{
		Purpose:   "tool_fallback",
		TraceID:   req.TraceID,
		ContextID: req.ContextID,
		Model:     response.Model,
		RequestID: response.RequestID,
		Usage:     response.EffectiveUsage(),
		Latency:   latency,
		OK:        err == nil,
		ErrorCode: reasonerErrorCode(err),
	})
	if err != nil {
		return result
	}
	result.Text = strings.TrimSpace(response.Text)
	result.TextTruncated = reasoner.OutputTruncated(response.FinishReason, response.EffectiveUsage(), maxTokens)
	return result
}

func reasonerErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var typed *reasoner.Error
	if errors.As(err, &typed) {
		return typed.ErrorCode()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "llm_error"
}

func looksJSON(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") || strings.HasPrefix(text, "```")
}

func clip(text string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(text) <= maxRunes {
		return text
	}
	return string([]rune(text)[:maxRunes]) + "…"
}

// SortedEvidence 返回按工具名稳定的证据副本。
func SortedEvidence(values []Evidence) []Evidence {
	out := append([]Evidence(nil), values...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Tool < out[j].Tool })
	return out
}
