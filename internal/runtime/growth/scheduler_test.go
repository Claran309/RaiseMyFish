package growth_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/growth"
)

func TestGrowthBudgetAtomicReservationHourlyCapAndConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 1. 并发原子预留：小时上限 3000（日上限 15000），8 协程同时申请每份 1000，最多 3 份放行且永不超支
		pool := growth.NewBudgetPool(100_000, 20_000, 0.15, 40_000, 8_000)
		if pool.DailyCap() != 15_000 || pool.HourlyCap() != 3_000 {
			t.Fatalf("预算上限错误: daily=%d hourly=%d", pool.DailyCap(), pool.HourlyCap())
		}
		now := time.Date(2026, 12, 26, 10, 15, 0, 0, time.UTC)

		// 零估算必须拒绝
		if _, err := pool.Reserve(now, 0, 0, 0, 0); !errors.Is(err, c.ErrGrowthBudgetExceeded) {
			t.Fatalf("零估算预留必须拒绝，实际: %v", err)
		}

		var okCount atomic.Int32
		var wg sync.WaitGroup
		resCh := make(chan *growth.BudgetReservation, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := pool.Reserve(now, 0, 0, 600, 400)
				if err == nil {
					okCount.Add(1)
					resCh <- r
				}
			}()
		}
		wg.Wait()
		close(resCh)
		if okCount.Load() != 3 {
			t.Fatalf("并发预留应严格放行 3 份（3000/1000），实际 %d", okCount.Load())
		}
		if dRes, hRes := pool.Reserved(now); dRes != 3000 || hRes != 3000 {
			t.Fatalf("在途预留应为 (3000,3000)，实际 (%d,%d)", dRes, hRes)
		}

		// 结算实际仅用 300/份 -> 释放未用额度后，本小时剩余 2100，可再放行 2 份
		for r := range resCh {
			if _, _, err := pool.Settle(r, 0, 0, 200, 100, false); err != nil {
				t.Fatalf("结算失败: %v", err)
			}
		}
		if pool.HourlyUsed(now) != 900 || pool.HourlyRemaining(now) != 2100 {
			t.Fatalf("结算后小时用量/余额异常: used=%d rem=%d", pool.HourlyUsed(now), pool.HourlyRemaining(now))
		}

		// 耗尽本小时后，推进至下一小时应自动恢复小时配额（日配额仍受约束）
		rBig, err := pool.Reserve(now, 0, 0, 1500, 600)
		if err != nil {
			t.Fatalf("剩余 2100 应允许预留: %v", err)
		}
		if _, _, err := pool.Settle(rBig, 0, 0, 1500, 600, false); err != nil {
			t.Fatalf("结算失败: %v", err)
		}
		if _, err := pool.Reserve(now, 0, 0, 100, 100); !errors.Is(err, c.ErrGrowthBudgetExceeded) {
			t.Fatalf("小时耗尽后应阻断新预留，实际: %v", err)
		}
		nextHour := now.Add(time.Hour)
		if rNext, err := pool.Reserve(nextHour, 0, 0, 100, 100); err != nil {
			t.Fatalf("跨小时后应放行新预留，实际: %v", err)
		} else {
			pool.Release(rNext)
		}

		// 并发超报：两路同时预留占满小时配额 3000，其中一路超报输入导致 used+reserved > hourlyCap 必须报错
		poolOver := growth.NewBudgetPool(100_000, 20_000, 0.15, 40_000, 8_000) // hourlyCap=3000
		r1, err := poolOver.Reserve(now, 0, 0, 1000, 500)
		if err != nil {
			t.Fatalf("预留 r1 失败: %v", err)
		}
		r2, err := poolOver.Reserve(now, 0, 0, 1000, 500)
		if err != nil {
			t.Fatalf("预留 r2 失败: %v", err)
		}
		if _, _, err := poolOver.Settle(r1, 0, 0, 1400, 500, false); !errors.Is(err, c.ErrGrowthBudgetExceeded) {
			t.Fatalf("并发超报导致 used+reserved > hourlyCap 应返回 ErrGrowthBudgetExceeded，实际: %v", err)
		}
		poolOver.Release(r2)
	})

	// 2. Phase 1 并发预留 + 传给 LLM 的 MaxInput/MaxOutput <= 实际预留 + 超报拦截 + Phase 2 首步真实输入估算拦截
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		for i := 0; i < 3; i++ {
			if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
				ID:         "p1-conc-" + string(rune('a'+i)),
				Scope:      event.ScopePublic,
				RawPayload: strings.Repeat("今天聊了晚霞和热茶 ", 40),
			}); err != nil {
				t.Fatal(err)
			}
		}

		// 小时预算 3000（每日 15000），Phase 1 保守字节预留 estIn(~1800) + estOut(512) > 2000 -> 并发只能放行 1 个在途 LLM 调用
		started := make(chan struct{}, 3)
		unblock := make(chan struct{})
		var llmCalls atomic.Int32
		var svc *growth.Service
		svc = growth.NewService(growth.Config{
			WorkerID:               "worker-p1-budget",
			TotalDailyTokenBudget:  100_000, // 15% = 15,000
			TotalHourlyTokenBudget: 20_000,  // 15% = 3,000
			Phase1EstOutputTokens:  512,
		}, store, extractorFunc(func(ctx context.Context, req c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
			llmCalls.Add(1)
			_, hRes := svc.Budget().Reserved(time.Now().UTC())
			if int64(req.MaxInputTokens+req.MaxOutputTokens) > hRes || req.MaxOutputTokens > 512 {
				t.Errorf("Phase 1 传给 LLM 的 MaxInput/MaxOutput(%d+%d) 超过实际预留(%d)", req.MaxInputTokens, req.MaxOutputTokens, hRes)
			}
			started <- struct{}{}
			<-unblock
			return c.GrowthExtractionResult{Status: "noop", Reason: "ok", InputTokens: 120, OutputTokens: 80}, nil
		}), nil, nil, nil)

		var wg sync.WaitGroup
		var budgetRejects atomic.Int32
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := svc.RunPhase1Once(context.Background())
				if errors.Is(err, c.ErrGrowthBudgetExceeded) {
					budgetRejects.Add(1)
				}
			}()
		}
		<-started
		synctest.Wait()
		close(unblock)
		wg.Wait()

		if llmCalls.Load() != 1 || budgetRejects.Load() != 1 {
			t.Fatalf("Phase 1 并发预留应仅放行 1 次 LLM 并拒绝 1 次，实际 llm=%d rejected=%d", llmCalls.Load(), budgetRejects.Load())
		}

		// Phase 1 LLM 超报输出（> req.MaxOutputTokens）必须被结算拦截并降级，不得标记完成
		storeP1Over := newMemGrowthStore()
		if err := storeP1Over.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID:         "p1-over-1",
			Scope:      event.ScopePublic,
			RawPayload: "测试 Phase 1 超报输出",
		}); err != nil {
			t.Fatal(err)
		}
		svcP1Over := growth.NewService(growth.Config{
			WorkerID:              "worker-p1-over",
			Phase1EstOutputTokens: 256,
		}, storeP1Over, extractorFunc(func(_ context.Context, req c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
			if req.MaxOutputTokens != 256 {
				t.Errorf("Phase 1 MaxOutputTokens 应等于预留 256，实际 %d", req.MaxOutputTokens)
			}
			return c.GrowthExtractionResult{Status: "noop", InputTokens: 50, OutputTokens: 300}, nil
		}), nil, nil, nil)
		if outP1, errP1 := svcP1Over.RunPhase1Once(context.Background()); !errors.Is(errP1, c.ErrGrowthBudgetExceeded) || !outP1.Degraded {
			t.Fatalf("Phase 1 超报输出应返回 ErrGrowthBudgetExceeded 并降级: out=%+v err=%v", outP1, errP1)
		}
		if storeP1Over.jobs["p1-over-1"].Status == c.GrowthJobExtracted || storeP1Over.jobs["p1-over-1"].Status == c.GrowthJobNoop {
			t.Fatalf("Phase 1 超报后作业不得标记完成，实际状态 %s", storeP1Over.jobs["p1-over-1"].Status)
		}

		// Phase 2 传给 LLM 的 MaxInput/MaxOutput 不得超过实际预留，超报输出必须拦截并拒绝提交
		storeP2Over := newMemGrowthStore()
		seedReadyPhase2Jobs(t, storeP2Over)
		var svcP2Over *growth.Service
		svcP2Over = growth.NewService(growth.Config{
			WorkerID:                  "worker-p2-over",
			Phase2StepEstOutputTokens: 400,
		}, storeP2Over, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			_, hRes := svcP2Over.Budget().Reserved(time.Now().UTC())
			if int64(req.MaxInputTokens+req.MaxOutputTokens) > hRes || req.MaxOutputTokens != 400 {
				t.Errorf("Phase 2 传给 LLM 的 MaxInput/MaxOutput(%d+%d) 超过实际预留(%d)", req.MaxInputTokens, req.MaxOutputTokens, hRes)
			}
			return c.GrowthStepResult{Done: true, InputTokens: 100, OutputTokens: 450}, nil
		}), nil, nil)
		if outP2, errP2 := svcP2Over.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal); !errors.Is(errP2, c.ErrGrowthBudgetExceeded) || outP2.Committed || !outP2.Degraded {
			t.Fatalf("Phase 2 超报输出应返回 ErrGrowthBudgetExceeded 且不提交: out=%+v err=%v", outP2, errP2)
		}

		// Phase 2 首步超大负载必须在调用 LLM 前即被单轮输入估算拦截
		storeOversize := newMemGrowthStore()
		ts := time.Now().UTC().Add(-2 * time.Hour)
		hugePayload := strings.Repeat("超长经历文本内容用于测试首步真实输入估算拦截 ", 3000)
		for i := 0; i < 5; i++ {
			if err := storeOversize.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
				ID:            "huge-" + string(rune('a'+i)),
				Scope:         c.GrowthScopeSelf,
				Status:        c.GrowthJobExtracted,
				ExtractedAt:   &ts,
				CreatedAt:     ts,
				ExtractedJSON: []byte(`{"status":"extracted","summary":"` + hugePayload + `"}`),
			}); err != nil {
				t.Fatal(err)
			}
		}
		p2LLMCalls := 0
		svcOversize := growth.NewService(growth.Config{
			WorkerID:              "worker-p2-oversize",
			TotalDailyTokenBudget: 1_000_000,
		}, storeOversize, nil, consolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			p2LLMCalls++
			return c.GrowthStepResult{Done: true}, nil
		}), nil, nil)
		out, err := svcOversize.RunPhase2Once(context.Background(), "person:owner", c.ConsolidationScopeGlobal)
		if !errors.Is(err, c.ErrGrowthBudgetExceeded) || p2LLMCalls != 0 || !out.SkippedLLM {
			t.Fatalf("Phase 2 首步超额输入应在调用 LLM 前拦截: llm=%d out=%+v err=%v", p2LLMCalls, out, err)
		}
	})
}

func TestGrowthGlobalLeaseUnificationExpiredLeaseAndCommitIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		seedReadyPhase2Jobs(t, store)

		// F3: 不同 owner 请求 global_self 必须命中同一全局单行租约，且传入原 owner 也能兼容续租/提交
		lease1, err := store.AcquirePhase2Lease(context.Background(), "person:alice", c.ConsolidationScopeGlobal, "w1", 90*time.Second)
		if err != nil || lease1 == nil || lease1.Lease.OwnerPersonID != c.ConsolidationGlobalOwner {
			t.Fatalf("首个 global_self 租约应归一至 %s，实际 lease=%+v err=%v", c.ConsolidationGlobalOwner, lease1, err)
		}
		if lease2, err := store.AcquirePhase2Lease(context.Background(), "person:bob", c.ConsolidationScopeGlobal, "w2", 90*time.Second); err != nil || lease2 != nil {
			t.Fatalf("不同 owner 不得并发获取第二个 global_self 租约: lease2=%+v err=%v", lease2, err)
		}
		if _, err := store.RenewPhase2Lease(context.Background(), "person:alice", c.ConsolidationScopeGlobal, lease1.FencingToken, lease1.OwnershipToken, 90*time.Second); err != nil {
			t.Fatalf("global_self 归一化应兼容原调用方传入 owner 续租，实际: %v", err)
		}

		// F3: 消费作业数量不符必须整笔回滚（不写入 ledger）
		badCommitErr := store.CommitPhase2Consolidation(
			context.Background(),
			c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal,
			lease1.FencingToken, lease1.OwnershipToken,
			[]string{"ext-a", "missing-job"},
			[]c.PersonaLedgerEntry{{ID: "pl-rollback", Scope: c.GrowthScopeSelf, Layer: c.LayerL2Pref, CanonicalKey: "pref.rb", Statement: "不应落盘"}},
		)
		if !errors.Is(badCommitErr, c.ErrGrowthConsumeMismatch) {
			t.Fatalf("消费数量不符应返回 ErrGrowthConsumeMismatch，实际: %v", badCommitErr)
		}
		if len(store.ledger) != 0 || store.jobs["ext-a"].Status != c.GrowthJobExtracted {
			t.Fatalf("消费数量不符必须整笔回滚: ledger=%d status=%s", len(store.ledger), store.jobs["ext-a"].Status)
		}

		// 过期租约即使无其他 Worker 抢占，Phase 1/2 的续租/提交/失败/归还都必须拒绝
		if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID:         "p1-exp-only",
			Scope:      event.ScopePublic,
			RawPayload: "测试 Phase 1 过期租约拒绝",
		}); err != nil {
			t.Fatal(err)
		}
		p1Claim, err := store.ClaimPhase1Job(context.Background(), "w-p1-exp", 90*time.Second)
		if err != nil || p1Claim == nil {
			t.Fatalf("认领 Phase 1 失败: %+v %v", p1Claim, err)
		}
		time.Sleep(91 * time.Second)
		if err := store.CompletePhase1Job(context.Background(), "p1-exp-only", p1Claim.FencingToken, p1Claim.OwnershipToken, c.GrowthExtractionResult{Status: "noop"}); !errors.Is(err, c.ErrFencingTokenMismatch) {
			t.Fatalf("过期 Phase 1 租约 Complete 必须被拒，实际: %v", err)
		}
		if err := store.FailPhase1Job(context.Background(), "p1-exp-only", p1Claim.FencingToken, p1Claim.OwnershipToken, "err", nil, false); !errors.Is(err, c.ErrFencingTokenMismatch) {
			t.Fatalf("过期 Phase 1 租约 Fail 必须被拒，实际: %v", err)
		}
		if _, err := store.RenewPhase2Lease(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, lease1.FencingToken, lease1.OwnershipToken, 90*time.Second); !errors.Is(err, c.ErrFencingTokenMismatch) {
			t.Fatalf("过期租约续租必须被拒，实际: %v", err)
		}
		if err := store.CommitPhase2Consolidation(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, lease1.FencingToken, lease1.OwnershipToken, []string{"ext-a"}, nil); !errors.Is(err, c.ErrFencingTokenMismatch) {
			t.Fatalf("过期租约提交必须被拒，实际: %v", err)
		}
		if err := store.FailPhase2Lease(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, lease1.FencingToken, lease1.OwnershipToken, "err", nil, false, nil, nil); !errors.Is(err, c.ErrFencingTokenMismatch) {
			t.Fatalf("过期租约失败标记必须被拒，实际: %v", err)
		}
		if err := store.ReleasePhase2Lease(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, lease1.FencingToken, lease1.OwnershipToken); !errors.Is(err, c.ErrFencingTokenMismatch) {
			t.Fatalf("过期租约归还必须被拒，实际: %v", err)
		}

		// F2 + §1.2/2.3: 私聊租约尝试直接提交全局 L2 或 L5_STATE 都必须在仓储事务内被强校验拦截
		privLease, err := store.AcquirePhase2Lease(context.Background(), "person:azhe", c.PrivateDMScope("person:azhe"), "w-priv", 90*time.Second)
		if err != nil || privLease == nil {
			t.Fatalf("获取私聊租约失败: %+v %v", privLease, err)
		}
		if err := store.CommitPhase2Consolidation(
			context.Background(),
			"person:azhe", c.PrivateDMScope("person:azhe"),
			privLease.FencingToken, privLease.OwnershipToken,
			nil,
			[]c.PersonaLedgerEntry{{ID: "pl-esc", Scope: c.GrowthScopeSelf, Layer: c.LayerL2Pref, CanonicalKey: "pref.leak", Statement: "私聊越权写全局"}},
		); !errors.Is(err, c.ErrGrowthScopeViolation) {
			t.Fatalf("私聊租约写全局 L2 应返回 ErrGrowthScopeViolation，实际: %v", err)
		}
		if err := store.CommitPhase2Consolidation(
			context.Background(),
			"person:azhe", c.PrivateDMScope("person:azhe"),
			privLease.FencingToken, privLease.OwnershipToken,
			nil,
			[]c.PersonaLedgerEntry{{ID: "pl-priv-l5", OwnerPersonID: "person:azhe", Scope: event.ScopeUserPrivate, Layer: c.LayerL5State, CanonicalKey: "state.mood", Statement: "私聊禁止写 L5_STATE"}},
		); !errors.Is(err, c.ErrGrowthScopeViolation) {
			t.Fatalf("私聊租约写 L5_STATE 应返回 ErrGrowthScopeViolation，实际: %v", err)
		}
		if len(store.ledger) != 0 {
			t.Fatalf("越权提交被拒后 ledger 必须保持 0 条，实际 %d", len(store.ledger))
		}
	})
}

func TestGrowthTriggerQuietWindowSettlementConsolidationAndAsyncLoopE2E(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		baseTime := time.Now().UTC()

		// 构造可注入触发源：包含静默事件、0014 L2 触发信号与一条应被排除的 system 信号
		feed := triggerFeedFunc(func(_ context.Context, now time.Time, quiet time.Duration, _ int) ([]c.GrowthTriggerEvent, error) {
			return []c.GrowthTriggerEvent{
				{
					Source:              c.GrowthTriggerQuietWindow,
					SignalKey:           "quiet-win-1",
					Scope:               event.ScopePublic,
					Channel:             event.ChannelLive,
					ThreadID:            "live:room:100",
					WindowStart:         baseTime.Add(-30 * time.Minute),
					WindowEnd:           baseTime,
					LastActivityAt:      baseTime,
					SourceExperienceIDs: []string{"exp-q1"},
					RawPayload:          "静默窗口对话：喜欢夜宵煎饺",
				},
				{
					Source:              c.GrowthTriggerL2Signal,
					SignalKey:           "l2-sig-1",
					Scope:               event.ScopeRoom,
					Channel:             event.ChannelQQ,
					ThreadID:            "qq:group:200",
					WindowStart:         baseTime.Add(-10 * time.Minute),
					WindowEnd:           baseTime,
					LastActivityAt:      baseTime,
					SourceExperienceIDs: []string{"exp-l2-1"},
					RawPayload:          "0014 触发信号：群聊聊到桂花茶",
					TriggerKind:         c.ExperienceTrigger,
				},
				{
					Source:     c.GrowthTriggerL2Signal,
					SignalKey:  "sys-sig-blocked",
					Scope:      event.ScopeSystem,
					RawPayload: "内部告警绝不可进入全局巩固",
				},
			}, nil
		})

		svc := growth.NewService(growth.Config{
			WorkerID:          "worker-e2e",
			Phase1QuietWindow: 6 * time.Hour,
			TriggerFeed:       feed,
		}, store, extractorFunc(func(_ context.Context, req c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
			return c.GrowthExtractionResult{
				Status:       "extracted",
				Summary:      "提取-" + req.JobID,
				Candidates:   []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.e2e", Statement: "偏好记录"}},
				InputTokens:  120,
				OutputTokens: 60,
			}, nil
		}), consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			return c.GrowthStepResult{
				Done:         true,
				Proposals:    []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "pref.e2e", Statement: "跨窗口偏好", EvidenceEpisodeIDs: []string{"exp-l2-1"}}},
				InputTokens:  250,
				OutputTokens: 100,
			}, nil
		}), nil, nil)

		// 1. t=0 时静默窗口未满 6h，仅 0014 信号入队 1 条（system 信号被过滤）
		c1, err := svc.RunCycle(context.Background())
		if err != nil {
			t.Fatalf("首轮 RunCycle 失败: %v", err)
		}
		if c1.TriggersEnqueued != 1 || c1.Phase1Extracted != 1 || c1.Phase2Committed != 0 {
			t.Fatalf("静默未满 6h 时应仅入队并提取 1 条 0014 信号，实际: %+v", c1)
		}

		// 2. 显式会话结算（OnSessionSettled）+ 既有 consolidation 桥接（OnConsolidationCommitted）补足 5 条阈值
		for i := 0; i < 2; i++ {
			enq, err := svc.OnSessionSettled(context.Background(), c.GrowthTriggerEvent{
				SignalKey:  "settled-" + string(rune('a'+i)),
				Scope:      event.ScopePublic,
				Channel:    event.ChannelLive,
				ThreadID:   "live:room:100",
				RawPayload: "显式结算窗口-" + string(rune('a'+i)),
			})
			if err != nil || !enq {
				t.Fatalf("显式会话结算应立即入队: enq=%v err=%v", enq, err)
			}
		}
		// 重复投递同一结算信号应幂等去重
		if dup, err := svc.OnSessionSettled(context.Background(), c.GrowthTriggerEvent{
			SignalKey:  "settled-a",
			Scope:      event.ScopePublic,
			Channel:    event.ChannelLive,
			ThreadID:   "live:room:100",
			RawPayload: "显式结算窗口-a",
		}); err != nil || dup {
			t.Fatalf("重复结算信号应幂等去重: dup=%v err=%v", dup, err)
		}

		var commit c.ConsolidationCommit
		commit.RunID = "run-bridge-1"
		commit.Trigger = c.ExperienceTrigger
		commit.Access = p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "qq:group:200"}
		commit.Snapshot.Dependencies.Events = []c.Observation{{
			ExperienceEvent: c.ExperienceEvent{ID: "exp-bridge-1", Body: "既有 consolidation 提交经历"},
			Occurred:        baseTime,
		}}
		if enq, err := svc.OnConsolidationCommitted(context.Background(), commit); err != nil || !enq {
			t.Fatalf("既有 consolidation 桥接应入队: enq=%v err=%v", enq, err)
		}

		// 3. 启动可注入异步调度循环 RunLoop，推进虚拟时钟 >= 6h（触发第 5 条静默窗口并满足最早 >=30m），端到端自动完成 Phase 2 巩固
		loopCtx, cancelLoop := context.WithCancel(context.Background())
		wakeCh := make(chan struct{}, 1)
		loopDone := make(chan error, 1)
		go func() {
			loopDone <- svc.RunLoop(loopCtx, 2*time.Hour, wakeCh)
		}()

		// 推进 6h1m 使静默窗口到达且最早提取物 >=30m，并通过 wakeCh 唤醒调度
		time.Sleep(6*time.Hour + time.Minute)
		wakeCh <- struct{}{}
		synctest.Wait()

		cancelLoop()
		if err := <-loopDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("RunLoop 退出应返回 context.Canceled，实际: %v", err)
		}

		if len(store.ledger) != 1 {
			t.Fatalf("端到端异步触发编排应自动完成 Phase 2 并写入 1 条 persona_ledger，实际 %d", len(store.ledger))
		}
		consolidatedCount := 0
		for _, j := range store.jobs {
			if j.Scope == event.ScopeSystem {
				t.Fatalf("system 作业绝不得入队")
			}
			if j.Status == c.GrowthJobConsolidated {
				consolidatedCount++
			}
		}
		if consolidatedCount != 5 {
			t.Fatalf("全部 5 条触发作业应端到端流转至 consolidated，实际 %d", consolidatedCount)
		}
	})
}

func TestGrowthListReadyPhase2ScopesSkipsUnreadyNoStarvation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		now := time.Now().UTC()
		seedPrivBatch := func(personID string, count int, age time.Duration) {
			t.Helper()
			for i := 0; i < count; i++ {
				ts := now.Add(-age + time.Duration(i)*time.Minute)
				if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
					ID:                 personID + "-j-" + string(rune('a'+i)),
					OwnerPersonID:      personID,
					Scope:              event.ScopeUserPrivate,
					ConsolidationScope: c.PrivateDMScope(personID),
					Status:             c.GrowthJobExtracted,
					ExtractedAt:        &ts,
					CreatedAt:          ts,
				}); err != nil {
					t.Fatal(err)
				}
			}
		}

		// 构造排序靠前但未就绪的作用域：冷却中、退避中、未达阈值、运行中未过期
		seedPrivBatch("person:a_cooldown", 5, time.Hour)
		coolAt := now.Add(-time.Hour)
		store.leases[leaseKey("person:a_cooldown", c.PrivateDMScope("person:a_cooldown"))] = &c.GrowthConsolidationLease{
			OwnerPersonID:      "person:a_cooldown",
			ConsolidationScope: c.PrivateDMScope("person:a_cooldown"),
			Status:             c.GrowthLeaseIdle,
			LastConsolidatedAt: &coolAt,
		}

		seedPrivBatch("person:b_backoff", 5, time.Hour)
		retryAt := now.Add(20 * time.Minute)
		store.leases[leaseKey("person:b_backoff", c.PrivateDMScope("person:b_backoff"))] = &c.GrowthConsolidationLease{
			OwnerPersonID:      "person:b_backoff",
			ConsolidationScope: c.PrivateDMScope("person:b_backoff"),
			Status:             c.GrowthLeaseBackoff,
			NextRetryAt:        &retryAt,
		}

		seedPrivBatch("person:c_below", 2, 10*time.Minute)

		seedPrivBatch("person:d_running", 5, time.Hour)
		activeUntil := now.Add(60 * time.Second)
		store.leases[leaseKey("person:d_running", c.PrivateDMScope("person:d_running"))] = &c.GrowthConsolidationLease{
			OwnerPersonID:      "person:d_running",
			ConsolidationScope: c.PrivateDMScope("person:d_running"),
			Status:             c.GrowthLeaseRunning,
			LeaseUntil:         &activeUntil,
		}

		// 排序靠后的真正就绪作用域
		seedPrivBatch("person:z_ready", 5, 45*time.Minute)

		ready, err := store.ListReadyPhase2Scopes(context.Background(), 1)
		if err != nil {
			t.Fatalf("ListReadyPhase2Scopes 失败: %v", err)
		}
		if len(ready) != 1 || ready[0].ConsolidationScope != c.PrivateDMScope("person:z_ready") {
			t.Fatalf("LIMIT=1 应跳过未就绪作用域并直接返回 person:z_ready，实际: %+v", ready)
		}
	})
}

func TestGrowthRunLoopClosedWakeChAndErrorHandling(t *testing.T) {
	noopExt := extractorFunc(func(context.Context, c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
		return c.GrowthExtractionResult{Status: "noop", Reason: "ok", InputTokens: 10, OutputTokens: 5}, nil
	})
	// 1. 关闭 wakeCh 不得引起忙循环，且 ticker 与 ctx 取消仍正常工作
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		var pollCalls atomic.Int32
		svc := growth.NewService(growth.Config{
			WorkerID: "worker-closed-wake",
			TriggerFeed: triggerFeedFunc(func(context.Context, time.Time, time.Duration, int) ([]c.GrowthTriggerEvent, error) {
				pollCalls.Add(1)
				return nil, nil
			}),
		}, store, noopExt, nil, nil, nil)

		loopCtx, cancel := context.WithCancel(context.Background())
		wakeCh := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- svc.RunLoop(loopCtx, 10*time.Minute, wakeCh)
		}()

		synctest.Wait()
		close(wakeCh)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if got := pollCalls.Load(); got != 1 {
			t.Fatalf("关闭 wakeCh 后在下次 tick 前不得忙循环触发额外 RunCycle，期望 1 次，实际 %d", got)
		}

		time.Sleep(6 * time.Minute)
		synctest.Wait()
		if got := pollCalls.Load(); got != 2 {
			t.Fatalf("关闭 wakeCh 后定时 tick 应继续正常触发（总计 2 次），实际 %d", got)
		}

		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("取消 ctx 后应返回 context.Canceled，实际: %v", err)
		}
	})

	// 2. 非取消错误在未配置 OnLoopError 时必须立即返回，不得静默吞掉
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		boom := errors.New("feed_transient_error")
		svc := growth.NewService(growth.Config{
			WorkerID: "worker-err-return",
			TriggerFeed: triggerFeedFunc(func(context.Context, time.Time, time.Duration, int) ([]c.GrowthTriggerEvent, error) {
				return nil, boom
			}),
		}, store, noopExt, nil, nil, nil)

		if err := svc.RunLoop(context.Background(), time.Minute, nil); !errors.Is(err, boom) {
			t.Fatalf("未配置 OnLoopError 时 RunLoop 必须返回非取消错误，实际: %v", err)
		}
	})

	// 3. 配置 OnLoopError 时回调接收错误且循环在后续 tick 恢复运行
	synctest.Test(t, func(t *testing.T) {
		store := newMemGrowthStore()
		boom := errors.New("feed_recoverable_error")
		var calls atomic.Int32
		var observed atomic.Int32
		svc := growth.NewService(growth.Config{
			WorkerID: "worker-err-hook",
			TriggerFeed: triggerFeedFunc(func(context.Context, time.Time, time.Duration, int) ([]c.GrowthTriggerEvent, error) {
				if calls.Add(1) == 1 {
					return nil, boom
				}
				return nil, nil
			}),
			OnLoopError: func(err error) {
				if errors.Is(err, boom) {
					observed.Add(1)
				}
			},
		}, store, noopExt, nil, nil, nil)

		loopCtx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- svc.RunLoop(loopCtx, 5*time.Minute, nil)
		}()

		synctest.Wait()
		if observed.Load() != 1 {
			t.Fatalf("OnLoopError 应收到首轮错误，实际 %d", observed.Load())
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("配置 OnLoopError 后循环应在下一 tick 继续运行，实际调用 %d 次", calls.Load())
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("取消 ctx 后应返回 context.Canceled，实际: %v", err)
		}
	})
}
