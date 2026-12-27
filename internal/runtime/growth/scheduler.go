package growth

import (
	"context"
	"errors"
	"time"

	c "RaiseMyFish/internal/core/cognition"
)

// CycleOutcome 描述一次完整触发拉取 + Phase 1 提取 + Phase 2 巩固调度周期的统计结果。
type CycleOutcome struct {
	TriggersPolled      int
	TriggersEnqueued    int
	Phase1Claimed       int
	Phase1Extracted     int
	Phase1Noop          int
	Phase2ScopesChecked int
	Phase2Committed     int
	Degraded            bool
}

// SubmitTrigger 校验并幂等入队一条 Phase 1 触发事件（静默窗口/显式结算/0014 L2 触发信号/既有巩固桥接）。
// 重复投递相同确定性信号时安全返回 (false, nil)；system 作用域严格返回 ErrGrowthScopeViolation。
func (s *Service) SubmitTrigger(ctx context.Context, trig c.GrowthTriggerEvent) (bool, error) {
	if s.store == nil {
		return false, errors.New("growth store 未初始化")
	}
	job, ready, err := c.BuildJobFromTrigger(s.cfg.Clock().UTC(), s.cfg.Phase1QuietWindow, trig)
	if err != nil || !ready {
		return false, err
	}
	if err := s.store.EnqueueExtractionJob(ctx, job); err != nil {
		if errors.Is(err, c.ErrGrowthDuplicateJob) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// OnSessionSettled 显式接收会话结算信号，无需等待 6h 静默窗口即幂等入队 Phase 1 提取任务。
func (s *Service) OnSessionSettled(ctx context.Context, trig c.GrowthTriggerEvent) (bool, error) {
	trig.Source = c.GrowthTriggerSessionSettled
	return s.SubmitTrigger(ctx, trig)
}

// OnConsolidationCommitted 桥接既有 internal/core/cognition/consolidation.go 提交事件，
// 将非空且非 system 的巩固窗口转入 GrowthService Phase 1 异步提取队列。
func (s *Service) OnConsolidationCommitted(ctx context.Context, commit c.ConsolidationCommit) (bool, error) {
	trig, ok, err := c.GrowthTriggerFromConsolidationCommit(commit)
	if err != nil || !ok {
		return false, err
	}
	return s.SubmitTrigger(ctx, trig)
}

// RunCycle 执行一次显式可注入的完整编排周期：
// 1. 拉取静默窗口与 0014 触发信号并幂等入队；
// 2. 消费待提取 Phase 1 队列；
// 3. 发现就绪作用域并按冷却/双阈值执行 Phase 2 巩固。
func (s *Service) RunCycle(ctx context.Context) (CycleOutcome, error) {
	var out CycleOutcome
	if s.store == nil {
		return out, errors.New("growth store 未初始化")
	}
	// 高负载、无 key 双客户端均 nil 或预算耗尽时，在拉取触发前直接执行一次全局确定性维护并返回，严禁继续入队或按 scope 重复扫描。
	if s.pressure != nil {
		if degrade, _ := s.pressure.ShouldDegrade(ctx); degrade {
			out.Degraded = true
			if s.maintenance != nil {
				if err := s.maintenance.RunDeterministicMaintenance(ctx, "", ""); err != nil {
					return out, err
				}
			}
			return out, nil
		}
	}
	if s.extractor == nil && s.consolidator == nil {
		out.Degraded = true
		if s.maintenance != nil {
			if err := s.maintenance.RunDeterministicMaintenance(ctx, "", ""); err != nil {
				return out, err
			}
		}
		return out, nil
	}
	if s.budget.Remaining(s.cfg.Clock().UTC()) <= 0 {
		out.Degraded = true
		if s.maintenance != nil {
			if err := s.maintenance.RunDeterministicMaintenance(ctx, "", ""); err != nil {
				return out, err
			}
		}
		return out, nil
	}

	if s.triggerFeed != nil {
		trigs, err := s.triggerFeed.PollGrowthTriggers(ctx, s.cfg.Clock().UTC(), s.cfg.Phase1QuietWindow, s.cfg.Phase1BatchLimit)
		if err != nil {
			return out, err
		}
		out.TriggersPolled = len(trigs)
		for _, trig := range trigs {
			enqueued, err := s.SubmitTrigger(ctx, trig)
			if err != nil {
				if errors.Is(err, c.ErrGrowthScopeViolation) {
					continue
				}
				return out, err
			}
			if enqueued {
				out.TriggersEnqueued++
			}
		}
	}

	if s.extractor != nil {
		for i := 0; i < s.cfg.Phase1BatchLimit; i++ {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			p1, err := s.RunPhase1Once(ctx)
			if p1.Degraded {
				out.Degraded = true
				break
			}
			if err != nil {
				return out, err
			}
			if !p1.Claimed {
				break
			}
			out.Phase1Claimed++
			switch p1.Status {
			case c.GrowthJobExtracted:
				out.Phase1Extracted++
			case c.GrowthJobNoop:
				out.Phase1Noop++
			}
		}
	}

	var scopeErrs []error
	if !out.Degraded && s.consolidator != nil {
		scopes, err := s.collectPhase2Scopes(ctx)
		if err != nil {
			return out, err
		}
		for _, target := range scopes {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			out.Phase2ScopesChecked++
			p2, err := s.RunPhase2Once(ctx, target.OwnerPersonID, target.ConsolidationScope)
			if p2.Degraded {
				out.Degraded = true
				break
			}
			if err != nil {
				// 单作用域失败（含毒丸退避/隔离）不阻塞同周期其他健康作用域继续巩固。
				scopeErrs = append(scopeErrs, err)
				continue
			}
			if p2.Committed {
				out.Phase2Committed++
			}
		}
	}
	return out, errors.Join(scopeErrs...)
}

// RunLoop 运行显式可注入的异步后台调度循环（支持定时轮询与外部唤醒信号，不自动启用生产）；
// 关闭 wakeCh 时安全禁用唤醒通道防忙循环；非取消错误若配置 OnLoopError 则回调并继续，否则立即返回；
// ctx 取消后立刻优雅退出，保证零 goroutine 泄漏。
func (s *Service) RunLoop(ctx context.Context, tickInterval time.Duration, wakeCh <-chan struct{}) error {
	if tickInterval <= 0 {
		tickInterval = time.Minute
	}
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()

	handleCycleErr := func(err error) error {
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.cfg.OnLoopError != nil {
			s.cfg.OnLoopError(err)
			return nil
		}
		return err
	}

	if _, err := s.RunCycle(ctx); err != nil {
		if stopErr := handleCycleErr(err); stopErr != nil {
			return stopErr
		}
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-wakeCh:
			if !ok {
				wakeCh = nil
				continue
			}
			if _, err := s.RunCycle(ctx); err != nil {
				if stopErr := handleCycleErr(err); stopErr != nil {
					return stopErr
				}
			}
		case <-ticker.C:
			if _, err := s.RunCycle(ctx); err != nil {
				if stopErr := handleCycleErr(err); stopErr != nil {
					return stopErr
				}
			}
		}
	}
}

func (s *Service) collectPhase2Scopes(ctx context.Context) ([]c.GrowthScopeTarget, error) {
	discovered, err := s.store.ListReadyPhase2Scopes(ctx, s.cfg.Phase2BatchLimit)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(discovered)+len(s.cfg.Phase2Scopes))
	out := make([]c.GrowthScopeTarget, 0, len(discovered)+len(s.cfg.Phase2Scopes))
	appendUnique := func(raw c.GrowthScopeTarget) {
		owner, scope, err := c.CanonicalizePhase2Scope(raw.OwnerPersonID, raw.ConsolidationScope)
		if err != nil {
			return
		}
		k := owner + "|" + scope
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		out = append(out, c.GrowthScopeTarget{OwnerPersonID: owner, ConsolidationScope: scope})
	}
	for _, t := range discovered {
		appendUnique(t)
	}
	for _, t := range s.cfg.Phase2Scopes {
		appendUnique(t)
	}
	return out, nil
}
