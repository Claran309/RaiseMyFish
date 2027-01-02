// Package toolruntime 执行受预算约束的分级工具循环。
package toolruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/operator"
)

// Tier 表示工具循环档位。
type Tier string

const (
	// TierFast 快速档（默认 2 步）。
	TierFast Tier = "fast"
	// TierStrong 强检索档（默认 4 步）。
	TierStrong Tier = "strong"

	// FastMaxSteps 为快速档最大步数。
	FastMaxSteps = 2
	// StrongMaxSteps 为强检索档最大步数。
	StrongMaxSteps = 4

	// DefaultToolMaxRunes 为单次工具输出默认字符上限。
	DefaultToolMaxRunes = 500
	// DefaultDBToolTimeout 为单个 DB 只读检索工具默认超时。
	DefaultDBToolTimeout = 2 * time.Second
	// DefaultToolWallBudget 为单轮常规工具总墙钟预算默认上限。
	DefaultToolWallBudget = 4 * time.Second
)

// MaxStepsForTier 返回对应档位的默认步数上限。
func MaxStepsForTier(tier Tier) int {
	switch tier {
	case TierFast:
		return FastMaxSteps
	case TierStrong:
		return StrongMaxSteps
	default:
		return StrongMaxSteps
	}
}

var errToolWallBudgetExceeded = errors.New("单轮工具总墙钟预算耗尽")

// Scope 是本轮工具查询的隐私边界。
type Scope struct {
	Reviewed       bool
	tainted        bool
	ContextRequest corecontext.Request
	ThreadID       string
	ActorID        string
	SelfID         string
	Topic          string
}

// Output 是工具结果进入下一轮 prompt 的最小载荷。
type Output struct {
	reminder bool
	Summary  string
	SourceID string
	Verified bool
	Empty    bool
}

// Tool 是一个受风险策略约束的工具。
type Tool struct {
	Name             string
	Description      string
	Parameters       json.RawMessage
	Risk             policy.Risk
	MaxRunes         int
	Timeout          time.Duration
	ExemptWallBudget bool
	Run              func(context.Context, string, Scope) (Output, error)
}

// Registry 是稳定顺序的工具集合。
type Registry struct {
	gateway *operator.ToolGateway
	breaker *CircuitBreaker
	tools   map[string]Tool
	order   []string
}

// NewRegistry 校验工具名、风险和回调。
func NewRegistry(tools ...Tool) (*Registry, error) {
	registry := &Registry{breaker: NewCircuitBreaker(nil), tools: map[string]Tool{}}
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
		tool.Parameters = append(json.RawMessage(nil), tool.Parameters...)
		registry.tools[tool.Name] = tool
		registry.order = append(registry.order, tool.Name)
	}
	sort.Strings(registry.order)
	return registry, nil
}

// Names 返回名称顺序。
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

// ToolDefinitions 返回与 native 调用一致的固定工具定义快照。
func (l *Loop) ToolDefinitions() []reasoner.ToolDefinition {
	if l == nil || l.tools == nil {
		return nil
	}
	return l.tools.Definitions()
}

// SchemaText 使用与原生调用相同的名称顺序与参数定义。
func (l *Loop) SchemaText() string {
	if l == nil || l.tools == nil {
		return ""
	}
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
		params := append(json.RawMessage(nil), tool.Parameters...)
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

func (r *Registry) execute(ctx context.Context, name, args string, scope Scope, tracker *toolBudgetTracker) (Evidence, error) {
	if err := validateArgumentSize(args); err != nil {
		slog.WarnContext(ctx, "tool_arguments_rejected", "reason", "too_large", "bytes", len(args), "limit", maxArgumentBytes)
		return Evidence{}, err
	}
	tool, ok := r.tools[strings.TrimSpace(name)]
	if !ok {
		return Evidence{}, fmt.Errorf("未知工具：%s", name)
	}
	if tool.Risk == operator.RiskWriteLocal && (!operator.DecideTool(policy.DefaultToolPolicy(), tool.Risk, scope.call(tool.Name, args)).Allowed || scope.tainted) {
		return Evidence{}, errors.New("本地写入未授权或来源不可信")
	}
	// 旧记忆和观众档案仓储只接收事件受众，工具边界必须另外核对长期授权。
	if a := scope.ContextRequest.Audience; a.Private && (tool.Name == "memory_search" || tool.Name == "viewer_profile") {
		mismatched := a.ThreadID == "" || a.ThreadID != scope.ThreadID || a.ThreadID != scope.ContextRequest.ThreadID ||
			a.ActorID == "" || a.ActorID != scope.ActorID
		if !scope.ContextRequest.PrivateMemoryAuthorized || mismatched {
			return Evidence{}, errors.New("私密资料未授权")
		}
	}
	if tool.Name == "viewer_profile" {
		if _, err := ViewerTarget(args, scope); err != nil {
			return Evidence{}, err
		}
	}
	callTimeout := tool.Timeout
	trackWall := false
	if tracker != nil && tracker.shouldEnforce(tool.ExemptWallBudget) {
		rem := tracker.remaining()
		if rem <= 0 {
			return Evidence{}, errToolWallBudgetExceeded
		}
		if rem < callTimeout {
			callTimeout = rem
		}
		trackWall = true
	}
	runCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	state := r.breaker.begin(tool.Name)
	if state == nil {
		return Evidence{}, errors.New("工具暂不可用，请直接基于已有信息回复")
	}
	start := time.Now()
	failed := true
	defer func() { r.breaker.finish(tool.Name, state, failed) }()
	output, err := r.invoke(runCtx, tool, strings.TrimSpace(args), scope)
	if err == nil && (tool.Risk != operator.RiskWriteLocal || !output.Verified || output.SourceID == "") {
		err = runCtx.Err()
	}
	var invalid parameterError
	failed = err != nil && !errors.As(err, &invalid)
	var summary string
	if err == nil {
		var store SpillStore
		if tracker != nil {
			store = tracker.spill
		}
		if tool.Risk == policy.RiskRead && strings.TrimSpace(output.Summary) != "" {
			open, close := referenceBoundary(&tool)
			if tool.MaxRunes <= 0 {
				return Evidence{}, errors.New("工具资料边界预算不足")
			}
			summary = open + cleanReference(summarize(runCtx, scope, tool, output.Summary, store)) + close
		} else {
			summary = output.Summary
		}
	}
	if trackWall {
		tracker.add(time.Since(start))
		if err != nil && errors.Is(err, context.DeadlineExceeded) && tracker.remaining() <= 0 {
			return Evidence{}, errToolWallBudgetExceeded
		}
	}
	if err != nil {
		return Evidence{}, err
	}
	isEmpty := output.Empty || strings.TrimSpace(output.Summary) == ""

	if summary == "" {
		summary = "没有查到相关内容"
	}
	turn := ""
	if tool.Risk == operator.RiskWriteLocal {
		turn = scope.ContextRequest.SnapshotID
	}
	if tool.Risk != policy.RiskRead {
		args = ""
	}
	return Evidence{writeTurn: turn, reminder: output.reminder,
		Tool: tool.Name, Args: clip(strings.TrimSpace(args), 100),
		Summary: summary, SourceID: output.SourceID, Verified: output.Verified, Empty: isEmpty,
	}, nil
}

// Evidence 是工具查证结果；失败工具不会进入 Evidence。
type Evidence struct {
	reminder  bool
	writeTurn string
	Tool      string
	Args      string
	Summary   string
	SourceID  string
	Verified  bool
	Empty     bool
}

// Request 是一次工具循环输入。
type Request struct {
	Images         *reasoner.TurnImages
	System         string
	Context        string
	Question       string
	TraceID        string
	ContextID      string
	Scope          Scope
	Tier           Tier
	MaxSteps       int
	MaxTokens      int
	ToolWallBudget time.Duration
	PromptPlan     *corecontext.FourZonePrompt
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
	searchFailed       bool
	Text               string
	TextTruncated      bool
	Evidence           []Evidence
	Tools              []string
	Steps              int
	ToolCalls          int
	EffectiveToolCalls int
	NoProgressTripped  bool
	Degraded           bool
	Reason             string
	LastErr            error
	PromptTokens       int
	CompletionTokens   int
	StepUsages         []StepUsage
}

// Loop 执行 native tool calling，失败则使用 JSON ReAct fallback。
type Loop struct {
	spill            SpillStore
	replyTemperature float64
	reasoner         reasoner.Reasoner
	tools            *Registry
	maxSteps         int
	timeout          time.Duration
	toolWallBudget   time.Duration
	onStep           func(context.Context, StepUsage)
}

// SetReplyTemperature 在启动前配置正文温度。未设置时沿用原有单次混合生成方式。
func (l *Loop) SetReplyTemperature(temp float64) {
	if l != nil {
		l.replyTemperature = temp
	}
}

// SetToolWallBudget 设置单轮常规只读工具总墙钟预算。
func (l *Loop) SetToolWallBudget(d time.Duration) {
	if l == nil {
		return
	}
	if d > 0 {
		l.toolWallBudget = d
	}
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
		maxSteps = StrongMaxSteps
	}
	if maxSteps > 6 {
		maxSteps = 6
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &Loop{
		reasoner:       r,
		tools:          tools,
		maxSteps:       maxSteps,
		timeout:        timeout,
		toolWallBudget: DefaultToolWallBudget,
	}, nil
}

func (l *Loop) effectiveMaxSteps(req Request) int {
	limit := MaxStepsForTier(req.Tier)
	if req.Tier == "" {
		limit = l.maxSteps
	}
	if req.MaxSteps > 0 {
		limit = req.MaxSteps
	}
	return max(1, min(limit, l.maxSteps))
}

func (l *Loop) newBudgetTracker(req Request) *toolBudgetTracker {
	budget := l.toolWallBudget
	if req.ToolWallBudget > 0 {
		budget = req.ToolWallBudget
	}
	if budget <= 0 {
		budget = DefaultToolWallBudget
	}
	return &toolBudgetTracker{budget: budget, spill: l.spill}
}

type toolBudgetTracker struct {
	spill   SpillStore
	budget  time.Duration
	elapsed time.Duration
}

func (t *toolBudgetTracker) shouldEnforce(exempt bool) bool {
	if t == nil || t.budget <= 0 || exempt {
		return false
	}
	return true
}

func (t *toolBudgetTracker) remaining() time.Duration {
	if t == nil {
		return 0
	}
	return t.budget - t.elapsed
}

func (t *toolBudgetTracker) add(d time.Duration) {
	if t != nil && d > 0 {
		t.elapsed += d
	}
}

type noProgressGuard struct {
	failed                map[string]bool
	seen                  map[string]struct{}
	consecutiveEmptyOrErr int
}

func newNoProgressGuard() *noProgressGuard {
	return &noProgressGuard{failed: map[string]bool{}, seen: make(map[string]struct{})}
}

func toolKey(name, args string) string {
	if len(args) > maxArgumentBytes {
		return strings.TrimSpace(name) + "\x00oversize"
	}
	return strings.TrimSpace(name) + "\x00" + normalizeToolArgs(args)
}

// checkDuplicate 检查规范化后的 (tool_name, normalized_args) 是否重复；未重复则登记。
func (g *noProgressGuard) checkDuplicate(toolName, args string) bool {
	if len(args) > maxArgumentBytes {
		return false
	}
	key := toolKey(toolName, args)
	if _, exists := g.seen[key]; exists {
		return true
	}
	g.seen[key] = struct{}{}
	return false
}

// recordOutcome 记录本次工具调用是否为空结果或失败；连续 2 次触发无进展熔断。
func (g *noProgressGuard) recordOutcome(emptyOrErr bool) bool {
	if emptyOrErr {
		g.consecutiveEmptyOrErr++
		return g.consecutiveEmptyOrErr >= 2
	}
	g.consecutiveEmptyOrErr = 0
	return false
}

func normalizeToolArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		normalized := normalizeJSONValue(parsed)
		if encoded, err := json.Marshal(normalized); err == nil {
			return string(encoded)
		}
	}
	return collapseWhitespace(trimmed)
}

func normalizeJSONValue(v any) any {
	switch typed := v.(type) {
	case string:
		return collapseWhitespace(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = normalizeJSONValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, item := range typed {
			out[strings.TrimSpace(k)] = normalizeJSONValue(item)
		}
		return out
	default:
		return v
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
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
		nativeResult, done := l.runNative(runCtx, req, native, result)
		result = nativeResult
		if done {
			return result
		}
	}
	return l.runJSON(runCtx, req, result)
}

func (l *Loop) runNative(ctx context.Context, req Request, native reasoner.ToolReasoner, result Result) (Result, bool) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 300
	}
	messages, breakpoints := initialMessagesWithPlan(req)
	for i := range messages {
		messages[i].ReasoningContent = ""
	}
	systemPrompt := effectiveSystemPrompt(req)
	maxSteps := l.effectiveMaxSteps(req)
	maxCalls := maxSteps * 4
	calls := 0
	guard := newNoProgressGuard()
	tracker := l.newBudgetTracker(req)
	nativeTemp := l.replyTemperature
	if nativeTemp <= 0 {
		nativeTemp = 0.3
	}

	for step := 0; step < maxSteps; step++ {
		callStart := time.Now()
		defs := l.tools.Definitions()
		payload, _ := json.Marshal([]any{messages, defs})
		nativeReq := reasoner.ToolRequest{EstimatedPromptTokens: corecontext.EstimateTokens(string(payload)),
			DisableThinking: req.Tier == TierFast,
			System:          systemPrompt, Context: req.Context, Question: req.Question,
			Messages: req.Images.Attach(messages), CacheBreakpoints: breakpoints, Tools: defs,
			MaxTokens: maxTokens, Temperature: nativeTemp, TraceID: req.TraceID, ContextID: req.ContextID,
		}
		response, err := native.GenerateTools(ctx, nativeReq)
		if ctx.Err() == nil && req.Images.Reject(err) {
			nativeReq.Messages = messages
			response, err = native.GenerateTools(ctx, nativeReq)
		}
		latency := response.Latency
		if latency <= 0 {
			latency = time.Since(callStart)
		}
		result.Steps++
		result.PromptTokens += response.PromptTokens
		result.CompletionTokens += response.CompletionTokens
		purpose := stepPurpose("tool_loop", req.Tier)
		if req.Tier == TierFast && step == 0 && len(response.Calls) == 0 {
			purpose = "reply_fast"
		}
		l.emitStep(ctx, &result, StepUsage{
			Purpose:   purpose,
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
			result.LastErr = err
			if reasoner.BillingOrAuthStatus(err) != 0 {
				result.Reason = "upstream_failure"
				return result, true
			}
			// 上游故障由 Worker 决定降档或重试，避免换协议重复请求故障模型。
			var upstream *reasoner.Error
			if (req.Tier == TierFast || req.Tier == TierStrong) &&
				(errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &upstream) &&
					(upstream.Code == "timeout" || strings.HasPrefix(upstream.Code, "http_5")))) {
				result.Reason = "upstream_failure"
				return result, true
			}
			if step == 0 && len(result.Tools) == 0 {
				result.Degraded = true
				result.Reason = "native_fallback"
				return result, false
			}
			return l.fallback(ctx, req, result, "native_error"), true
		}
		if len(response.Calls) == 0 {
			result.Text = cognition.StripThinking(response.Text)
			if cognition.HasToolFragment(result.Text) {
				result.Text = ""
				return l.fallback(ctx, req, result, "parse_error"), true
			}
			result.TextTruncated = reasoner.OutputTruncated(response.FinishReason, response.EffectiveUsage(), maxTokens)
			if result.Text == "" {
				if step == 0 && len(result.Tools) == 0 {
					result.Degraded = true
					result.Reason = "empty_final"
					return result, false
				}
				return l.fallback(ctx, req, result, "empty_final"), true
			}
			result.LastErr = nil
			return result, true
		}
		batch := append([]reasoner.ToolCall(nil), response.Calls...)
		if len(batch) > maxCalls-calls {
			return l.fallback(ctx, req, result, "tool_calls_budget"), true
		}
		for i := range batch {
			call := &batch[i]
			if guard.checkDuplicate(call.Name, call.Arguments) {
				result.NoProgressTripped = true
				return l.fallback(ctx, req, result, "duplicate_tool_call"), true
			}
		}
		for i := range batch {
			call := &batch[i]
			calls++
			if strings.TrimSpace(call.ID) == "" {
				call.ID = fmt.Sprintf("call-%d-%d", step+1, calls)
			}
			result.Tools = append(result.Tools, call.Name)
			result.ToolCalls++
		}
		messages = append(messages, reasoner.Message{Role: "assistant", Content: cognition.StripThinking(response.Text), ReasoningContent: response.ReasoningContent, ToolCalls: batch})
		outcomes := l.executeStep(ctx, batch, req.Scope, tracker)
		allEmpty := true
		spin := false
		overBudget := false
		for i, call := range batch {
			output, toolErr := outcomes[i].evidence, outcomes[i].err
			if errors.Is(toolErr, errToolWallBudgetExceeded) {
				overBudget = true
			}
			content := ""
			var emptyOrErr bool
			if toolErr != nil {
				emptyOrErr = true
				content = toolFailureText(toolErr)
				if strings.TrimSpace(call.Name) == "web_search" {
					result.searchFailed = true
				}
			} else {
				emptyOrErr = output.Empty
				if !output.Empty {
					result.EffectiveToolCalls++
				}
				if l.tools.tools[strings.TrimSpace(call.Name)].Risk == policy.RiskRead {
					req.Scope.tainted = true
				}
				result.Evidence = append(result.Evidence, output)
				content = fmt.Sprintf("工具 %s 结果：\n%s", call.Name, output.Summary)
			}
			// 错误去重使用原始大小分类，后续模型历史仅保留占位对象。
			if len(call.Arguments) > maxArgumentBytes {
				batch[i].Arguments = "{}"
			}
			if guard.repeatedFailure(call.Name, call.Arguments, toolErr != nil) {
				spin = true
			}
			allEmpty = allEmpty && emptyOrErr
			messages = append(messages, reasoner.Message{
				Role: "tool", ToolCallID: call.ID, Content: clip(content, 1200),
			})
		}
		if overBudget {
			return l.fallback(ctx, req, result, "tool_wall_budget"), true
		}
		// 同批全部结果均已收集，单个工具失败不能抹掉其余成功证据。
		if spin || guard.recordOutcome(allEmpty) {
			result.NoProgressTripped = true
			return l.fallback(ctx, req, result, "no_progress_empty"), true
		}
	}
	return l.fallback(ctx, req, result, "native_steps"), true
}

func (l *Loop) runJSON(ctx context.Context, req Request, result Result) Result {
	maxSteps := l.effectiveMaxSteps(req)
	guard := newNoProgressGuard()
	tracker := l.newBudgetTracker(req)

	for step := 0; step < maxSteps; step++ {
		decision, u, stepUsage, err := l.next(ctx, req, result.Evidence)
		result.Steps++
		result.PromptTokens += u.PromptTokens
		result.CompletionTokens += u.CompletionTokens
		l.emitStep(ctx, &result, stepUsage)
		if err != nil {
			result.LastErr = err
			if reasoner.BillingOrAuthStatus(err) != 0 {
				result.Reason = "upstream_failure"
				return result
			}
			return l.fallback(ctx, req, result, "model_error")
		}
		if decision.action == "final" {
			if l.replyTemperature > 0 {
				return l.generateReply(ctx, req, result)
			}
			text := strings.TrimSpace(decision.final)
			if text == "" {
				text = strings.TrimSpace(decision.args)
			}
			text = cognition.StripThinking(text)
			if text != "" && !cognition.HasToolFragment(text) {
				result.Text = text
				result.TextTruncated = decision.truncated
				result.LastErr = nil
				return result
			}
			return l.fallback(ctx, req, result, "empty_final")
		}
		if decision.action == "" {
			if text := strings.TrimSpace(decision.final); text != "" {
				result.Text = text
				result.TextTruncated = decision.truncated
				result.LastErr = nil
				return result
			}
			return l.fallback(ctx, req, result, "parse_error")
		}
		if guard.checkDuplicate(decision.action, decision.args) {
			result.NoProgressTripped = true
			return l.fallback(ctx, req, result, "duplicate_tool_call")
		}
		result.ToolCalls++
		evidence, toolErr := l.tools.execute(ctx, decision.action, decision.args, req.Scope, tracker)
		if toolErr == nil && l.tools.tools[strings.TrimSpace(decision.action)].Risk == policy.RiskRead {
			req.Scope.tainted = true
		}
		result.Tools = append(result.Tools, decision.action)
		if errors.Is(toolErr, errToolWallBudgetExceeded) {
			return l.fallback(ctx, req, result, "tool_wall_budget")
		}
		if toolErr != nil {
			result.Evidence = append(result.Evidence, Evidence{
				Tool:    decision.action,
				Summary: toolFailureText(toolErr), Verified: false, Empty: true,
			})
			if guard.repeatedFailure(decision.action, decision.args, true) || guard.recordOutcome(true) {
				result.NoProgressTripped = true
				return l.fallback(ctx, req, result, "no_progress_empty")
			}
			continue
		}
		if !evidence.Empty {
			result.EffectiveToolCalls++
		}
		result.Evidence = append(result.Evidence, evidence)
		if guard.recordOutcome(evidence.Empty) {
			result.NoProgressTripped = true
			return l.fallback(ctx, req, result, "no_progress_empty")
		}
	}
	return l.fallback(ctx, req, result, "steps")
}

func effectiveSystemPrompt(req Request) string {
	if req.PromptPlan != nil && req.PromptPlan.UseFourZone() {
		return req.PromptPlan.Zone1System(req.System)
	}
	return req.System
}

func initialMessagesWithPlan(req Request) ([]reasoner.Message, []int) {
	if req.PromptPlan != nil && req.PromptPlan.UseFourZone() {
		task := ""
		if question := strings.TrimSpace(req.Question); question != "" {
			task = "本次要处理：\n" + question
		}
		return req.PromptPlan.BuildMessages(req.System, task)
	}
	return initialMessages(req), nil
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
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 320
	}
	purpose := stepPurpose("tool_react", req.Tier)
	modelReq := reasoner.Request{
		DisableThinking: req.Tier == TierFast,
		System:          req.System, User: l.jsonPrompt(req, evidence), Purpose: "tool_react",
		TraceID: req.TraceID, ContextID: req.ContextID, MaxTokens: maxTokens, Temperature: 0.3,
	}
	if req.PromptPlan != nil && req.PromptPlan.UseFourZone() {
		task := l.jsonTaskPrompt(req, evidence)
		msgs, breakpoints := req.PromptPlan.BuildMessages(req.System, task)
		modelReq.System = req.PromptPlan.Zone1System(req.System)
		modelReq.User = req.PromptPlan.BuildFlatUserPrompt(task)
		modelReq.Messages = msgs
		modelReq.CacheBreakpoints = breakpoints
	}
	callStart := time.Now()
	modelReq.EstimatedPromptTokens = corecontext.EstimateTokens(modelReq.System + modelReq.User)
	response, err := req.Images.Generate(ctx, l.reasoner, modelReq)
	latency := response.Latency
	if latency <= 0 {
		latency = time.Since(callStart)
	}
	step := StepUsage{
		Purpose:   purpose,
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
	response.Text = cognition.StripThinking(response.Text)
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
	b.WriteString(l.jsonTaskPrompt(req, evidence))
	return b.String()
}

func (l *Loop) jsonTaskPrompt(req Request, evidence []Evidence) string {
	var b strings.Builder
	if req.Scope.ContextRequest.ToolSchemas == "" {
		b.WriteString("## 可用工具\n")
		b.WriteString(l.tools.Descriptions())
		b.WriteByte('\n')
	}
	b.WriteString("## 问题\n")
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
	if l.replyTemperature > 0 {
		b.WriteString("本步仅规划工具，结束时设置 action=final 且 final 留空。")
	}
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
		Action string          `json:"action"`
		Args   json.RawMessage `json:"args"`
		Final  string          `json:"final"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &parsed); err != nil {
		return decision{}, err
	}
	parsed.Action = strings.TrimSpace(parsed.Action)
	if parsed.Action == "" {
		return decision{}, errors.New("缺少 action")
	}
	args := string(parsed.Args)
	if len(args) <= maxArgumentBytes && strings.HasPrefix(args, "\"") {
		if err := json.Unmarshal(parsed.Args, &args); err != nil {
			return decision{}, err
		}
	}
	return decision{action: parsed.Action, args: args, final: parsed.Final}, nil
}

func (l *Loop) fallback(ctx context.Context, req Request, result Result, reason string) Result {
	result.Degraded = true
	result.Reason = reason
	return l.generateReply(ctx, req, result)
}

func (l *Loop) generateReply(ctx context.Context, req Request, result Result) Result {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 300
	}
	temp := l.replyTemperature
	if temp <= 0 {
		temp = 0.7
	}
	base := "reply"
	if result.Degraded {
		base = "tool_fallback"
	}
	task := fallbackTaskPrompt(req, result.Evidence)
	if result.searchFailed {
		task += "\n本轮搜索失败，该次请求未核验任何新资料。引用历史信息必须注明来源和时效，不得冒充本轮搜索结果。"
	}
	purpose := stepPurpose(base, req.Tier)
	modelReq := reasoner.Request{
		DisableThinking: req.Tier == TierFast,
		System:          req.System, User: strings.TrimSpace(req.Context) + "\n\n" + task, Purpose: base,
		TraceID: req.TraceID, ContextID: req.ContextID, MaxTokens: maxTokens, Temperature: temp,
	}
	if req.PromptPlan != nil && req.PromptPlan.UseFourZone() {
		msgs, breakpoints := req.PromptPlan.BuildMessages(req.System, task)
		modelReq.System = req.PromptPlan.Zone1System(req.System)
		modelReq.User = req.PromptPlan.BuildFlatUserPrompt(task)
		modelReq.Messages = msgs
		modelReq.CacheBreakpoints = breakpoints
	}
	callStart := time.Now()
	modelReq.EstimatedPromptTokens = corecontext.EstimateTokens(modelReq.System + modelReq.User)
	response, err := req.Images.Generate(ctx, l.reasoner, modelReq)
	latency := response.Latency
	if latency <= 0 {
		latency = time.Since(callStart)
	}
	result.Steps++
	result.PromptTokens += response.PromptTokens
	result.CompletionTokens += response.CompletionTokens
	l.emitStep(ctx, &result, StepUsage{
		Purpose:   purpose,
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
		result.LastErr = err
		return result
	}
	result.Text = cognition.StripThinking(response.Text)
	if cognition.HasToolFragment(result.Text) {
		result.Text = ""
		result.LastErr = errors.New("正文包含工具协议片段")
		return result
	}
	result.TextTruncated = reasoner.OutputTruncated(response.FinishReason, response.EffectiveUsage(), maxTokens)
	if result.Text != "" {
		result.LastErr = nil
	}
	return result
}

func fallbackTaskPrompt(req Request, evidence []Evidence) string {
	var b strings.Builder
	b.WriteString("## 本次问题\n")
	b.WriteString(strings.TrimSpace(req.Question))
	if len(evidence) > 0 {
		b.WriteString("\n\n## 已查证资料\n")
		for _, item := range evidence {
			b.WriteString("- " + item.Tool + "：" + item.Summary + "\n")
		}
	}
	b.WriteString("\n只输出要发送的原话，不要解释工具过程，不要编造未查到的内容。")
	return b.String()
}

func stepPurpose(base string, tier Tier) string {
	switch tier {
	case TierFast:
		switch base {
		case "tool_loop":
			return "tool_fast"
		case "tool_react":
			return "tool_react_fast"
		case "tool_fallback":
			return "tool_fallback_fast"
		}
	case TierStrong:
		switch base {
		case "tool_loop":
			return "tool_strong"
		case "tool_react":
			return "tool_react_strong"
		case "tool_fallback":
			return "tool_fallback_strong"
		}
	}
	return base
}

func toolFailureText(err error) string {
	var invalid parameterError
	if errors.As(err, &invalid) {
		return invalid.Error()
	}
	return "工具执行失败：" + err.Error()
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
	return cognition.HasToolFragment(text) || strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") || strings.HasPrefix(text, "```")
}

func clip(text string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(text) <= maxRunes {
		return text
	}
	if maxRunes == 1 {
		return string([]rune(text)[:1])
	}
	return string([]rune(text)[:maxRunes-1]) + "…"
}

// SortedEvidence 返回按工具名稳定的证据副本。
func SortedEvidence(values []Evidence) []Evidence {
	out := append([]Evidence(nil), values...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Tool < out[j].Tool })
	return out
}
