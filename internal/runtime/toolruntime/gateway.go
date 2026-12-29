package toolruntime

import (
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/operator"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func (s Scope) call(name, args string) operator.ToolCall {
	q := s.ContextRequest
	a := q.Audience
	bound := s.ActorID == a.ActorID && s.ThreadID == a.ThreadID && q.ThreadID == s.ThreadID && (q.Scene.Channel == "" || q.Scene.Channel == a.Channel) && (q.Scene.ThreadID == "" || q.Scene.ThreadID == s.ThreadID)
	return operator.ToolCall{Tool: name, Payload: args, Actor: s.ActorID, ThreadID: s.ThreadID, Channel: string(a.Channel), Private: a.Private && (q.Scene.Kind == "" || q.Scene.Kind == scene.KindDM), Authorized: bound && (q.PrivateMemoryAuthorized || s.Reviewed && a.Channel == "operator"), Reviewed: s.Reviewed}
}

func (r *Registry) invoke(ctx context.Context, t Tool, args string, s Scope) (Output, error) {
	call := s.call(t.Name, args)
	if t.Risk == operator.RiskWriteLocal {
		if r.gateway == nil || s.tainted {
			return Output{}, errors.New("本地写入缺少网关或来源不可信")
		}
		q := s.ContextRequest
		if q.Opportunity != nil {
			call.IdempotencyKey = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q/%q/%q/%q/%q", q.SnapshotID, q.Opportunity.ID, q.Opportunity.AddresseeID, q.Opportunity.EventIDs, args))))
		}
		// 缓存完整回执，重放仍保留来源和提醒标记。原始参数不进入审计或幂等键。
		var receipt struct {
			Output   Output
			Reminder bool
		}
		v, err := r.gateway.ExecuteLocal(ctx, call, func(run context.Context) (string, error) {
			out, err := t.Run(run, args, s)
			if err != nil {
				return "", err
			}
			receipt.Output, receipt.Reminder = out, out.reminder
			data, err := json.Marshal(receipt)
			return string(data), err
		})
		if err != nil {
			return Output{}, err
		}
		if v.Status != "ok" {
			return Output{}, errors.New("本地写入未获授权或未确认")
		}
		if err := json.Unmarshal([]byte(v.Output), &receipt); err != nil {
			return Output{}, fmt.Errorf("解析本地写回执: %w", err)
		}
		receipt.Output.reminder = receipt.Reminder
		return receipt.Output, nil
	}
	d := operator.DecideTool(policy.DefaultToolPolicy(), t.Risk, call)
	if t.Risk == policy.RiskExternal && r.gateway != nil {
		if strings.TrimSpace(call.Actor) == "" || call.ThreadID == "" {
			return Output{}, errors.New("缺少外部审批主体")
		}
		v, err := r.gateway.RequestExternal(ctx, call)
		if err != nil || v.Status != "approval_required" {
			return Output{}, errors.New("外部审批未确认")
		}
		return Output{Summary: "已提交审批，尚未执行", SourceID: v.ApprovalID}, nil
	}
	if !d.Allowed {
		return Output{}, errors.New("工具未获授权或需要审批")
	}
	return t.Run(ctx, args, s)
}
