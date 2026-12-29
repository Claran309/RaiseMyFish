package toolruntime

import (
	"RaiseMyFish/internal/core/policy"
	"context"
	"strings"
	"time"

	"RaiseMyFish/internal/core/reasoner"
	"golang.org/x/sync/errgroup"
)

type stepOutcome struct {
	evidence Evidence
	err      error
	elapsed  time.Duration
}

// executeStep 只并发执行只读操作。各槽独占预算副本，合并后仅扣除最长常规调用的墙钟耗时。
func (l *Loop) executeStep(ctx context.Context, calls []reasoner.ToolCall, scope Scope, tracker *toolBudgetTracker) []stepOutcome {
	stepCtx, cancel := context.WithTimeout(ctx, l.tools.MaxTimeout())
	defer cancel()

	out := make([]stepOutcome, len(calls))
	for _, call := range calls {
		if l.tools.tools[strings.TrimSpace(call.Name)].Risk != policy.RiskRead {
			for i, c := range calls {
				out[i].evidence, out[i].err = l.tools.execute(stepCtx, c.Name, c.Arguments, scope, tracker)
				if out[i].err == nil && l.tools.tools[strings.TrimSpace(c.Name)].Risk == policy.RiskRead {
					scope.tainted = true
				}
			}
			return out
		}
	}
	group, groupCtx := errgroup.WithContext(stepCtx)
	for i, call := range calls {
		group.Go(func() error {
			local := *tracker
			evidence, err := l.tools.execute(groupCtx, call.Name, call.Arguments, scope, &local)
			out[i] = stepOutcome{evidence, err, local.elapsed - tracker.elapsed}
			// 工具错误按原序反馈给模型，不取消同批其他工具。
			return nil
		})
	}
	_ = group.Wait()
	var elapsed time.Duration
	for _, v := range out {
		elapsed = max(elapsed, v.elapsed)
	}
	tracker.add(elapsed)
	return out
}

// 成功结果仍去重，失败允许同参再试一次，第二次失败立即收口。
func (g *noProgressGuard) repeatedFailure(name, args string, failed bool) bool {
	key := toolKey(name, args)
	if !failed {
		delete(g.failed, key)
		return false
	}
	delete(g.seen, key)
	repeated := g.failed[key]
	g.failed[key] = true
	return repeated
}
