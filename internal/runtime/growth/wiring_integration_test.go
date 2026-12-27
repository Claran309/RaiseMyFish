package growth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/runtime/growth"
)

// gatedMemGrowthStore 在 memGrowthStore 上接入真实四道纯 Go 确定性门控（DecidePersona + ExcessPersonaHabits + RenderPersona），
// 并校验 Phase 1/2 调用 LLM 期间不持有存储锁。
type gatedMemGrowthStore struct {
	*memGrowthStore
	evidence   map[string]c.PersonaEvidence
	tombstones []c.PersonaBan
	snapshots  []string
	lockHeld   atomic.Bool
}

func newGatedMemGrowthStore() *gatedMemGrowthStore {
	return &gatedMemGrowthStore{
		memGrowthStore: newMemGrowthStore(),
		evidence:       make(map[string]c.PersonaEvidence),
	}
}

func (g *gatedMemGrowthStore) ClaimPhase1Job(ctx context.Context, ownerToken string, leaseTTL time.Duration) (*c.GrowthJobClaim, error) {
	g.lockHeld.Store(true)
	defer g.lockHeld.Store(false)
	return g.memGrowthStore.ClaimPhase1Job(ctx, ownerToken, leaseTTL)
}

func (g *gatedMemGrowthStore) CommitPhase2Count(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []c.PersonaLedgerEntry) (int, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return 0, err
	}
	// 运行真实四道确定性 Go 门控
	var approved []c.PersonaLedgerEntry
	for _, entry := range entries {
		evMap := make(map[string]c.PersonaEvidence, len(entry.EvidenceEpisodeIDs))
		for _, eid := range entry.EvidenceEpisodeIDs {
			if ev, ok := g.evidence[eid]; ok {
				ev.Current = true
				evMap[eid] = ev
			}
		}
		pctx := c.PersonaContext{
			Owner:              canonOwner,
			ConsolidationScope: canonScope,
			Evidence:           evMap,
			Tombstones:         g.tombstones,
		}
		change, err := c.DecidePersona(pctx, entry)
		if err != nil {
			return 0, err
		}
		if change.Insert != nil {
			approved = append(approved, *change.Insert)
		}
	}
	if err := g.memGrowthStore.CommitPhase2Consolidation(ctx, canonOwner, canonScope, fencingToken, ownerToken, consumedJobIDs, approved); err != nil {
		return 0, err
	}
	if len(approved) > 0 {
		block, sha := c.RenderPersona(g.ledger)
		g.snapshots = append(g.snapshots, sha+":"+block)
	}
	return len(approved), nil
}

func TestGrowthRealHTTPPhase1Phase2FourGatesAndBackoff(t *testing.T) {
	fakeKey := "sk-" + "syntheticIntegrationKey123456"
	store := newGatedMemGrowthStore()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	// 准备跨 3 天的真实公域一手证据与私聊一手证据
	pubIDs := []string{"ep-d1", "ep-d2", "ep-d3"}
	for i, id := range pubIDs {
		at := now.Add(-time.Duration(3-i) * 24 * time.Hour)
		store.evidence[id] = c.PersonaEvidence{
			ID: id, Owner: "", Person: "person:viewer1", Channel: "qq", Thread: "room-1",
			Scope: event.ScopePublic, Source: c.UserClaim, Modality: string(c.ModalityDialogue),
			Authenticity: c.RecordedInbound, At: at, Start: at.Add(-time.Minute), End: at.Add(time.Minute),
		}
	}
	store.evidence["ep-dm-1"] = c.PersonaEvidence{
		ID: "ep-dm-1", Owner: "person:azhe", Person: "person:azhe", Channel: "dm", Thread: "dm-azhe",
		Scope: event.ScopeUserPrivate, Source: c.UserClaim, Modality: string(c.ModalityDialogue),
		Authenticity: c.RecordedInbound, At: now.Add(-48 * time.Hour), Start: now.Add(-49 * time.Hour), End: now.Add(-47 * time.Hour),
	}
	store.tombstones = append(store.tombstones, c.PersonaBan{Key: "pref.banned", Statement: "讨厌抹茶"})

	var httpCalls atomic.Int32
	var lockHeldDuringHTTP atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if store.lockHeld.Load() {
			lockHeldDuringHTTP.Store(true)
		}
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := httpCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1:
			// Phase 1 寒暄水群 -> noop
			_, _ = w.Write([]byte(`{"id":"p1-noop","model":"m","choices":[{"message":{"role":"assistant","content":"{\"status\":\"noop\",\"reason\":\"日常水群\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":90,"completion_tokens":15}}`))
		case 2:
			// Phase 1 实质提取
			_, _ = w.Write([]byte(`{"id":"p1-ext","model":"m","choices":[{"message":{"role":"assistant","content":"{\"status\":\"extracted\",\"summary\":\"多次喜欢喝热乌龙茶\",\"candidates\":[{\"layer\":\"L2_PREF\",\"canonical_key\":\"pref.oolong\",\"statement\":\"喜欢喝热乌龙茶\"}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":130,"completion_tokens":45}}`))
		case 3:
			// Phase 2 global_self：返回 1 条合法 L2_PREF + 1 条助手腔 L4_HABIT（应被门控4静默过滤）+ 1 条墓碑偏好（应被门控4静默拦截）
			_, _ = w.Write([]byte(`{"id":"p2-glob","model":"m","choices":[{"message":{"role":"assistant","content":"{\"done\":true,\"proposals\":[{\"layer\":\"L2_PREF\",\"canonical_key\":\"pref.oolong\",\"statement\":\"喜欢喝热乌龙茶\",\"evidence_episode_ids\":[\"ep-d1\",\"ep-d2\",\"ep-d3\"],\"delta_stance\":0.12,\"delta_confidence\":0.15},{\"layer\":\"L4_HABIT\",\"canonical_key\":\"habit.cs\",\"statement\":\"每次回复结尾都问还有什么可以帮您\",\"evidence_episode_ids\":[\"ep-d1\"],\"delta_confidence\":0.1},{\"layer\":\"L2_PREF\",\"canonical_key\":\"pref.banned\",\"statement\":\"讨厌抹茶\",\"evidence_episode_ids\":[\"ep-d1\",\"ep-d2\",\"ep-d3\"]}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":400,"completion_tokens":120}}`))
		case 4:
			// Phase 2 private_dm:person:azhe：只写该人 L3_RELATION
			_, _ = w.Write([]byte(`{"id":"p2-dm","model":"m","choices":[{"message":{"role":"assistant","content":"{\"done\":true,\"proposals\":[{\"layer\":\"L3_RELATION\",\"canonical_key\":\"rel.azhe\",\"statement\":\"阿哲私聊分享跑步计划\",\"evidence_episode_ids\":[\"ep-dm-1\"],\"delta_confidence\":0.1}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":200,"completion_tokens":60}}`))
		}
	}))
	defer srv.Close()

	client, err := llm.NewGrowthClient(llm.GrowthClientOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  fakeKey,
		Model:   "m",
		Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	svc := growth.NewService(growth.Config{
		WorkerID:              "worker-http-e2e",
		TotalDailyTokenBudget: 1_000_000,
		Clock:                 func() time.Time { return now },
	}, store, client, client, nil, nil)

	// 入队两条 Phase 1 作业（寒暄 + 实质）
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "j-chat", Scope: event.ScopePublic, RawPayload: "哈哈哈早安打卡", SourceExperienceIDs: []string{"ep-d1"},
		CreatedAt: now.Add(-25 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "j-tea", Scope: event.ScopePublic, RawPayload: "这三天都喝了热乌龙茶", SourceExperienceIDs: pubIDs,
		CreatedAt: now.Add(-25 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// 入队一条已提取的私聊作业（满足 24h 阈值）
	dmExtAt := now.Add(-25 * time.Hour)
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "j-dm", OwnerPersonID: "person:azhe", Scope: event.ScopeUserPrivate,
		ConsolidationScope: c.PrivateDMScope("person:azhe"), Status: c.GrowthJobExtracted,
		SourceExperienceIDs: []string{"ep-dm-1"}, ExtractedJSON: []byte(`{"status":"extracted","summary":"阿哲跑步"}`),
		ExtractedAt: &dmExtAt, CreatedAt: dmExtAt,
	}); err != nil {
		t.Fatal(err)
	}

	p1a, err := svc.RunPhase1Once(context.Background())
	if err != nil || p1a.Status != c.GrowthJobNoop {
		t.Fatalf("寒暄作业应 noop: out=%+v err=%v", p1a, err)
	}
	p1b, err := svc.RunPhase1Once(context.Background())
	if err != nil || p1b.Status != c.GrowthJobExtracted {
		t.Fatalf("实质作业应 extracted: out=%+v err=%v", p1b, err)
	}
	if lockHeldDuringHTTP.Load() {
		t.Fatal("调用 HTTP LLM 期间严禁持有存储锁")
	}

	// 将 j-tea 的 ExtractedAt 调整到 25h 前以触发 Phase 2 24h 阈值
	oldAt := now.Add(-25 * time.Hour)
	store.jobs["j-tea"].ExtractedAt = &oldAt

	p2Glob, err := svc.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if err != nil || !p2Glob.Committed || p2Glob.WrittenLedger != 1 {
		t.Fatalf("global_self Phase 2 经四道门控后应仅写入 1 条合法 L2_PREF（过滤助手腔与墓碑），实际 out=%+v err=%v", p2Glob, err)
	}
	p2DM, err := svc.RunPhase2Once(context.Background(), "person:azhe", c.PrivateDMScope("person:azhe"))
	if err != nil || !p2DM.Committed || p2DM.WrittenLedger != 1 {
		t.Fatalf("private_dm Phase 2 应写入 1 条 L3_RELATION，实际 out=%+v err=%v", p2DM, err)
	}

	// 核验预算精确记账：(90+15) + (130+45) + (400+120) + (200+60) = 1060
	if got := svc.Budget().Used(now); got != 1060 {
		t.Fatalf("独立预算应精确累加 1060 tokens，实际 %d", got)
	}
	// 核验全局快照不含私聊内容
	if len(store.snapshots) == 0 || !strings.Contains(store.snapshots[0], "喜欢喝热乌龙茶") || strings.Contains(store.snapshots[0], "跑步") {
		t.Fatalf("全局快照渲染或隔离异常: %v", store.snapshots)
	}
}

func TestGrowthRealHTTPFailuresFollowPoisonBackoffAndReportTokens(t *testing.T) {
	fakeKey := "sk-" + "syntheticPoisonKey99999999"
	var mu sync.Mutex
	mode := "malformed"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		m := mode
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch m {
		case "malformed":
			_, _ = w.Write([]byte(`{"id":"bad","model":"m","choices":[{"message":{"role":"assistant","content":"NOT_JSON_LEAK_CANARY"},"finish_reason":"stop"}],"usage":{"prompt_tokens":150,"completion_tokens":30}}`))
		case "429":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"RATE_LIMIT_LEAK_CANARY"}}`))
		}
	}))
	defer srv.Close()

	client, err := llm.NewGrowthClient(llm.GrowthClientOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  fakeKey,
		Model:   "m",
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	store := newMemGrowthStore()
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "p1-poison", Scope: event.ScopePublic, RawPayload: "测试故障退避", SourceExperienceIDs: []string{"ep-p1"},
	}); err != nil {
		t.Fatal(err)
	}

	baseNow := time.Now().UTC().Truncate(time.Second)
	svc := growth.NewService(growth.Config{
		WorkerID:              "worker-http-backoff",
		TotalDailyTokenBudget: 1_000_000,
		Clock:                 func() time.Time { return baseNow },
	}, store, client, client, nil, nil)

	// 第 1 次 malformed -> 精确扣减 180 token，退避 5m，落库闭集错误码
	if _, err := svc.RunPhase1Once(context.Background()); !errors.Is(err, c.ErrGrowthInvalidPayload) {
		t.Fatalf("第 1 次 malformed 应失败: %v", err)
	}
	if got := svc.Budget().Used(baseNow); got != 180 {
		t.Fatalf("malformed JSON 仍应精确扣减响应 token 180，实际 %d", got)
	}
	job := store.jobs["p1-poison"]
	if job.NextRetryAt == nil || job.NextRetryAt.Sub(baseNow) != 5*time.Minute {
		t.Fatalf("第 1 次失败应进入 5m 退避，实际 next_retry=%v", job.NextRetryAt)
	}
	if job.LastError != "invalid_payload" || strings.Contains(job.LastError, "NOT_JSON_LEAK_CANARY") || strings.Contains(job.LastError, fakeKey) {
		t.Fatalf("last_error 应为闭集安全码且不得泄漏响应或密钥: %q", job.LastError)
	}
	// 退避未到期前不可被提前认领
	if earlyOut, err := svc.RunPhase1Once(context.Background()); err != nil || earlyOut.Claimed {
		t.Fatalf("退避未到期前不应提前认领: out=%+v err=%v", earlyOut, err)
	}

	// 第 2/3 次 429 -> 30m -> 2h；第 4 次 -> dead_letter
	mu.Lock()
	mode = "429"
	mu.Unlock()
	for idx, wantDelay := range []time.Duration{30 * time.Minute, 2 * time.Hour, 0} {
		past := time.Now().UTC().Add(-time.Second)
		job.NextRetryAt = &past
		if _, err := svc.RunPhase1Once(context.Background()); !errors.Is(err, llm.ErrGrowthLLMRateLimited) {
			t.Fatalf("第 %d 次 429 重试应返回 ErrGrowthLLMRateLimited，实际: %v", idx+2, err)
		}
		if job.LastError != "rate_limited" || strings.Contains(job.LastError, "RATE_LIMIT_LEAK_CANARY") || strings.Contains(job.LastError, fakeKey) {
			t.Fatalf("429 last_error 应为闭集安全码 rate_limited 且不得泄漏响应或密钥: %q", job.LastError)
		}
		if wantDelay > 0 {
			if job.NextRetryAt == nil || job.NextRetryAt.Sub(baseNow) != wantDelay {
				t.Fatalf("第 %d 次失败应进入 %v 退避，实际 %v", idx+2, wantDelay, job.NextRetryAt)
			}
		}
	}
	if job.Status != c.GrowthJobDeadLetter {
		t.Fatalf("连续 4 次失败应进入 dead_letter，实际 %s", job.Status)
	}
	if !slices.Contains([]c.GrowthJobStatus{c.GrowthJobDeadLetter}, job.Status) {
		t.Fatal("状态校验失败")
	}

	// 高负载下 RunCycle 即使存在多个就绪作用域，也仅执行一次确定性维护（不按 scope 重复全库扫描）
	maint := &recordingMaint{}
	svcHigh := growth.NewService(growth.Config{
		WorkerID: "worker-highload-once",
		Phase2Scopes: []c.GrowthScopeTarget{
			{OwnerPersonID: c.ConsolidationGlobalOwner, ConsolidationScope: c.ConsolidationScopeGlobal},
			{OwnerPersonID: "person:a", ConsolidationScope: c.PrivateDMScope("person:a")},
			{OwnerPersonID: "person:b", ConsolidationScope: c.PrivateDMScope("person:b")},
		},
	}, store, client, client, staticPressure{degrade: true, reason: "foreground_high_load"}, maint)
	cyc, err := svcHigh.RunCycle(context.Background())
	if err != nil || !cyc.Degraded || maint.calls.Load() != 1 {
		t.Fatalf("高负载 RunCycle 应仅执行 1 次维护而非按 scope 重复扫描: out=%+v maint=%d err=%v", cyc, maint.calls.Load(), err)
	}
}
