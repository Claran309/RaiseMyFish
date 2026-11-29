package operator

import (
	"context"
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
	Tool           string
	Actor          string
	Payload        string
	IdempotencyKey string
	Channel        string
	ThreadID       string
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
	mu      sync.Mutex
	policy  policy.ToolPolicy
	tools   map[string]Tool
	pending map[string]pendingTool
	results map[string]ToolResult
	store   Store
	audit   obs.AuditStore
	now     func() time.Time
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
		policy: p, tools: map[string]Tool{}, pending: map[string]pendingTool{}, results: map[string]ToolResult{},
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
	if call.IdempotencyKey != "" {
		if result, done := g.results[call.IdempotencyKey]; done {
			g.mu.Unlock()
			return result, nil
		}
	}
	g.mu.Unlock()

	decision := g.policy.Decide(policy.ToolRequest{
		Tool: tool.Name, Risk: tool.Risk, Summary: call.Payload,
		ThreadID: call.ThreadID, IdempotencyKey: call.IdempotencyKey,
	})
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
		ID: fmt.Sprintf("tool-approval-%d", now.UnixNano()), ActionID: "tool:" + tool.Name,
		Status: "pending", RequestedAt: now, Reason: decision.Code,
	}
	g.mu.Lock()
	g.pending[approval.ID] = pendingTool{call: call, approvalID: approval.ID, createdAt: now}
	g.mu.Unlock()
	if g.store != nil {
		if err := g.store.SaveApproval(ctx, approval); err != nil {
			return ToolResult{}, err
		}
	}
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
	if err != nil {
		result = ToolResult{Status: "failed", Code: safeToolCode(err)}
		_ = g.appendAudit(ctx, call.Actor, "tool_failed", tool.Name, result.Code)
	} else {
		_ = g.appendAudit(ctx, call.Actor, "tool_executed", tool.Name, "ok")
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
	return "execution_failed"
}

func (g *ToolGateway) appendAudit(ctx context.Context, actor, action, subject, decision string) error {
	if g.audit == nil {
		return nil
	}
	return g.audit.AppendAudit(ctx, obs.AuditEntry{
		ID: fmt.Sprintf("tool-audit-%d", g.now().UTC().UnixNano()), Actor: actor,
		Action: action, Subject: subject, Decision: decision, At: g.now().UTC(),
	})
}
