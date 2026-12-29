package operator

import (
	"RaiseMyFish/internal/core/event"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/obs"
)

// ToolExecutor 是受管能力实现；不得读取或输出凭据。
type ToolExecutor func(context.Context, string) (string, error)

// Tool 是注册到网关的能力。
type Tool struct {
	Name     string
	Risk     policy.Risk
	Timeout  time.Duration
	Executor ToolExecutor
}

// ToolCall 是一次工具调用。
type ToolCall struct {
	// 来自可信调用方，不从模型参数解码。
	Private, Authorized, Reviewed bool
	Tool                          string
	Actor                         string
	Payload                       string
	IdempotencyKey                string
	Channel                       string
	ThreadID                      string
}

// ToolResult 是工具调用结果。
type ToolResult struct {
	Status     string `json:"status"`
	Output     string `json:"output,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	Code       string `json:"code,omitempty"`
}

// ToolGateway 负责风险等级、审批、限频、审计与幂等。
type ToolGateway struct {
	mu           sync.Mutex
	policy       policy.ToolPolicy
	tools        map[string]Tool
	pending      map[string]pendingTool
	results      map[string]ToolResult
	localPending map[string]chan struct{}
	store        Store
	audit        obs.AuditStore
	now          func() time.Time
}

type pendingTool struct {
	call       ToolCall
	approvalID string
	createdAt  time.Time
}

// NewToolGateway 构造工具网关。
func NewToolGateway(p policy.ToolPolicy, store Store, audit obs.AuditStore, now func() time.Time) *ToolGateway {
	if now == nil {
		now = time.Now
	}
	return &ToolGateway{
		policy: p, tools: map[string]Tool{}, pending: map[string]pendingTool{}, results: map[string]ToolResult{}, localPending: make(map[string]chan struct{}),
		store: store, audit: audit, now: now,
	}
}

// Register 注册工具；空名/空执行器/重复注册都失败。
func (g *ToolGateway) Register(tool Tool) error {
	tool.Name = strings.TrimSpace(tool.Name)
	if tool.Name == "" || tool.Executor == nil {
		return errors.New("工具名与执行器不能为空")
	}
	if tool.Timeout <= 0 {
		tool.Timeout = 15 * time.Second
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, exists := g.tools[tool.Name]; exists {
		return fmt.Errorf("工具 %s 已注册", tool.Name)
	}
	g.tools[tool.Name] = tool
	return nil
}

const RiskWriteLocal policy.Risk = "write_local"

// DecideTool 将不可绕过的本地写隔离和外发审批置于普通白名单之前。
func DecideTool(p policy.ToolPolicy, risk policy.Risk, c ToolCall) policy.ToolDecision {
	switch risk {
	case RiskWriteLocal:
		private := c.Private && (c.Channel == "dm" || c.Channel == "qq" && strings.Contains(c.ThreadID, ":private:"))
		if len(p.Whitelist) > 0 && !p.Whitelist[c.Tool] {
			return policy.ToolDecision{Code: "local_denied"}
		}
		if c.Authorized && strings.TrimSpace(c.Actor) != "" && strings.TrimSpace(c.ThreadID) != "" && !strings.Contains(strings.ToLower(c.ThreadID), ":group:") && (private || c.Reviewed && c.Channel == "operator") {
			return policy.ToolDecision{Allowed: true, Code: "local_authorized"}
		}
		return policy.ToolDecision{Code: "local_denied"}
	case policy.RiskExternal:
		return policy.ToolDecision{RequiresApproval: true, Code: "external_needs_approval"}
	}
	return p.Decide(policy.ToolRequest{Tool: c.Tool, Risk: risk, Channel: event.Channel(c.Channel), Summary: c.Payload, ThreadID: c.ThreadID, IdempotencyKey: c.IdempotencyKey})
}

// RequestExternal 只允许转交已在主人网关登记的外发能力。
func (g *ToolGateway) RequestExternal(ctx context.Context, c ToolCall) (ToolResult, error) {
	g.mu.Lock()
	tool := g.tools[c.Tool]
	g.mu.Unlock()
	if tool.Risk != policy.RiskExternal {
		return ToolResult{}, errors.New("未登记的外部能力")
	}
	return g.Execute(ctx, c)
}

// Execute 根据策略执行或挂起审批。
func (g *ToolGateway) Execute(ctx context.Context, call ToolCall) (ToolResult, error) {
	call.Tool = strings.TrimSpace(call.Tool)
	call.Actor = strings.TrimSpace(call.Actor)
	call.IdempotencyKey = strings.TrimSpace(call.IdempotencyKey)
	if call.Tool == "" || call.Actor == "" {
		return ToolResult{}, errors.New("工具调用缺少工具名或操作者")
	}
	g.mu.Lock()
	tool, ok := g.tools[call.Tool]
	if !ok {
		g.mu.Unlock()
		return ToolResult{}, fmt.Errorf("未知工具 %s", call.Tool)
	}
	g.mu.Unlock()
	return g.execute(ctx, tool, call)
}

// ExecuteLocal 只在本次调用持有闭包，不向全局工具表注册携带私聊上下文的执行器。
func (g *ToolGateway) ExecuteLocal(ctx context.Context, call ToolCall, fn func(context.Context) (string, error)) (ToolResult, error) {
	call.Tool = strings.TrimSpace(call.Tool)
	call.Actor = strings.TrimSpace(call.Actor)
	if fn == nil || call.Tool == "" {
		return ToolResult{Status: "denied", Code: "local_denied"}, nil
	}
	tool := Tool{Name: call.Tool, Risk: RiskWriteLocal, Timeout: 15 * time.Second, Executor: func(ctx context.Context, _ string) (string, error) { return fn(ctx) }}
	return g.execute(ctx, tool, call)
}

func (g *ToolGateway) execute(ctx context.Context, tool Tool, call ToolCall) (ToolResult, error) {
	decision := DecideTool(g.policy, tool.Risk, call)
	if tool.Risk == RiskWriteLocal && (!decision.Allowed || g.audit == nil) {
		return ToolResult{Status: "denied", Code: "local_denied"}, nil
	}
	if call.IdempotencyKey != "" {
		call.IdempotencyKey = fmt.Sprintf("%q/%q/%q/%q/%q", call.Tool, call.Actor, call.Channel, call.ThreadID, call.IdempotencyKey)
		key := call.IdempotencyKey
		if tool.Risk == RiskWriteLocal {
			key = "local/" + key
			call.IdempotencyKey = key
		}
		for {
			g.mu.Lock()
			if result, done := g.results[key]; done {
				g.mu.Unlock()
				return result, nil
			}
			if tool.Risk != RiskWriteLocal {
				g.mu.Unlock()
				break
			}
			if pending := g.localPending[key]; pending != nil {
				g.mu.Unlock()
				select {
				case <-ctx.Done():
					return ToolResult{}, ctx.Err()
				case <-pending:
					continue
				}
			}
			pending := make(chan struct{})
			g.localPending[key] = pending
			g.mu.Unlock()
			defer func() { g.mu.Lock(); delete(g.localPending, key); close(pending); g.mu.Unlock() }()
			break
		}
	}

	if tool.Risk == RiskWriteLocal {
		if err := g.appendAudit(ctx, call.Actor, "tool_authorized", tool.Name, decision.Code); err != nil {
			return ToolResult{}, err
		}
	}
	if !decision.Allowed {
		if !strings.Contains(decision.Code, "approval") {
			_ = g.appendAudit(ctx, call.Actor, "tool_denied", tool.Name, decision.Code)
			return ToolResult{Status: "denied", Code: decision.Code}, nil
		}
		return g.requestApproval(ctx, tool, call, decision)
	}
	return g.run(ctx, tool, call)
}

func (g *ToolGateway) requestApproval(ctx context.Context, tool Tool, call ToolCall, decision policy.ToolDecision) (ToolResult, error) {
	now := g.now().UTC()
	approval := Approval{
		ID: "tool-approval-" + rand.Text(), ActionID: "tool:" + tool.Name,
		Status: "pending", RequestedAt: now, Reason: decision.Code,
	}
	if g.store != nil {
		if err := g.store.SaveApproval(ctx, approval); err != nil {
			return ToolResult{}, err
		}
	}
	g.mu.Lock()
	g.pending[approval.ID] = pendingTool{call: call, approvalID: approval.ID, createdAt: now}
	g.mu.Unlock()
	_ = g.appendAudit(ctx, call.Actor, "tool_approval_requested", tool.Name, decision.Code)
	return ToolResult{Status: "approval_required", ApprovalID: approval.ID, Code: decision.Code}, nil
}

// Approve 批准并执行挂起工具。
func (g *ToolGateway) Approve(ctx context.Context, approvalID, actor string) (ToolResult, error) {
	g.mu.Lock()
	pending, ok := g.pending[approvalID]
	if ok {
		delete(g.pending, approvalID)
	}
	g.mu.Unlock()
	if !ok {
		return ToolResult{}, ErrNotFound
	}
	now := g.now().UTC()
	approval := Approval{
		ID: approvalID, ActionID: "tool:" + pending.call.Tool, Status: "approved",
		RequestedAt: pending.createdAt, DecidedAt: &now, DecidedBy: actor,
	}
	if g.store != nil {
		if err := g.store.SaveApproval(ctx, approval); err != nil {
			return ToolResult{}, err
		}
	}
	_ = g.appendAudit(ctx, actor, "tool_approved", pending.call.Tool, "approved")
	g.mu.Lock()
	tool, ok := g.tools[pending.call.Tool]
	g.mu.Unlock()
	if !ok {
		return ToolResult{}, fmt.Errorf("工具 %s 已不存在", pending.call.Tool)
	}
	return g.run(ctx, tool, pending.call)
}

// Reject 拒绝挂起工具。
func (g *ToolGateway) Reject(ctx context.Context, approvalID, actor, reason string) error {
	g.mu.Lock()
	pending, ok := g.pending[approvalID]
	if ok {
		delete(g.pending, approvalID)
	}
	g.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	now := g.now().UTC()
	if g.store != nil {
		if err := g.store.SaveApproval(ctx, Approval{
			ID: approvalID, ActionID: "tool:" + pending.call.Tool, Status: "rejected",
			RequestedAt: pending.createdAt, DecidedAt: &now, DecidedBy: actor, Reason: reason,
		}); err != nil {
			return err
		}
	}
	return g.appendAudit(ctx, actor, "tool_rejected", pending.call.Tool, reason)
}

func (g *ToolGateway) run(ctx context.Context, tool Tool, call ToolCall) (ToolResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, tool.Timeout)
	defer cancel()
	output, err := tool.Executor(runCtx, call.Payload)
	result := ToolResult{Status: "ok", Output: output}
	action, code := "tool_executed", "ok"
	if err != nil {
		result = ToolResult{Status: "failed", Code: safeToolCode(err)}
		action, code = "tool_failed", result.Code
	}
	auditCtx := ctx
	if tool.Risk == RiskWriteLocal {
		var stop context.CancelFunc
		auditCtx, stop = context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
	}
	if auditErr := g.appendAudit(auditCtx, call.Actor, action, tool.Name, code); auditErr != nil && tool.Risk == RiskWriteLocal {
		// 执行可能已提交。保留失败状态阻止重放，不向调用者返回未经审计的回执。
		result = ToolResult{Status: "failed", Code: "audit_failed"}
		err = errors.Join(err, fmt.Errorf("记录本地写结果: %w", auditErr))
	}
	if call.IdempotencyKey != "" {
		g.mu.Lock()
		g.results[call.IdempotencyKey] = result
		g.mu.Unlock()
	}
	return result, err
}

func safeToolCode(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	var reason interface{ ToolFailureCode() string }
	if errors.As(err, &reason) {
		switch code := reason.ToolFailureCode(); code {
		case "invalid_arguments", "invalid_reminder_action", "due_at_in_past", "missing_reminder_intent", "shared_cross_channel_not_allowed", "invalid_commitment", "write_not_authorized", "unsupported_reminder_channel":
			return code
		}
	}
	return "execution_failed"
}

func (g *ToolGateway) appendAudit(ctx context.Context, actor, action, subject, decision string) error {
	if g.audit == nil {
		return nil
	}
	detail := ""
	if action == "tool_failed" {
		detail = decision
	}
	return g.audit.AppendAudit(ctx, obs.AuditEntry{Detail: detail,
		ID: "tool-audit-" + rand.Text(), Actor: actor,
		Action: action, Subject: subject, Decision: decision, At: g.now().UTC(),
	})
}
