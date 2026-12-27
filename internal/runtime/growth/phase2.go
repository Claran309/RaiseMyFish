package growth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/id"
	"go.uber.org/zap"
)

type phase2PressureDegradeError struct {
	reason string
}

func (e phase2PressureDegradeError) Error() string { return e.reason }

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
	isRetryBatch := false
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
		isRetryBatch = true
	} else {
		jobs, err = s.store.ListPendingExtractions(ctx, canonOwner, canonScope, s.cfg.Phase2BatchLimit)
		if err != nil {
			return s.handlePhase2Failure(ctx, claim, nil, out, err)
		}
	}

	var shouldRun bool
	var reason string
	checkNow := s.cfg.Clock().UTC()
	if isRetryBatch {
		if claim.Lease.LastConsolidatedAt != nil && checkNow.Sub(*claim.Lease.LastConsolidatedAt) < c.DefaultPhase2Cooldown {
			shouldRun, reason = false, "cooldown_active"
		} else {
			shouldRun, reason = true, "retry_batch"
		}
	} else {
		shouldRun, reason = c.ShouldRunPhase2(checkNow, claim.Lease.LastConsolidatedAt, jobs)
	}
	if !shouldRun {
		_ = s.store.ReleasePhase2Lease(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken)
		out.Reason = reason
		return out, nil
	}

	var existingRelations []c.ActiveRelationSummary
	if relReader, ok := s.store.(c.GrowthActiveRelationReader); ok {
		rels, relErr := relReader.ListActiveRelationsForConsolidation(ctx, canonOwner, canonScope, c.DefaultPhase2ActiveRelationsLimit)
		if relErr != nil {
			releaseErr := s.store.ReleasePhase2Lease(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken)
			return out, errors.Join(relErr, releaseErr)
		}
		existingRelations = rels
	}

	// 按固定容量上限 min(MaxRunInput, DailyCap-首步输出预留, HourlyCap-首步输出预留) 缩批，
	// 严禁受瞬时剩余额度影响误判毒丸；若全局极小预算连首步输出与基础框架都放不下，则释放租约仅跑维护，绝不死信队列。
	firstStepEstOut := min(s.cfg.Phase2StepEstOutputTokens, s.budget.MaxRunOutput())
	fixedCap := min(
		int64(s.budget.MaxRunInput()),
		min(s.budget.DailyCap()-int64(firstStepEstOut), s.budget.HourlyCap()-int64(firstStepEstOut)),
	)
	minBaseInput := estimatePhase2StepInputTokens(canonOwner, canonScope, 1, s.cfg.Phase2MaxSteps, nil, nil, existingRelations)
	if fixedCap < int64(minBaseInput) {
		_ = s.store.ReleasePhase2Lease(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken)
		out.Degraded = true
		out.SkippedLLM = true
		out.Reason = "budget_exceeded"
		if s.maintenance != nil {
			_ = s.maintenance.RunDeterministicMaintenance(ctx, canonOwner, canonScope)
		}
		return out, c.ErrGrowthBudgetExceeded
	}
	selectedJobs, singleOversize := selectPhase2Batch(canonOwner, canonScope, s.cfg.Phase2MaxSteps, jobs, existingRelations, int(fixedCap))
	if singleOversize {
		out.SkippedLLM = true
		cause := fmt.Errorf("%w: single_job_exceeds_max_input", c.ErrGrowthBudgetExceeded)
		return s.handlePhase2Failure(ctx, claim, []string{jobs[0].ID}, out, cause)
	}
	jobs = selectedJobs

	// 先保留本批，再按实时剩余额度装入最新历史。历史不进入租约、消费和失败批次。
	var history []c.GrowthCandidate
	if reader, ok := s.store.(interface {
		ListGlobalGrowthHistory(context.Context) ([]c.GrowthCandidate, error)
	}); ok && canonScope == c.ConsolidationScopeGlobal {
		history, err = reader.ListGlobalGrowthHistory(ctx)
		if err != nil {
			return out, errors.Join(err, s.store.ReleasePhase2Lease(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken))
		}
		capIn := min(fixedCap, s.budget.Remaining(checkNow)-int64(firstStepEstOut))
		n := sort.Search(len(history), func(i int) bool {
			return int64(estimatePhase2StepInputTokens(canonOwner, canonScope, 1, s.cfg.Phase2MaxSteps, jobs, nil, existingRelations, history[:i+1]...)) > capIn
		})
		history = history[:n]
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

	proposals, steps, skips, runErr := s.executePhase2Steps(workCtx, canonOwner, canonScope, jobs, existingRelations, history)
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
		var pressErr phase2PressureDegradeError
		if errors.As(runErr, &pressErr) {
			_ = s.store.ReleasePhase2Lease(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken)
			out.Degraded = true
			out.SkippedLLM = true
			out.Reason = pressErr.reason
			if s.maintenance != nil {
				if mErr := s.maintenance.RunDeterministicMaintenance(ctx, canonOwner, canonScope); mErr != nil {
					return out, mErr
				}
			}
			return out, nil
		}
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

	if err := c.ValidatePhase2Evidence(jobs, history, proposals); err != nil {
		return s.handlePhase2Failure(ctx, claim, batchJobIDs, out, err)
	}

	entries, err := buildValidatedEntries(canonOwner, canonScope, proposals)
	if err != nil {
		return s.handlePhase2Failure(ctx, claim, batchJobIDs, out, err)
	}
	written := len(entries)
	if store, ok := s.store.(interface {
		CommitPhase2Detailed(context.Context, string, string, int64, string, []string, []c.PersonaLedgerEntry) (c.Phase2CommitResult, error)
	}); ok {
		var res c.Phase2CommitResult
		res, err = store.CommitPhase2Detailed(ctx, canonOwner, canonScope, claim.FencingToken, claim.OwnershipToken, batchJobIDs, entries)
		written = res.Written
		skips = append(skips, res.Skips...)
	} else if store, ok := s.store.(interface {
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

	if len(skips) > 0 {
		s.logPhase2GateSkips(canonScope, len(batchJobIDs), written, skips)
	}
	out.Committed = true
	out.Reason = reason
	out.ConsumedJobs = len(batchJobIDs)
	out.WrittenLedger = written
	out.SkippedProposals = len(skips)
	out.SkipReasons = skips
	return out, nil
}

func (s *Service) logPhase2GateSkips(canonScope string, consumedJobs, writtenLedger int, skips []c.PersonaGateSkip) {
	if s.cfg.Logger == nil || len(skips) == 0 {
		return
	}
	scopeKind := c.ConsolidationScopeGlobal
	if c.IsPrivateDMScope(canonScope) {
		scopeKind = "private_dm"
	}
	counts := make(map[c.PersonaGateSkip]int, len(skips))
	order := make([]c.PersonaGateSkip, 0, len(skips))
	for _, item := range skips {
		if counts[item] == 0 {
			order = append(order, item)
		}
		counts[item]++
	}
	for _, item := range order {
		s.cfg.Logger.Info("Phase 2 提案命中正常确定性门控，已跳过/延后",
			zap.String("scope_kind", scopeKind),
			zap.String("layer", string(item.Layer)),
			zap.String("reason", item.Reason),
			zap.Int("count", counts[item]),
			zap.Int("consumed_jobs", consumedJobs),
			zap.Int("written_ledger", writtenLedger),
		)
	}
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
	existingRelations []c.ActiveRelationSummary,
	history []c.GrowthCandidate,
) ([]c.GrowthCandidate, int, []c.PersonaGateSkip, error) {
	var collected []c.GrowthCandidate
	var skips []c.PersonaGateSkip
	var totalIn, totalOut int
	stepsExecuted := 0

	for step := 1; step <= s.cfg.Phase2MaxSteps; step++ {
		if err := workCtx.Err(); err != nil {
			return nil, stepsExecuted, nil, err
		}
		// 每步预留前复查实时前台压力：升高则释放租约仅跑维护，不记作失败退避。
		if s.pressure != nil {
			if degrade, reason := s.pressure.ShouldDegrade(workCtx); degrade {
				return nil, stepsExecuted, nil, phase2PressureDegradeError{reason: reason}
			}
		}
		// 首步及每步调用前均按真实 wire 载荷保守 UTF-8 字节上界+消息开销估算输入并预留输出，原子锁定日/小时及单轮 40k/8k 硬上限。
		estIn := estimatePhase2StepInputTokens(ownerPersonID, consolidationScope, step, s.cfg.Phase2MaxSteps, jobs, collected, existingRelations, history...)
		remOut := s.budget.MaxRunOutput() - totalOut
		if remOut <= 0 {
			return nil, stepsExecuted, nil, c.ErrGrowthBudgetExceeded
		}
		estOut := min(s.cfg.Phase2StepEstOutputTokens, remOut)
		resv, err := s.budget.Reserve(s.cfg.Clock().UTC(), totalIn, totalOut, estIn, estOut)
		if err != nil {
			return nil, stepsExecuted, nil, err
		}

		stepCtx, cancelStep := cleanCallContext(workCtx, s.cfg.CallTimeout)
		stepRes, callErr := s.consolidator.ConsolidateStep(stepCtx, c.GrowthConsolidateStepRequest{
			OwnerPersonID:      ownerPersonID,
			ConsolidationScope: consolidationScope,
			Step:               step,
			MaxSteps:           s.cfg.Phase2MaxSteps,
			Jobs:               jobs,
			History:            history,
			PriorCandidates:    collected,
			ExistingRelations:  existingRelations,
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
			return nil, stepsExecuted, nil, callErr
		}
		if settleErr != nil {
			return nil, stepsExecuted, nil, settleErr
		}

		// 自定义巩固器可能绕过 JSON 解析，在下一步复用前也必须隔离全局关系。
		if consolidationScope == c.ConsolidationScopeGlobal {
			count := stepRes.SkippedGlobalRelations
			for _, p := range stepRes.Proposals {
				if p.Layer != c.LayerL3Relation {
					collected = append(collected, p)
					continue
				}
				count++
			}
			for range count {
				skips = append(skips, c.PersonaGateSkip{Layer: c.LayerL3Relation, Reason: "global_self_l3_forbidden"})
			}
		} else {
			collected = append(collected, stepRes.Proposals...)
		}
		if stepRes.Done {
			return collected, stepsExecuted, skips, nil
		}
		if step == s.cfg.Phase2MaxSteps {
			return nil, stepsExecuted, nil, c.ErrGrowthStepLimitExceeded
		}
	}
	return collected, stepsExecuted, skips, nil
}

func estimatePhase2StepInputTokens(
	ownerPersonID, consolidationScope string,
	step, maxSteps int,
	jobs []c.GrowthExtractionJob,
	prior []c.GrowthCandidate,
	existingRelations []c.ActiveRelationSummary,
	history ...c.GrowthCandidate,
) int {
	sys, wrapped, _, err := c.BuildPhase2WireInputWithRelations(ownerPersonID, consolidationScope, step, maxSteps, jobs, prior, existingRelations, false, history...)
	if err == nil {
		return max(1, c.EstimateGrowthInputTokenUpperBound(sys, wrapped))
	}
	// 兜底保守估算（仅消费 ExtractedJSON，绝不回退 RawPayload）
	var b strings.Builder
	for _, j := range jobs {
		b.WriteByte('\n')
		b.WriteString(j.ID)
		if len(j.ExtractedJSON) > 0 {
			b.Write(j.ExtractedJSON)
		}
	}
	return max(1, c.EstimateGrowthInputTokenUpperBound(c.Phase2SystemInstruction(ownerPersonID, consolidationScope), b.String()))
}

// selectPhase2Batch 按单轮物理输入硬上限（maxPhysicalIn <= 40k）寻找最长可装下的前缀批次；
// 若首条单条即超过单轮物理硬上限，则返回 singleOversize=true 交由毒丸机制仅隔离该单条。
func selectPhase2Batch(
	ownerPersonID, consolidationScope string,
	maxSteps int,
	jobs []c.GrowthExtractionJob,
	existingRelations []c.ActiveRelationSummary,
	maxPhysicalIn int,
) ([]c.GrowthExtractionJob, bool) {
	if len(jobs) == 0 {
		return nil, false
	}
	if estimatePhase2StepInputTokens(ownerPersonID, consolidationScope, 1, maxSteps, jobs, nil, existingRelations) <= maxPhysicalIn {
		return jobs, false
	}
	if estimatePhase2StepInputTokens(ownerPersonID, consolidationScope, 1, maxSteps, jobs[:1], nil, existingRelations) > maxPhysicalIn {
		return nil, true
	}
	lo, hi := 1, len(jobs)-1
	best := 1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		if estimatePhase2StepInputTokens(ownerPersonID, consolidationScope, 1, maxSteps, jobs[:mid], nil, existingRelations) <= maxPhysicalIn {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return jobs[:best], false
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

func buildValidatedEntries(ownerPersonID, consolidationScope string, proposals []c.GrowthCandidate) ([]c.PersonaLedgerEntry, error) {
	entries := make([]c.PersonaLedgerEntry, 0, len(proposals))
	for _, cand := range proposals {
		var err error
		cand, err = c.NormalizeGrowthCandidate(cand)
		if err != nil {
			return nil, err
		}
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
			TargetLedgerID:     strings.TrimSpace(cand.TargetLedgerID),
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
