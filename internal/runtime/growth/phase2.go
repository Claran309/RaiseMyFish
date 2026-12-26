package growth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/id"
)

// RunPhase2Once 执行一次按 (owner_person_id, consolidation_scope) 隔离的 Phase 2 跨窗口巩固。
func (s *Service) RunPhase2Once(ctx context.Context, ownerPersonID, consolidationScope string) (Phase2Outcome, error) {
	if s.store == nil || s.consolidator == nil {
		return Phase2Outcome{}, errors.New("growth phase2 依赖未初始化")
	}
	if s.pressure != nil {
		if degrade, reason := s.pressure.ShouldDegrade(ctx); degrade {
			return s.degradePhase2(ctx, ownerPersonID, consolidationScope, reason)
		}
	}
	now := s.cfg.Clock().UTC()
	if s.budget.Remaining(now) <= 0 {
		return s.degradePhase2(ctx, ownerPersonID, consolidationScope, "daily_budget_exhausted")
	}

	claim, err := s.store.AcquirePhase2Lease(ctx, ownerPersonID, consolidationScope, s.cfg.WorkerID, s.cfg.Phase2LeaseTTL)
	if err != nil {
		return Phase2Outcome{}, err
	}
	if claim == nil {
		return Phase2Outcome{Reason: "lease_unavailable"}, nil
	}
	out := Phase2Outcome{Acquired: true}

	jobs, err := s.store.ListPendingExtractions(ctx, ownerPersonID, consolidationScope, s.cfg.Phase2BatchLimit)
	if err != nil {
		return s.handlePhase2Failure(ctx, claim, out, err)
	}
	shouldRun, reason := c.ShouldRunPhase2(s.cfg.Clock().UTC(), claim.Lease.LastConsolidatedAt, jobs)
	if !shouldRun {
		_ = s.store.ReleasePhase2Lease(ctx, ownerPersonID, consolidationScope, claim.FencingToken, claim.OwnershipToken)
		out.Reason = reason
		return out, nil
	}

	// 启动 30s 租约心跳协程；一旦感知 fencing_token 失效，立即取消当前推理上下文。
	workCtx, cancelWork := context.WithCancel(ctx)
	defer cancelWork()
	hbCtx, stopHeartbeat := context.WithCancel(workCtx)
	hbLost := make(chan error, 1)
	hbDone := make(chan struct{})
	go s.runHeartbeatLoop(hbCtx, claim, cancelWork, hbLost, hbDone)
	stopHB := func() {
		stopHeartbeat()
		<-hbDone
	}

	proposals, steps, runErr := s.executePhase2Steps(workCtx, ownerPersonID, consolidationScope, jobs)
	out.StepsExecuted = steps
	stopHB()

	select {
	case lostErr := <-hbLost:
		if lostErr != nil {
			return out, lostErr
		}
	default:
	}

	if runErr != nil {
		if errors.Is(runErr, c.ErrGrowthBudgetExceeded) {
			_ = s.store.ReleasePhase2Lease(ctx, ownerPersonID, consolidationScope, claim.FencingToken, claim.OwnershipToken)
			out.Degraded = true
			out.SkippedLLM = true
			out.Reason = "budget_exceeded"
			if s.maintenance != nil {
				_ = s.maintenance.RunDeterministicMaintenance(ctx, ownerPersonID, consolidationScope)
			}
			return out, runErr
		}
		return s.handlePhase2Failure(ctx, claim, out, runErr)
	}

	entries, err := buildValidatedEntries(ownerPersonID, consolidationScope, proposals)
	if err != nil {
		return s.handlePhase2Failure(ctx, claim, out, err)
	}
	consumedIDs := make([]string, 0, len(jobs))
	for _, j := range jobs {
		consumedIDs = append(consumedIDs, j.ID)
	}
	if err := s.store.CommitPhase2Consolidation(
		ctx, ownerPersonID, consolidationScope,
		claim.FencingToken, claim.OwnershipToken, consumedIDs, entries,
	); err != nil {
		if errors.Is(err, c.ErrFencingTokenMismatch) {
			return out, err
		}
		return s.handlePhase2Failure(ctx, claim, out, err)
	}

	out.Committed = true
	out.Reason = reason
	out.ConsumedJobs = len(consumedIDs)
	out.WrittenLedger = len(entries)
	return out, nil
}

func (s *Service) runHeartbeatLoop(
	hbCtx context.Context,
	claim *c.GrowthLeaseClaim,
	cancelWork context.CancelFunc,
	hbLost chan<- error,
	hbDone chan<- struct{},
) {
	defer close(hbDone)
	ticker := time.NewTicker(s.cfg.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-hbCtx.Done():
			return
		case <-ticker.C:
			_, err := s.store.RenewPhase2Lease(
				hbCtx,
				claim.Lease.OwnerPersonID,
				claim.Lease.ConsolidationScope,
				claim.FencingToken,
				claim.OwnershipToken,
				s.cfg.Phase2LeaseTTL,
			)
			if errors.Is(err, c.ErrFencingTokenMismatch) {
				select {
				case hbLost <- err:
				default:
				}
				cancelWork()
				return
			}
		}
	}
}

func (s *Service) executePhase2Steps(
	workCtx context.Context,
	ownerPersonID, consolidationScope string,
	jobs []c.GrowthExtractionJob,
) ([]c.GrowthCandidate, int, error) {
	var collected []c.GrowthCandidate
	var totalIn, totalOut int
	stepsExecuted := 0

	for step := 1; step <= s.cfg.Phase2MaxSteps; step++ {
		if err := workCtx.Err(); err != nil {
			return nil, stepsExecuted, err
		}
		if err := s.budget.AllowRun(s.cfg.Clock().UTC(), totalIn, totalOut); err != nil {
			return nil, stepsExecuted, err
		}
		stepCtx, cancelStep := cleanCallContext(workCtx, s.cfg.CallTimeout)
		stepRes, err := s.consolidator.ConsolidateStep(stepCtx, c.GrowthConsolidateStepRequest{
			OwnerPersonID:      ownerPersonID,
			ConsolidationScope: consolidationScope,
			Step:               step,
			MaxSteps:           s.cfg.Phase2MaxSteps,
			Jobs:               jobs,
			PriorCandidates:    collected,
			MaxInputTokens:     s.budget.MaxRunInput() - totalIn,
			MaxOutputTokens:    s.budget.MaxRunOutput() - totalOut,
		})
		cancelStep()
		stepsExecuted = step
		if err != nil {
			return nil, stepsExecuted, err
		}
		totalIn += stepRes.InputTokens
		totalOut += stepRes.OutputTokens
		if err := s.budget.Consume(s.cfg.Clock().UTC(), totalIn, totalOut, stepRes.InputTokens, stepRes.OutputTokens); err != nil {
			return nil, stepsExecuted, err
		}
		collected = append(collected, stepRes.Proposals...)
		if stepRes.Done {
			return collected, stepsExecuted, nil
		}
		if step == s.cfg.Phase2MaxSteps {
			return nil, stepsExecuted, c.ErrGrowthStepLimitExceeded
		}
	}
	return collected, stepsExecuted, nil
}

func (s *Service) degradePhase2(ctx context.Context, ownerPersonID, consolidationScope, reason string) (Phase2Outcome, error) {
	if s.maintenance != nil {
		if err := s.maintenance.RunDeterministicMaintenance(ctx, ownerPersonID, consolidationScope); err != nil {
			return Phase2Outcome{Degraded: true, SkippedLLM: true, Reason: reason}, err
		}
	}
	return Phase2Outcome{Degraded: true, SkippedLLM: true, Reason: reason}, nil
}

func (s *Service) handlePhase2Failure(ctx context.Context, claim *c.GrowthLeaseClaim, out Phase2Outcome, cause error) (Phase2Outcome, error) {
	failures := claim.Lease.ConsecutiveFailures + 1
	delay, dead := c.NextPoisonBackoff(failures)
	var retryAt *time.Time
	var deadPayload json.RawMessage
	if !dead {
		t := s.cfg.Clock().UTC().Add(delay)
		retryAt = &t
	} else {
		deadPayload, _ = json.Marshal(map[string]any{
			"owner_person_id":      claim.Lease.OwnerPersonID,
			"consolidation_scope":  claim.Lease.ConsolidationScope,
			"consecutive_failures": failures,
			"last_error":           cause.Error(),
		})
	}
	failErr := s.store.FailPhase2Lease(
		ctx,
		claim.Lease.OwnerPersonID,
		claim.Lease.ConsolidationScope,
		claim.FencingToken,
		claim.OwnershipToken,
		cause.Error(),
		retryAt,
		dead,
		deadPayload,
	)
	out.DeadLetter = dead
	out.Reason = cause.Error()
	if errors.Is(failErr, c.ErrFencingTokenMismatch) {
		return out, failErr
	}
	return out, cause
}

func buildValidatedEntries(ownerPersonID, consolidationScope string, proposals []c.GrowthCandidate) ([]c.PersonaLedgerEntry, error) {
	entries := make([]c.PersonaLedgerEntry, 0, len(proposals))
	for _, cand := range proposals {
		targetScope, err := c.ValidateCandidateScope(consolidationScope, ownerPersonID, cand)
		if err != nil {
			return nil, err
		}
		targetOwner := ""
		if c.IsPrivateDMScope(consolidationScope) {
			targetOwner = ownerPersonID
		}
		status := "active"
		if cand.Layer == c.LayerL1Trait {
			status = "pending_approval"
		}
		entries = append(entries, c.PersonaLedgerEntry{
			ID:                 id.New("pl"),
			OwnerPersonID:      targetOwner,
			Scope:              targetScope,
			Layer:              cand.Layer,
			CanonicalKey:       strings.TrimSpace(cand.CanonicalKey),
			TargetPersonID:     strings.TrimSpace(cand.TargetPersonID),
			Statement:          strings.TrimSpace(cand.Statement),
			Stance:             clampFloat32(cand.DeltaStance, -1, 1),
			Confidence:         clampFloat32(0.5+cand.DeltaConfidence, 0, 1),
			Status:             status,
			EvidenceEpisodeIDs: cand.EvidenceEpisodeIDs,
			Version:            1,
		})
	}
	return entries, nil
}

func clampFloat32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
