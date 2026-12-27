package growth_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/runtime/growth"
)

func TestGrowthPhase1LeaseExpiryAndFencingPreemption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID:                 "p1-job-1",
			Scope:              event.ScopePublic,
			ConsolidationScope: c.ConsolidationScopeGlobal,
			RawPayload:         "观众聊到喜欢深夜听雨声",
		}); err != nil {
			t.Fatal(err)
		}

		workerAStarted := make(chan struct{})
		workerAErrCh := make(chan error, 1)

		svcA := growth.NewService(growth.Config{
			WorkerID:       "worker-a",
			Phase1LeaseTTL: 90 * time.Second,
			CallTimeout:    3 * time.Minute,
		}, store, extractorFunc(func(ctx context.Context, req c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
			close(workerAStarted)
			// 模拟 Worker A 卡顿 100s，超过 90s 租约期限
			time.Sleep(100 * time.Second)
			return c.GrowthExtractionResult{
				Status:       "extracted",
				Summary:      "stale-worker-a-result",
				Candidates:   []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.rain", Statement: "旧结果"}},
				InputTokens:  100,
				OutputTokens: 50,
			}, nil
		}), nil, nil, nil)

		svcB := growth.NewService(growth.Config{
			WorkerID:       "worker-b",
			Phase1LeaseTTL: 90 * time.Second,
		}, store, extractorFunc(func(ctx context.Context, req c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
			return c.GrowthExtractionResult{
				Status:       "extracted",
				Summary:      "fresh-worker-b-result",
				Candidates:   []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.rain", Statement: "新结果"}},
				InputTokens:  120,
				OutputTokens: 60,
			}, nil
		}), nil, nil, nil)

		go func() {
			_, err := svcA.RunPhase1Once(context.Background())
			workerAErrCh <- err
		}()

		<-workerAStarted
		// 推进虚拟时钟 91s，使 Worker A 的 90s 租约过期
		time.Sleep(91 * time.Second)
		synctest.Wait()

		outB, err := svcB.RunPhase1Once(context.Background())
		if err != nil || !outB.Claimed || outB.Status != c.GrowthJobExtracted {
			t.Fatalf("Worker B 应在租约过期后成功接管，实际 out=%+v err=%v", outB, err)
		}

		// 等待 Worker A 在 100s 处醒来并写回：必须被 fencing_token CAS 拒绝
		errA := <-workerAErrCh
		if !errors.Is(errA, c.ErrFencingTokenMismatch) {
			t.Fatalf("旧 Worker A 写回必须返回 ErrFencingTokenMismatch，实际: %v", errA)
		}
		if got := string(store.jobs["p1-job-1"].ExtractedJSON); got == "" || json.Valid([]byte(got)) && store.jobs["p1-job-1"].OwnershipToken != "worker-b" {
			t.Fatalf("Worker B 写入结果不应被旧 Worker 覆盖，实际 owner=%s json=%s", store.jobs["p1-job-1"].OwnershipToken, got)
		}
	})
}

func TestGrowthPhase2HeartbeatAndPreemptionCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		seedReadyPhase2Jobs(t, store)

		// 1. 110s 长耗时推理期间，30s 心跳持续续租，最终成功提交
		svc := growth.NewService(growth.Config{
			WorkerID:          "worker-hb",
			Phase2LeaseTTL:    90 * time.Second,
			HeartbeatInterval: 30 * time.Second,
			CallTimeout:       3 * time.Minute,
		}, store, nil, consolidatorFunc(func(ctx context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			select {
			case <-time.After(110 * time.Second):
			case <-ctx.Done():
				return c.GrowthStepResult{}, ctx.Err()
			}
			return c.GrowthStepResult{
				Done: true,
				Proposals: []c.GrowthCandidate{
					{Layer: c.LayerL2Pref, CanonicalKey: "pref.music", Statement: "喜欢舒缓钢琴曲"},
				},
				InputTokens:  500,
				OutputTokens: 120,
			}, nil
		}), nil, nil)

		out, err := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if err != nil || !out.Committed || out.WrittenLedger != 1 {
			t.Fatalf("带 30s 心跳的长耗时巩固应成功提交，实际 out=%+v err=%v", out, err)
		}
		if store.renewCount < 3 {
			t.Fatalf("110s 内 30s 心跳应至少续租 3 次，实际 %d", store.renewCount)
		}
	})

	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		seedReadyPhase2Jobs(t, store)
		store.preemptNext = true // 首次 30s 心跳时模拟被其他 Worker 抢占

		ctxCancelled := false
		svc := growth.NewService(growth.Config{
			WorkerID:          "worker-preempted",
			Phase2LeaseTTL:    90 * time.Second,
			HeartbeatInterval: 30 * time.Second,
			CallTimeout:       3 * time.Minute,
		}, store, nil, consolidatorFunc(func(ctx context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			select {
			case <-time.After(100 * time.Second):
				return c.GrowthStepResult{Done: true}, nil
			case <-ctx.Done():
				ctxCancelled = true
				return c.GrowthStepResult{}, ctx.Err()
			}
		}), nil, nil)

		_, err := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if !errors.Is(err, c.ErrFencingTokenMismatch) {
			t.Fatalf("心跳感知抢占后应返回 ErrFencingTokenMismatch，实际: %v", err)
		}
		if !ctxCancelled {
			t.Fatalf("心跳感知失租后应立即取消在途推理上下文")
		}
	})
}

func TestGrowthPhase2PoisonPillBackoffToDeadLetter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		seedReadyPhase2Jobs(t, store)

		boom := errors.New("poison_parse_failure")
		svc := growth.NewService(growth.Config{WorkerID: "worker-poison"}, store, nil,
			consolidatorFunc(func(ctx context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
				return c.GrowthStepResult{}, boom
			}), nil, nil)

		expectedDelays := []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour}
		for i, wantDelay := range expectedDelays {
			out, err := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
			if !errors.Is(err, boom) || out.DeadLetter {
				t.Fatalf("第 %d 次失败应进入 backoff 而非 dead_letter: out=%+v err=%v", i+1, out, err)
			}
			// 在退避期间模拟同作用域新到达 5 条健康窗口，验证最终死信仅隔离原失败批次而不波及新窗口
			if i == 0 {
				tMid := time.Now().UTC().Add(-45 * time.Minute)
				for k := 0; k < 5; k++ {
					ts := tMid.Add(time.Duration(k) * time.Minute)
					if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
						ID:                 "healthy-" + string(rune('a'+k)),
						Scope:              c.GrowthScopeSelf,
						ConsolidationScope: c.ConsolidationScopeGlobal,
						Status:             c.GrowthJobExtracted,
						ExtractedAt:        &ts,
						CreatedAt:          ts,
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			// 退避未到期时不可抢占
			time.Sleep(wantDelay - time.Minute)
			outEarly, errEarly := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
			if errEarly != nil || outEarly.Acquired {
				t.Fatalf("第 %d 次退避未满 %v 不应获租: out=%+v err=%v", i+1, wantDelay, outEarly, errEarly)
			}
			time.Sleep(time.Minute)
		}

		// 第 4 次连续失败：仅将原批次隔离为 dead_letter 并释放作用域，退避期间新到的健康批次不受牵连且可正常巩固
		outDead, errDead := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if !errors.Is(errDead, boom) || !outDead.DeadLetter {
			t.Fatalf("第 4 次连续失败应将毒丸批次转入 dead_letter，实际 out=%+v err=%v", outDead, errDead)
		}
		l := store.leases[leaseKey("person:owner", c.ConsolidationScopeGlobal)]
		if l.Status != c.GrowthLeaseIdle || len(l.DeadLetterPayload) == 0 {
			t.Fatalf("毒丸批次隔离后租约应释放为 idle 且保留结构化 dead_letter 载荷: %+v", l)
		}
		for i := 0; i < 5; i++ {
			id := "ext-" + string(rune('a'+i))
			if store.jobs[id].Status != c.GrowthJobDeadLetter {
				t.Fatalf("原毒丸批次作业 %s 应置为 dead_letter，实际 %s", id, store.jobs[id].Status)
			}
			hid := "healthy-" + string(rune('a'+i))
			if store.jobs[hid].Status != c.GrowthJobExtracted {
				t.Fatalf("退避期间新到达的健康作业 %s 不应被原毒丸批次牵连死信，实际 %s", hid, store.jobs[hid].Status)
			}
		}

		svcHealthy := growth.NewService(growth.Config{WorkerID: "worker-healthy"}, store, nil,
			consolidatorFunc(func(ctx context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
				if len(req.Jobs) != 5 || req.Jobs[0].ID != "healthy-a" {
					t.Fatalf("后续巩固应仅消费健康批次而非已死信批次: %+v", req.Jobs)
				}
				return c.GrowthStepResult{
					Done:         true,
					Proposals:    []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.ok", Statement: "健康窗口偏好"}},
					InputTokens:  300,
					OutputTokens: 80,
				}, nil
			}), nil, nil)
		outAfter, errAfter := svcHealthy.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if errAfter != nil || !outAfter.Committed || outAfter.ConsumedJobs != 5 {
			t.Fatalf("隔离原毒丸批次后同作用域后续正常批次应成功巩固: out=%+v err=%v", outAfter, errAfter)
		}
	})
}

func TestGrowthBudgetCapStepLimitHookStripAndDegradation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type externalHookKey struct{}

		// 1. 预算熔断（单次 > 40k in / > 8k out 与日预算 <= 15%）+ 外部 Hook 剥离
		store := newMemGrowthStore()
		seedReadyPhase2Jobs(t, store)
		maint := &recordingMaint{}

		var sawHookVal any
		svc := growth.NewService(growth.Config{
			WorkerID:              "worker-budget",
			TotalDailyTokenBudget: 100_000, // 15% 硬上限 = 15,000
			DailyBudgetShare:      0.80,    // 超配会被自动钳位至 0.15
			MaxRunInputTokens:     99_000,  // 超配会被自动钳位至 40,000
			MaxRunOutputTokens:    20_000,  // 超配会被自动钳位至 8,000
			Phase2MaxSteps:        10,      // 超配会被自动钳位至 3
		}, store, nil, consolidatorFunc(func(ctx context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			sawHookVal = ctx.Value(externalHookKey{})
			// 返回超过 8,000 输出上限，触发单次硬上限熔断
			return c.GrowthStepResult{Done: true, InputTokens: 1000, OutputTokens: 8001}, nil
		}), nil, maint)

		if svc.Budget().DailyCap() != 15_000 || svc.Budget().MaxRunInput() != 40_000 || svc.Budget().MaxRunOutput() != 8_000 {
			t.Fatalf("预算参数未按规格硬钳位: cap=%d in=%d out=%d",
				svc.Budget().DailyCap(), svc.Budget().MaxRunInput(), svc.Budget().MaxRunOutput())
		}

		parentWithHook := context.WithValue(context.Background(), externalHookKey{}, "do-not-inherit-hook")
		out, err := svc.RunPhase2Once(parentWithHook, "person:owner", c.ConsolidationScopeGlobal)
		if !errors.Is(err, c.ErrGrowthBudgetExceeded) || !out.Degraded || !out.SkippedLLM {
			t.Fatalf("超单次输出上限应熔断降级，实际 out=%+v err=%v", out, err)
		}
		if sawHookVal != nil {
			t.Fatalf("外部对话 Hook Context Value 必须被完全剥离，实际读到: %v", sawHookVal)
		}
		if maint.calls.Load() != 1 {
			t.Fatalf("预算熔断后应触发确定性维护回调，实际次数 %d", maint.calls.Load())
		}

		// 2. 推理步数硬上限 <= 3
		store2 := newMemGrowthStore()
		seedReadyPhase2Jobs(t, store2)
		stepsCalled := 0
		svcStep := growth.NewService(growth.Config{
			WorkerID:       "worker-steps",
			Phase2MaxSteps: 99, // 自动钳位至 3
		}, store2, nil, consolidatorFunc(func(ctx context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			stepsCalled++
			return c.GrowthStepResult{Done: false, InputTokens: 100, OutputTokens: 50}, nil
		}), nil, nil)

		outStep, errStep := svcStep.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if !errors.Is(errStep, c.ErrGrowthStepLimitExceeded) || stepsCalled != 3 || outStep.StepsExecuted != 3 {
			t.Fatalf("Phase 2 推理步数必须硬止于 3 步，实际 steps=%d out=%+v err=%v", stepsCalled, outStep, errStep)
		}

		// 3. 前台高负载/额度紧张时自动降级跳过 LLM，仅跑纯确定性维护
		maintDeg := &recordingMaint{}
		llmCalled := false
		svcDeg := growth.NewService(growth.Config{WorkerID: "worker-deg"}, store2,
			extractorFunc(func(context.Context, c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
				llmCalled = true
				return c.GrowthExtractionResult{Status: "noop"}, nil
			}),
			consolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
				llmCalled = true
				return c.GrowthStepResult{Done: true}, nil
			}),
			staticPressure{degrade: true, reason: "foreground_high_qps"},
			maintDeg,
		)

		p1Out, err := svcDeg.RunPhase1Once(context.Background())
		if err != nil || !p1Out.Degraded || !p1Out.SkippedLLM {
			t.Fatalf("高负载下 Phase 1 应降级跳过 LLM: out=%+v err=%v", p1Out, err)
		}
		p2Out, err := svcDeg.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if err != nil || !p2Out.Degraded || !p2Out.SkippedLLM {
			t.Fatalf("高负载下 Phase 2 应降级跳过 LLM: out=%+v err=%v", p2Out, err)
		}
		if llmCalled {
			t.Fatalf("降级模式下严禁调用任何 LLM 接口")
		}
		if maintDeg.calls.Load() != 2 {
			t.Fatalf("降级模式下应执行确定性维护 2 次，实际 %d", maintDeg.calls.Load())
		}
	})
}

type retryLookupFailure struct {
	*memGrowthStore
	err error
}

func (s retryLookupFailure) ListPendingExtractionsByIDs(context.Context, string, string, []string) ([]c.GrowthExtractionJob, error) {
	return nil, s.err
}

func TestGrowthPhase2InvalidatedRetryBatchResetAndPaginationSafety(t *testing.T) {
	// 1. 原失败批次全部真正失效（如撤权过滤）时，按租约 CAS 清零失败计数并重新调度，新健康批次绝不继承旧失败计数
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		seedReadyPhase2Jobs(t, store) // ext-a..ext-e

		boom := errors.New("transient_llm_error")
		svc := growth.NewService(growth.Config{WorkerID: "worker-reset"}, store, nil,
			consolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
				return c.GrowthStepResult{}, boom
			}), nil, nil)

		// 失败 3 次（consecutive_failures=3，下一次若继承将立刻转死信）
		for i, wait := range []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour} {
			if _, err := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal); !errors.Is(err, boom) {
				t.Fatalf("第 %d 次预期失败，实际: %v", i+1, err)
			}
			time.Sleep(wait)
		}

		// 模拟原失败批次 ext-a..ext-e 全部失效（如被撤权/撤回不再处于 extracted），同时同作用域存在新健康批次
		for i := 0; i < 5; i++ {
			store.jobs["ext-"+string(rune('a'+i))].Status = c.GrowthJobNoop
		}
		tNew := time.Now().UTC().Add(-45 * time.Minute)
		for i := 0; i < 5; i++ {
			ts := tNew.Add(time.Duration(i) * time.Minute)
			if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
				ID:                 "fresh-" + string(rune('a'+i)),
				Scope:              c.GrowthScopeSelf,
				ConsolidationScope: c.ConsolidationScopeGlobal,
				Status:             c.GrowthJobExtracted,
				ExtractedAt:        &ts,
				CreatedAt:          ts,
			}); err != nil {
				t.Fatal(err)
			}
		}

		// 撤权后的首次复查遇到临时查询错误，不能把它记作原批次的第四次失败。
		lease := store.leases[leaseKey(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)]
		before := string(lease.DeadLetterPayload)
		lookupErr := errors.New("临时查询失败")
		probe := growth.NewService(growth.Config{WorkerID: "worker-probe"}, retryLookupFailure{store, lookupErr}, nil,
			consolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
				t.Fatal("查询失败时不应调用模型")
				return c.GrowthStepResult{}, nil
			}), nil, nil)
		out, err := probe.RunPhase2Once(t.Context(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
		if !errors.Is(err, lookupErr) || out.DeadLetter || lease.Status != c.GrowthLeaseIdle ||
			lease.LeaseUntil != nil || lease.ConsecutiveFailures != 3 || before == "" || string(lease.DeadLetterPayload) != before {
			t.Fatalf("查询失败应仅释放租约并保留重试批次，状态=%s 次数=%d err=%v", lease.Status, lease.ConsecutiveFailures, err)
		}

		// 本轮应检测到原失败批次真正失效，按 CAS 清零失败状态并释放租约回 idle
		resetOut, err := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if err != nil || resetOut.Reason != "retry_batch_invalidated_reset" {
			t.Fatalf("原失败批次全部失效时应清零失败状态并重调度，实际 out=%+v err=%v", resetOut, err)
		}
		l := store.leases[leaseKey("person:owner", c.ConsolidationScopeGlobal)]
		if l.Status != c.GrowthLeaseIdle || l.ConsecutiveFailures != 0 || len(l.DeadLetterPayload) != 0 {
			t.Fatalf("清零后租约应为 idle 且 consecutive_failures=0，实际: %+v", l)
		}

		// 下一轮新健康批次首次失败只能进入 5m backoff（consecutive_failures=1），绝不得继承旧计数直接死信
		freshOut, err := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if !errors.Is(err, boom) || freshOut.DeadLetter {
			t.Fatalf("新健康批次首次失败不应继承旧失败计数转死信，实际 out=%+v err=%v", freshOut, err)
		}
		if l.ConsecutiveFailures != 1 || store.jobs["fresh-a"].Status != c.GrowthJobExtracted {
			t.Fatalf("新健康批次首次失败后应处于第 1 次退避且作业未被死信，实际 failures=%d status=%s",
				l.ConsecutiveFailures, store.jobs["fresh-a"].Status)
		}
	})

	// 2. 分页防误判：当分页上限较小时（Phase2BatchLimit=5）且前页被更早作业占满，原重试批次仍在库中有效，不得误清零失败计数
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		tRetry := time.Now().UTC().Add(-40 * time.Minute)
		for i := 0; i < 5; i++ {
			ts := tRetry.Add(time.Duration(i) * time.Minute)
			if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
				ID:                 "retry-" + string(rune('a'+i)),
				Scope:              c.GrowthScopeSelf,
				ConsolidationScope: c.ConsolidationScopeGlobal,
				Status:             c.GrowthJobExtracted,
				ExtractedAt:        &ts,
				CreatedAt:          ts,
			}); err != nil {
				t.Fatal(err)
			}
		}

		boom := errors.New("poison_still_present")
		svc := growth.NewService(growth.Config{
			WorkerID:         "worker-page-safe",
			Phase2BatchLimit: 5,
		}, store, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			if len(req.Jobs) != 5 || req.Jobs[0].ID != "retry-a" {
				t.Errorf("重试应精确命中原失败批次 retry-a..e，实际: %+v", req.Jobs)
			}
			return c.GrowthStepResult{}, boom
		}), nil, nil)

		for i, wait := range []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour} {
			if _, err := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal); !errors.Is(err, boom) {
				t.Fatalf("第 %d 次预期失败，实际: %v", i+1, err)
			}
			// 在第 1 次退避时向队列头部插入 6 条任务，使分页前 5 条全为 older-* 而非 retry-*
			if i == 0 {
				tOlder := tRetry.Add(-2 * time.Hour)
				oldOrder := make([]string, 0, len(store.jobOrder)+6)
				for k := 0; k < 6; k++ {
					id := "older-" + string(rune('a'+k))
					ts := tOlder.Add(time.Duration(k) * time.Minute)
					store.jobs[id] = &c.GrowthExtractionJob{
						ID:                 id,
						Scope:              c.GrowthScopeSelf,
						ConsolidationScope: c.ConsolidationScopeGlobal,
						Status:             c.GrowthJobExtracted,
						ExtractedAt:        &ts,
						CreatedAt:          ts,
					}
					oldOrder = append(oldOrder, id)
				}
				store.jobOrder = append(oldOrder, store.jobOrder...)
			}
			time.Sleep(wait)
		}

		// 第 4 次失败应精确查到原 retry-a..e 并仅将其死信，绝不能因分页前 5 条全是 older-* 而误判失效并清零计数
		out4, err := svc.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if !errors.Is(err, boom) || !out4.DeadLetter {
			t.Fatalf("原批次仍有效时第 4 次失败必须正常死信而非因分页误判清零，实际 out=%+v err=%v", out4, err)
		}
		if store.jobs["retry-a"].Status != c.GrowthJobDeadLetter || store.jobs["older-a"].Status != c.GrowthJobExtracted {
			t.Fatalf("应仅死信 retry-* 而保留 older-* 为 extracted: retry=%s older=%s",
				store.jobs["retry-a"].Status, store.jobs["older-a"].Status)
		}
	})
}
