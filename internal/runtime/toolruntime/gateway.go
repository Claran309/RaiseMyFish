package toolruntime

import (
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/operator"
	"context"
	"errors"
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
