package app

import (
	"context"

	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
)

// 陪测范围独立于主人授权。新动作在策略拒绝，旧审批、恢复及重试在发送前复核。
type scopedPolicy struct {
	action.Authorizer
	allow func(action.Action) bool
}

func (s scopedPolicy) Authorize(ctx context.Context, act action.Action) (action.Decision, error) {
	if s.allow != nil && !s.allow(act) {
		return action.Decision{Code: "test_scope", Reason: "目标不在本轮陪测范围"}, nil
	}
	return s.Authorizer.Authorize(ctx, act)
}

func testScope(q config.QQ, self string) func(action.Action) bool {
	if q.TestThreads == nil {
		return nil
	}
	return func(act action.Action) bool {
		return self != "" && act.ActorID == self && act.Channel == event.ChannelQQ && q.AllowsTestThread(act.ThreadID)
	}
}
