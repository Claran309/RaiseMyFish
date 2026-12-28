//go:build integration

package pg_test

import (
	"RaiseMyFish/internal/core/person"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	basepg "RaiseMyFish/internal/adapters/postgres"
	autpg "RaiseMyFish/internal/autonomy/store/pg"
)

// 验证并发 SKIP LOCKED 领票零重复认领、单调递增 fencing_token 及毒丸会话自动 dead_letter。
func TestPG17AutonomyConcurrentSkipLockedClaimAndDeadLetter(t *testing.T) {
	_, store := openIsolatedAutonomyPG(t, 16)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ctx0 := basepg.WithSimNow(ctx, t0)

	const sessionCount = 6
	const workerCount = 12

	for i := 0; i < sessionCount; i++ {
		if _, err := store.CreateSession(ctx0, autpg.CreateSessionParams{
			ID:            fmt.Sprintf("sess-conc-%d", i),
			OwnerPersonID: fmt.Sprintf("person:user-%d", i),
			WorldID:       "media_watch",
			GoalHint:      "并发领票测试",
			MaxAttempts:   1,
		}); err != nil {
			t.Fatalf("创建会话 %d 失败: %v", i, err)
		}
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		claimed  = make(map[string]autpg.ClaimTicket)
		tokens   = make(map[int64]string)
		claimErr error
	)
	start := make(chan struct{})
	for w := 0; w < workerCount; w++ {
		workerID := fmt.Sprintf("worker-%d", w)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for {
				ticket, ok, err := store.ClaimNextTicket(ctx0, workerID, 30*time.Second)
				if err != nil {
					mu.Lock()
					if claimErr == nil {
						claimErr = err
					}
					mu.Unlock()
					return
				}
				if !ok {
					return
				}
				mu.Lock()
				if prev, dup := claimed[ticket.SessionID]; dup {
					claimErr = fmt.Errorf("会话 %s 被重复认领: prev=%+v cur=%+v", ticket.SessionID, prev, ticket)
				}
				if prevSid, dup := tokens[ticket.FencingToken]; dup {
					claimErr = fmt.Errorf("fencing_token %d 重复分配: %s vs %s", ticket.FencingToken, prevSid, ticket.SessionID)
				}
				claimed[ticket.SessionID] = ticket
				tokens[ticket.FencingToken] = ticket.SessionID
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()

	if claimErr != nil {
		t.Fatalf("并发领票失败: %v", claimErr)
	}
	if len(claimed) != sessionCount {
		t.Fatalf("期望恰好认领 %d 个会话，实际 %d", sessionCount, len(claimed))
	}

	// 推进时钟使全部租约过期（max_attempts=1）：再次领票应将毒丸全部迁至 dead_letter 且返回 0 票
	ctxAfter := basepg.WithSimNow(ctx, t0.Add(35*time.Second))
	if ticket, ok, err := store.ClaimNextTicket(ctxAfter, "worker-reaper", 30*time.Second); err != nil || ok {
		t.Fatalf("毒丸会话应全部死信不再发放票据: ok=%v ticket=%+v err=%v", ok, ticket, err)
	}
	for i := 0; i < sessionCount; i++ {
		got, err := store.GetSession(ctxAfter, fmt.Sprintf("person:user-%d", i), fmt.Sprintf("sess-conc-%d", i))
		if err != nil {
			t.Fatalf("读取毒丸会话 %d 失败: %v", i, err)
		}
		if got.Status != autpg.SessionStatusDeadLetter {
			t.Fatalf("会话 %s 期望 dead_letter，实际 %s", got.ID, got.Status)
		}
	}
}

// 验证并发多维预算预留零穿仓、Settle 差额结算以及僵尸预留 ExpireBudgetReservations 精确回收。
func TestPG17AutonomyConcurrentBudgetNoOverspendSettleAndZombieExpire(t *testing.T) {
	_, store := openIsolatedAutonomyPG(t, 16)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	ctx0 := basepg.WithSimNow(ctx, t0)
	owner := "person:budget"

	sess, err := store.CreateSession(ctx0, autpg.CreateSessionParams{
		ID:               "sess-budget-1",
		OwnerPersonID:    owner,
		WorldID:          "media_watch",
		TokenBudgetLimit: 5000,
		CallBudgetLimit:  10,
	})
	if err != nil {
		t.Fatalf("创建预算会话失败: %v", err)
	}
	ticket, ok, err := store.ClaimNextTicket(ctx0, "worker-b", 90*time.Second)
	if err != nil || !ok {
		t.Fatalf("领票失败: ok=%v err=%v", ok, err)
	}

	// 12 个并发协程各预留 1000 tokens + 1 call，单会话上限 5000 / 日度上限 5000 -> 至多成功 5 笔，零穿仓！
	const racers = 12
	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		reservedIDs []string
		exceededCnt int
		otherErr    error
	)
	start := make(chan struct{})
	for i := 0; i < racers; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := store.ReserveBudget(ctx0, autpg.ReserveBudgetParams{
				OwnerPersonID:   owner,
				SessionID:       sess.ID,
				FencingToken:    ticket.FencingToken,
				LeaseOwner:      "worker-b",
				IdempotencyKey:  fmt.Sprintf("race-res-%d", idx),
				Tokens:          1000,
				Calls:           1,
				TTL:             30 * time.Second,
				DailyTokenLimit: 5000,
				DailyCallLimit:  10,
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				reservedIDs = append(reservedIDs, res.ID)
			case errors.Is(err, autpg.ErrBudgetExceeded):
				exceededCnt++
			default:
				if otherErr == nil {
					otherErr = err
				}
			}
		}()
	}
	close(start)
	wg.Wait()

	if otherErr != nil {
		t.Fatalf("并发预算预留出现非预期错误: %v", otherErr)
	}
	if len(reservedIDs) != 5 || exceededCnt != racers-5 {
		t.Fatalf("并发预留计数异常: ok=%d exceeded=%d (want 5 / %d)", len(reservedIDs), exceededCnt, racers-5)
	}

	bucket, err := store.GetBudgetBucket(ctx0, owner, time.Time{})
	if err != nil {
		t.Fatalf("查询日度预算桶失败: %v", err)
	}
	if bucket.TokensReserved != 5000 || bucket.TokensCommitted != 0 || bucket.CallsReserved != 5 {
		t.Fatalf("预留后日度桶账目不符: %+v", bucket)
	}

	// 结算第 1 笔：预留 1000 实耗 400 -> 释放 600 tokens，仍剩余 4 笔 pending
	settled, err := store.SettleBudget(ctx0, autpg.SettleBudgetParams{
		OwnerPersonID:        owner,
		ReservationID:        reservedIDs[0],
		FencingToken:         ticket.FencingToken,
		LeaseOwner:           "worker-b",
		ActualTokens:         400,
		ActualCalls:          1,
		ActiveElapsedDeltaMS: 1500,
	})
	if err != nil || settled.Status != autpg.ReservationStatusSettled || settled.TokensActual != 400 {
		t.Fatalf("结算预留单失败: settled=%+v err=%v", settled, err)
	}

	// 推进时钟 +60s（超过 30s 预留 TTL，仍在 90s 租约内），执行僵尸回收：剩余 4 笔（4000 tokens, 4 calls）应全部回收
	ctxReap := basepg.WithSimNow(ctx, t0.Add(60*time.Second))
	reapRes, err := store.ExpireBudgetReservations(ctxReap, owner)
	if err != nil {
		t.Fatalf("僵尸预留回收失败: %v", err)
	}
	if reapRes.ExpiredCount != 4 || reapRes.ReclaimedTokens != 4000 || reapRes.ReclaimedCalls != 4 {
		t.Fatalf("僵尸回收结果不符: %+v", reapRes)
	}

	// 已过期僵尸预留再尝试 Settle 必须返回 ErrReservationExpired
	if _, err := store.SettleBudget(ctxReap, autpg.SettleBudgetParams{
		OwnerPersonID: owner, ReservationID: reservedIDs[1], FencingToken: ticket.FencingToken, LeaseOwner: "worker-b", ActualTokens: 100, ActualCalls: 1,
	}); !errors.Is(err, autpg.ErrReservationExpired) {
		t.Fatalf("已过期预留结算应返回 ErrReservationExpired，实际: %v", err)
	}

	// 回收后日度桶与会话 reserved 归零，可再次预留 4600 tokens（400 committed + 4600 == 5000）
	bucketAfter, err := store.GetBudgetBucket(ctxReap, owner, time.Time{})
	if err != nil {
		t.Fatalf("查询回收后预算桶失败: %v", err)
	}
	if bucketAfter.TokensReserved != 0 || bucketAfter.TokensCommitted != 400 || bucketAfter.CallsReserved != 0 || bucketAfter.CallsCommitted != 1 {
		t.Fatalf("回收后日度桶账目不符: %+v", bucketAfter)
	}
	if _, err := store.ReserveBudget(ctxReap, autpg.ReserveBudgetParams{
		OwnerPersonID:   owner,
		SessionID:       sess.ID,
		FencingToken:    ticket.FencingToken,
		LeaseOwner:      "worker-b",
		IdempotencyKey:  "post-reap-reserve",
		Tokens:          4600,
		Calls:           1,
		DailyTokenLimit: 5000,
		DailyCallLimit:  10,
	}); err != nil {
		t.Fatalf("僵尸回收后应能成功预留剩余 4600 tokens，实际: %v", err)
	}
}

// 验证经历写入检索：<500 精确扫描、模型严格隔离、quarantined 过滤，
// 以及 >=500 时启用 HNSW iterative_scan = relaxed_order 在高选择性过滤与多租户 FORCE RLS 下实现足额召回。
func TestPG17AutonomyEpisodeSearchExactModelIsolationAndHNSWIterativeRecall(t *testing.T) {
	pgStore, store := openIsolatedAutonomyPG(t, 4)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)
	ctx0 := basepg.WithSimNow(ctx, t0)

	ownerA := "person:recall-a"
	ownerB := "person:recall-b"

	setupSessionAndStep := func(owner, sid, stepID string) autpg.ClaimTicket {
		t.Helper()
		if _, err := store.CreateSession(ctx0, autpg.CreateSessionParams{
			ID: sid, OwnerPersonID: owner, WorldID: "media_watch",
		}); err != nil {
			t.Fatalf("创建会话 %s 失败: %v", sid, err)
		}
		ticket, ok, err := store.ClaimNextTicket(ctx0, "worker-"+sid, 90*time.Second)
		if err != nil || !ok || ticket.SessionID != sid {
			t.Fatalf("认领 %s 失败: ok=%v ticket=%+v err=%v", sid, ok, ticket, err)
		}
		if _, _, err := store.BeginStepAttempt(ctx0, autpg.BeginStepAttemptParams{
			ID: stepID, OwnerPersonID: owner, SessionID: sid, StepSeq: 1,
			FencingToken: ticket.FencingToken, LeaseOwner: "worker-" + sid, AffordanceID: "browse",
		}); err != nil {
			t.Fatalf("写入步骤 %s 失败: %v", stepID, err)
		}
		if _, err := store.FinishStepAttempt(ctx0, autpg.FinishStepAttemptParams{
			OwnerPersonID: owner, SessionID: sid, IdempotencyKey: sid + ":step:1", FencingToken: ticket.FencingToken, LeaseOwner: "worker-" + sid, Status: autpg.StepStatusOK, FidelityLevel: autpg.FidelityFullText, EvidenceDigest: "fixture",
		}); err != nil {
			t.Fatal(err)
		}
		return ticket
	}

	ticketA := setupSessionAndStep(ownerA, "sess-rec-a", "step-rec-a")
	ticketB := setupSessionAndStep(ownerB, "sess-rec-b", "step-rec-b")

	// 1. 小库（<500）精确扫描 + 模型隔离 + quarantined 排除 + 大小写无关域名生成列匹配
	if _, err := store.CreateEpisode(ctx0, autpg.CreateEpisodeParams{
		ID: "ep-a-m1-near", OwnerPersonID: ownerA, SessionID: "sess-rec-a", WorldID: "media_watch",
		FencingToken: ticketA.FencingToken, LeaseOwner: "worker-sess-rec-a",
		EvidenceStepIDs: []string{"step-rec-a"}, EvidenceDigest: "d1", SourceDomain: "News.Example.Invalid",
		FidelityLevel: autpg.FidelityFullText, MemoryGist: "模型1近邻", ShareUrge: 0.9,
		EmbeddingModelID: "embed-v1", Embedding: makeUnitVector(0, 1, 0.05),
	}); err != nil {
		t.Fatalf("写入 ep-a-m1-near 失败: %v", err)
	}
	if _, err := store.CreateEpisode(ctx0, autpg.CreateEpisodeParams{
		ID: "ep-a-m2-samevec", OwnerPersonID: ownerA, SessionID: "sess-rec-a", WorldID: "media_watch",
		FencingToken: ticketA.FencingToken, LeaseOwner: "worker-sess-rec-a",
		EvidenceStepIDs: []string{"step-rec-a"}, EvidenceDigest: "d2", SourceDomain: "news.example.invalid",
		FidelityLevel: autpg.FidelityFullText, MemoryGist: "模型2完全同向向量", ShareUrge: 0.9,
		EmbeddingModelID: "embed-v2", Embedding: makeUnitVector(0, 0, 0),
	}); err != nil {
		t.Fatalf("写入 ep-a-m2-samevec 失败: %v", err)
	}
	if _, err := store.CreateEpisode(ctx0, autpg.CreateEpisodeParams{
		ID: "ep-a-m1-quarantined", OwnerPersonID: ownerA, SessionID: "sess-rec-a", WorldID: "media_watch",
		FencingToken: ticketA.FencingToken, LeaseOwner: "worker-sess-rec-a",
		EvidenceStepIDs: []string{"step-rec-a"}, EvidenceDigest: "d3", SourceDomain: "news.example.invalid",
		FidelityLevel: autpg.FidelityMetadataOnly, TrustTier: autpg.TrustTierQuarantined, MemoryGist: "检疫隔离条目",
		EmbeddingModelID: "embed-v1", Embedding: makeUnitVector(0, 0, 0),
	}); err != nil {
		t.Fatalf("写入 quarantined 经历失败: %v", err)
	}
	if _, err := store.CreateEpisode(ctx0, autpg.CreateEpisodeParams{
		ID: "ep-b-m1-samevec", OwnerPersonID: ownerB, SessionID: "sess-rec-b", WorldID: "media_watch",
		FencingToken: ticketB.FencingToken, LeaseOwner: "worker-sess-rec-b",
		EvidenceStepIDs: []string{"step-rec-b"}, EvidenceDigest: "d4", SourceDomain: "news.example.invalid",
		FidelityLevel: autpg.FidelityFullText, MemoryGist: "租户B同向向量",
		EmbeddingModelID: "embed-v1", Embedding: makeUnitVector(0, 0, 0),
	}); err != nil {
		t.Fatalf("写入租户 B 经历失败: %v", err)
	}

	exactMatches, err := store.SearchEpisodes(ctx0, autpg.SearchEpisodesParams{
		OwnerPersonID:    ownerA,
		EmbeddingModelID: "embed-v1",
		Embedding:        makeUnitVector(0, 0, 0),
		SourceDomain:     "NEWS.EXAMPLE.INVALID",
		Limit:            10,
	})
	if err != nil {
		t.Fatalf("小库精确检索失败: %v", err)
	}
	if len(exactMatches) != 1 || exactMatches[0].Episode.ID != "ep-a-m1-near" || !exactMatches[0].UsedExactScan {
		t.Fatalf("小库检索应仅命中模型1且非检疫的租户A记录: %+v", exactMatches)
	}

	// 2. 注入 >=500 条（515 条：505 条已浮现（其中 66 条更近） surfaced_count=3 的高相似干扰项 + 10 条未浮现 surfaced_count=0 的目标项），
	//    强制触发 HNSW + SET LOCAL hnsw.iterative_scan = 'relaxed_order'，验证高过滤条件下足额召回全部 10 条！
	targetVec := makeUnitVector(5, 6, 0)
	if err := basepg.WithSystemTxOptions(ctx0, pgStore.DB, basepg.ScopedTxOptions{}, func(tx *gorm.DB) error {
		// 构造 1024 维干扰向量与目标向量（均靠近 axis 5，使无 iterative_scan 时默认 ef_search=40 全被干扰项占满）

		targetLit := makeHalfVecLiteral(5, 6, 0.1)
		if err := tx.Exec(`
			INSERT INTO autonomous_episodes (
				id, owner_person_id, scope, session_id, world_id, topic_key,
				evidence_step_ids, evidence_digest, source_domain, fidelity_level,
				trust_tier, memory_gist, share_urge, surfaced_count,
				embedding_model_id, embedding, created_at, updated_at
			)
			SELECT
				'ep-noise-' || g, ?, 'self', 'sess-rec-a', 'media_watch', 'noise',
				ARRAY['step-rec-a'], 'dig-noise-' || g, 'noise.invalid', 'full_text',
				'self_observed', '高相似但已浮现干扰项 ' || g, 0.0, 3,
				'embed-hnsw', ARRAY(SELECT CASE WHEN k=6 THEN 1.0 WHEN k=7 THEN g*0.0015 ELSE 0 END::real FROM generate_series(1,1024) k)::halfvec, ?::timestamptz - (g || ' seconds')::interval, ?::timestamptz
			FROM generate_series(1, 505) AS g`,
			ownerA, t0, t0,
		).Error; err != nil {
			return err
		}
		return tx.Exec(`
			INSERT INTO autonomous_episodes (
				id, owner_person_id, scope, session_id, world_id, topic_key,
				evidence_step_ids, evidence_digest, source_domain, fidelity_level,
				trust_tier, memory_gist, share_urge, surfaced_count,
				embedding_model_id, embedding, created_at, updated_at
			)
			SELECT
				'ep-target-' || g, ?, 'self', 'sess-rec-a', 'media_watch', 'target',
				ARRAY['step-rec-a'], 'dig-target-' || g, 'target.invalid', 'full_text',
				'self_observed', '待浮现目标经历 ' || g, 0.9, 0,
				'embed-hnsw', ?::halfvec, ?::timestamptz - ((g + 600) || ' seconds')::interval, ?::timestamptz
			FROM generate_series(1, 10) AS g`,
			ownerA, targetLit, t0, t0,
		).Error
	}); err != nil {
		t.Fatalf("批量灌入 HNSW 测试数据失败: %v", err)
	}
	if err := pgStore.DB.WithContext(ctx).Exec("VACUUM ANALYZE autonomous_episodes").Error; err != nil {
		t.Fatalf("VACUUM ANALYZE 失败: %v", err)
	}

	// 禁用显式排序，强制在小型夹具上实测部分 HNSW，避免计划器改走精确扫描。
	if err := basepg.WithScopedTxOptions(ctx0, pgStore.DB, person.Audience{PersonID: ownerA}, basepg.ScopedTxOptions{}, func(tx *gorm.DB) error {
		for _, q := range []string{"SET LOCAL enable_sort=off", "SET LOCAL hnsw.iterative_scan=relaxed_order"} {
			if err := tx.Exec(q).Error; err != nil {
				return err
			}
		}
		var plan string
		err := tx.Raw(`EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) SELECT id FROM autonomous_episodes
 WHERE owner_person_id=? AND embedding IS NOT NULL AND embedding_model_id='embed-hnsw' AND trust_tier <> 'quarantined' AND surfaced_count<=1
 ORDER BY embedding <=> ?::halfvec LIMIT 10`, ownerA, makeHalfVecLiteral(5, 6, 0)).Row().Scan(&plan)
		if err != nil {
			return err
		}
		if !strings.Contains(plan, "idx_autonomous_episodes_embedding_hnsw") || !strings.Contains(plan, `"Actual Rows": 10`) {
			return fmt.Errorf("HNSW 实际计划或召回不符: %s", strings.Join(strings.Fields(plan), " "))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	maxSurfaced := 1
	hnswMatches, err := store.SearchEpisodes(ctx0, autpg.SearchEpisodesParams{
		OwnerPersonID:    ownerA,
		EmbeddingModelID: "embed-hnsw",
		Embedding:        targetVec,
		MaxSurfacedCount: &maxSurfaced,
		Limit:            10,
	})
	if err != nil {
		t.Fatalf("HNSW iterative_scan 检索失败: %v", err)
	}
	if len(hnswMatches) != 10 {
		t.Fatalf("HNSW iterative_scan=relaxed_order 应足额召回全部 10 条目标经历，实际 %d", len(hnswMatches))
	}
	for _, m := range hnswMatches {

		if !m.UsedIterativeScan {
			t.Fatalf("pgvector 0.8+ 下应启用 hnsw.iterative_scan=relaxed_order")
		}
		if m.Episode.SurfacedCount > 1 || m.Episode.EmbeddingModelID != "embed-hnsw" {
			t.Fatalf("召回结果违反过滤或模型隔离条件: %+v", m.Episode)
		}
	}
}

func makeHalfVecLiteral(axis int, secondaryAxis int, secondaryWeight float32) string {
	vec := makeUnitVector(axis, secondaryAxis, secondaryWeight)
	var sq float64
	for _, v := range vec {
		sq += float64(v) * float64(v)
	}
	norm := math.Sqrt(sq)
	buf := make([]byte, 0, autpg.EmbeddingDimensions*4+2)
	buf = append(buf, '[')
	for i, v := range vec {
		if i > 0 {
			buf = append(buf, ',')
		}
		if v == 0 {
			buf = append(buf, '0')
		} else {
			buf = append(buf, fmt.Sprintf("%g", float64(v)/norm)...)
		}
	}
	buf = append(buf, ']')
	return string(buf)
}
