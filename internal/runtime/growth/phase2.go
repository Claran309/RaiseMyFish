package growth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	tokens "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/id"
)

// RunPhase2Once 执行一次按规范化 (owner_person_id, consolidation_scope) 隔离的 Phase 2 跨窗口巩固。
func (s *Service) RunPhase2Once(ctx context.Context, ownerPersonID, consolidationScope string) (Phase2Outcome, error) {
	if s.store == nil || s.consolidator == nil {
		return Phase2Outcome{}, errors.New("growth phase2 依赖未初始化")
	}
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return Phase2Outcome{}, err
	}
	if s.pressure != nil {
		if degrade, reason := s.pressure.ShouldDegrade(ctx); degrade {
			return s.degradePhase2(ctx, canonOwner, canonScope, reason)
		}
	}
	now := s.cfg.Clock().UTC()
	if s.budget.Remaining(now) <= 0 {
		return s.degradePhase2(ctx, canonOwner, canonScope, "budget_exhausted")
	}

	claim, err := s.store.AcquirePhase2Lease(ctx, canonOwner, canonScope, s.cfg.WorkerID, s.cfg.Phase2LeaseTTL)
	if err != nil {
		return Phase2Outcome{}, err
	}
	if claim == nil {
		return Phase2Outcome{Reason: "lease_unavailable"}, nil
	}
	out := Phase2Outcome{Acquired: true}

	var jobs []c.GrowthExtractionJob
	if retryIDs := extractOriginalRetryBatchIDs(claim.Lease); len(retryIDs) > 0 {
		// 精确按原失败批次 ID 复查是否仍有合法待巩固任务（不受分页 LIMIT 截断）。
		jobs, err = s.store.ListPendingExtractionsByIDs(ctx, canonOwner, canonScope, retryIDs)
		if err != nil {
			// 复查失败不代表批次失败，只按当前围栏释放租约，保留原批次与计数。
			releaseErr := s.store.ReleasePhase2Lease(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken)
			return out, errors.Join(err, releaseErr)
		}
		if len(jobs) == 0 {
			// 原失败批次已全部真正失效：按租约 CAS 清零失败计数并释放回 idle，避免新健康批次继承旧失败计数。
			if resetErr := s.store.ResetPhase2LeaseFailures(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken); resetErr != nil {
				return out, resetErr
			}
			out.Reason = "retry_batch_invalidated_reset"
			return out, nil
		}
	} else {
		jobs, err = s.store.ListPendingExtractions(ctx, canonOwner, canonScope, s.cfg.Phase2BatchLimit)
		if err != nil {
			return s.handlePhase2Failure(ctx, claim, nil, out, err)
		}
	}
	shouldRun, reason := c.ShouldRunPhase2(s.cfg.Clock().UTC(), claim.Lease.LastConsolidatedAt, jobs)
	if !shouldRun {
		_ = s.store.ReleasePhase2Lease(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken)
		out.Reason = reason
		return out, nil
	}

	batchJobIDs := make([]string, 0, len(jobs))
	for _, j := range jobs {
		batchJobIDs = append(batchJobIDs, j.ID)
	}

	// 启动 30s 租约心跳协程；一旦感知 fencing_token 失效或租约过期，立即取消当前推理上下文。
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

	proposals, steps, runErr := s.executePhase2Steps(workCtx, canonOwner, canonScope, jobs)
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
			_ = s.store.ReleasePhase2Lease(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken)
			out.Degraded = true
			out.SkippedLLM = true
			out.Reason = "budget_exceeded"
			if s.maintenance != nil {
				_ = s.maintenance.RunDeterministicMaintenance(ctx, canonOwner, canonScope)
			}
			return out, runErr
		}
		return s.handlePhase2Failure(ctx, claim, batchJobIDs, out, runErr)
	}

	if err := validateBatchProposalEvidence(jobs, proposals); err != nil {
		return s.handlePhase2Failure(ctx, claim, batchJobIDs, out, err)
	}

	entries, err := buildValidatedEntries(canonOwner, canonScope, proposals)
	if err != nil {
		return s.handlePhase2Failure(ctx, claim, batchJobIDs, out, err)
	}
	written := len(entries)
	if store, ok := s.store.(interface {
		CommitPhase2Count(context.Context, string, string, int64, string, []string, []c.PersonaLedgerEntry) (int, error)
	}); ok {
		written, err = store.CommitPhase2Count(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken, batchJobIDs, entries)
	} else {
		err = s.store.CommitPhase2Consolidation(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken, batchJobIDs, entries)
	}
	if err != nil {
		if errors.Is(err, c.ErrFencingTokenMismatch) {
			return out, err
		}
		return s.handlePhase2Failure(ctx, claim, batchJobIDs, out, err)
	}

	out.Committed = true
	out.Reason = reason
	out.ConsumedJobs = len(batchJobIDs)
	out.WrittenLedger = written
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
		// 首步及每步调用前均按真实 wire 载荷（含系统指令、元数据与 <untrusted_data> 包装）估算输入并预留输出，原子锁定日/小时及单轮 40k/8k 硬上限。
		estIn := estimatePhase2StepInputTokens(ownerPersonID, consolidationScope, step, s.cfg.Phase2MaxSteps, jobs, collected)
		remOut := s.budget.MaxRunOutput() - totalOut
		if remOut <= 0 {
			return nil, stepsExecuted, c.ErrGrowthBudgetExceeded
		}
		estOut := min(s.cfg.Phase2StepEstOutputTokens, remOut)
		resv, err := s.budget.Reserve(s.cfg.Clock().UTC(), totalIn, totalOut, estIn, estOut)
		if err != nil {
			return nil, stepsExecuted, err
		}

		stepCtx, cancelStep := cleanCallContext(workCtx, s.cfg.CallTimeout)
		stepRes, callErr := s.consolidator.ConsolidateStep(stepCtx, c.GrowthConsolidateStepRequest{
			OwnerPersonID:      ownerPersonID,
			ConsolidationScope: consolidationScope,
			Step:               step,
			MaxSteps:           s.cfg.Phase2MaxSteps,
			Jobs:               jobs,
			PriorCandidates:    collected,
			MaxInputTokens:     resv.EstimatedInput(),
			MaxOutputTokens:    resv.EstimatedOutput(),
		})
		cancelStep()
		stepsExecuted = step

		unknownUsage := stepRes.InputTokens <= 0 && stepRes.OutputTokens <= 0
		settledIn, settledOut, settleErr := s.budget.Settle(resv, totalIn, totalOut, stepRes.InputTokens, stepRes.OutputTokens, unknownUsage)
		totalIn += settledIn
		totalOut += settledOut
		if callErr != nil {
			return nil, stepsExecuted, callErr
		}
		if settleErr != nil {
			return nil, stepsExecuted, settleErr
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

func estimatePhase2StepInputTokens(
	ownerPersonID, consolidationScope string,
	step, maxSteps int,
	jobs []c.GrowthExtractionJob,
	prior []c.GrowthCandidate,
) int {
	sys, wrapped, _, err := c.BuildPhase2WireInput(ownerPersonID, consolidationScope, step, maxSteps, jobs, prior, false)
	if err == nil {
		return max(1, tokens.EstimateTokens(sys+"\n"+wrapped))
	}
	// 兜底保守估算（仅消费 ExtractedJSON，绝不回退 RawPayload）
	var b strings.Builder
	b.WriteString(c.Phase2SystemInstruction(ownerPersonID, consolidationScope))
	for _, j := range jobs {
		b.WriteByte('\n')
		b.WriteString(j.ID)
		if len(j.ExtractedJSON) > 0 {
			b.Write(j.ExtractedJSON)
		}
	}
	return max(1, tokens.EstimateTokens(b.String()))
}

func (s *Service) degradePhase2(ctx context.Context, ownerPersonID, consolidationScope, reason string) (Phase2Outcome, error) {
	if s.maintenance != nil {
		if err := s.maintenance.RunDeterministicMaintenance(ctx, ownerPersonID, consolidationScope); err != nil {
			return Phase2Outcome{Degraded: true, SkippedLLM: true, Reason: reason}, err
		}
	}
	return Phase2Outcome{Degraded: true, SkippedLLM: true, Reason: reason}, nil
}

func (s *Service) handlePhase2Failure(ctx context.Context, claim *c.GrowthLeaseClaim, failedJobIDs []string, out Phase2Outcome, cause error) (Phase2Outcome, error) {
	failures := claim.Lease.ConsecutiveFailures + 1
	delay, dead := c.NextPoisonBackoff(failures)
	safeCode := safePersistedErrorCode(cause)
	var retryAt *time.Time
	var deadPayload json.RawMessage
	if !dead {
		t := s.cfg.Clock().UTC().Add(delay)
		retryAt = &t
		deadPayload, _ = json.Marshal(map[string]any{
			"retry_job_ids":        failedJobIDs,
			"consecutive_failures": failures,
			"last_error":           safeCode,
		})
	} else {
		deadPayload, _ = json.Marshal(map[string]any{
			"owner_person_id":      claim.Lease.OwnerPersonID,
			"consolidation_scope":  claim.Lease.ConsolidationScope,
			"consecutive_failures": failures,
			"failed_job_ids":       failedJobIDs,
			"last_error":           safeCode,
		})
	}
	failErr := s.store.FailPhase2Lease(
		ctx,
		claim.Lease.OwnerPersonID,
		claim.Lease.ConsolidationScope,
		claim.FencingToken,
		claim.OwnershipToken,
		safeCode,
		retryAt,
		dead,
		failedJobIDs,
		deadPayload,
	)
	out.DeadLetter = dead
	out.Reason = safeCode
	if errors.Is(failErr, c.ErrFencingTokenMismatch) {
		return out, failErr
	}
	return out, cause
}

func extractOriginalRetryBatchIDs(lease c.GrowthConsolidationLease) []string {
	if lease.ConsecutiveFailures <= 0 || len(lease.DeadLetterPayload) == 0 {
		return nil
	}
	var meta struct {
		RetryJobIDs []string `json:"retry_job_ids"`
	}
	if err := json.Unmarshal(lease.DeadLetterPayload, &meta); err != nil || len(meta.RetryJobIDs) == 0 {
		return nil
	}
	out := make([]string, 0, len(meta.RetryJobIDs))
	for _, id := range meta.RetryJobIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func validateBatchProposalEvidence(jobs []c.GrowthExtractionJob, proposals []c.GrowthCandidate) error {
	if len(proposals) == 0 {
		return nil
	}
	batchIDs := make(map[string]struct{})
	for _, j := range jobs {
		for _, rawID := range j.SourceExperienceIDs {
			if eid := strings.TrimSpace(rawID); eid != "" {
				batchIDs[eid] = struct{}{}
			}
		}
	}
	if len(batchIDs) == 0 {
		return nil
	}
	for _, prop := range proposals {
		if len(prop.EvidenceEpisodeIDs) == 0 {
			continue
		}
		seen := make(map[string]struct{}, len(prop.EvidenceEpisodeIDs))
		for _, rawID := range prop.EvidenceEpisodeIDs {
			eid := strings.TrimSpace(rawID)
			if eid == "" {
				return c.ErrGrowthInvalidPayload
			}
			if _, dup := seen[eid]; dup {
				return c.ErrGrowthInvalidPayload
			}
			if _, ok := batchIDs[eid]; !ok {
				return c.ErrGrowthInvalidPayload
			}
			seen[eid] = struct{}{}
		}
	}
	return nil
}

func buildValidatedEntries(ownerPersonID, consolidationScope string, proposals []c.GrowthCandidate) ([]c.PersonaLedgerEntry, error) {
	entries := make([]c.PersonaLedgerEntry, 0, len(proposals))
	for _, cand := range proposals {
		targetScope, err := c.ValidateCandidateScope(consolidationScope, ownerPersonID, cand)
		if err != nil {
			return nil, err
		}
		targetOwner := ""
		targetPerson := strings.TrimSpace(cand.TargetPersonID)
		if c.IsPrivateDMScope(consolidationScope) {
			targetOwner = ownerPersonID
			if cand.Layer == c.LayerL3Relation && targetPerson == "" {
				targetPerson = ownerPersonID
			}
		}
		status := "active"
		if cand.Layer == c.LayerL1Trait {
			status = "pending_approval"
		}
		entry := c.PersonaLedgerEntry{
			ID:                 id.New("pl"),
			OwnerPersonID:      targetOwner,
			Scope:              targetScope,
			Layer:              cand.Layer,
			CanonicalKey:       strings.TrimSpace(cand.CanonicalKey),
			TargetPersonID:     targetPerson,
			Statement:          strings.TrimSpace(cand.Statement),
			Stance:             clampFloat32(cand.DeltaStance, -1, 1),
			Confidence:         clampFloat32(0.5+cand.DeltaConfidence, 0, 1),
			CuriosityValence:   cand.CuriosityValence,
			Status:             status,
			EvidenceEpisodeIDs: cand.EvidenceEpisodeIDs,
			Version:            1,
		}
		if err := c.ValidateLedgerEntryForConsolidation(ownerPersonID, consolidationScope, entry); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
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
