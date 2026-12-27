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

func (g *gatedMemGrowthStore) ListActiveRelationsForConsolidation(_ context.Context, ownerPersonID, consolidationScope string, limit int) ([]c.ActiveRelationSummary, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	targetScope := c.GrowthScopeSelf
	targetOwner := ""
	if c.IsPrivateDMScope(canonScope) {
		targetScope = event.ScopeUserPrivate
		targetOwner = canonOwner
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []c.ActiveRelationSummary
	for _, row := range g.ledger {
		if row.Status != "active" || row.Layer != c.LayerL3Relation {
			continue
		}
		if row.Scope != targetScope || row.OwnerPersonID != targetOwner {
			continue
		}
		out = append(out, c.ActiveRelationSummary{
			ID:             row.ID,
			CanonicalKey:   row.CanonicalKey,
			TargetPersonID: row.TargetPersonID,
			Summary:        row.Statement,
		})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (g *gatedMemGrowthStore) CommitPhase2Count(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []c.PersonaLedgerEntry) (int, error) {
	res, err := g.CommitPhase2Detailed(ctx, ownerPersonID, consolidationScope, fencingToken, ownerToken, consumedJobIDs, entries)
	if err != nil {
		return 0, err
	}
	return res.Written, nil
}

func (g *gatedMemGrowthStore) CommitPhase2Detailed(ctx context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []c.PersonaLedgerEntry) (c.Phase2CommitResult, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return c.Phase2CommitResult{}, err
	}
	// 运行真实四道确定性 Go 门控（与 PG17 applyPersonaGrowth 对齐）
	var changes []c.PersonaChange
	var skips []c.PersonaGateSkip
	seenTargetID := map[string]bool{}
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
		g.mu.Lock()
		if tid := strings.TrimSpace(entry.TargetLedgerID); tid != "" {
			if seenTargetID[tid] {
				g.mu.Unlock()
				return c.Phase2CommitResult{}, c.ErrGrowthInvalidPayload
			}
			var matched *c.PersonaLedgerEntry
			for i := range g.ledger {
				if g.ledger[i].ID == tid {
					cp := g.ledger[i]
					matched = &cp
					break
				}
			}
			if matched == nil || matched.Layer != c.LayerL3Relation || matched.Status != "active" ||
				matched.Scope != entry.Scope || matched.OwnerPersonID != entry.OwnerPersonID || matched.TargetPersonID != entry.TargetPersonID {
				g.mu.Unlock()
				return c.Phase2CommitResult{}, c.ErrGrowthScopeViolation
			}
			seenTargetID[tid] = true
			entry.CanonicalKey = matched.CanonicalKey
			entry.Version = matched.Version + 1
			pctx.Previous = matched
		} else {
			key := c.PersonaKey(entry.CanonicalKey)
			for i := range g.ledger {
				old := g.ledger[i]
				if old.Scope == entry.Scope && old.OwnerPersonID == entry.OwnerPersonID &&
					old.Layer == entry.Layer && c.PersonaKey(old.CanonicalKey) == key && old.TargetPersonID == entry.TargetPersonID {
					entry.Version = max(entry.Version, old.Version+1)
					if old.Status == "active" {
						cp := old
						pctx.Previous = &cp
					}
				}
			}
		}
		g.mu.Unlock()

		change, err := c.DecidePersona(pctx, entry)
		if err != nil {
			var deferred *c.PersonaGateDeferredError
			if errors.As(err, &deferred) {
				skips = append(skips, c.PersonaGateSkip{Layer: deferred.Layer, Reason: deferred.Reason})
				continue
			}
			return c.Phase2CommitResult{}, err
		}
		if change.Insert == nil && change.Update == nil {
			if change.SkipReason != "" {
				skips = append(skips, c.PersonaGateSkip{Layer: entry.Layer, Reason: change.SkipReason})
			}
			continue
		}
		changes = append(changes, change)
	}
	var approved []c.PersonaLedgerEntry
	for _, ch := range changes {
		if ch.Insert != nil {
			approved = append(approved, *ch.Insert)
		}
	}
	if err := g.CommitPhase2Consolidation(ctx, canonOwner, canonScope, fencingToken, ownerToken, consumedJobIDs, approved); err != nil {
		return c.Phase2CommitResult{}, err
	}
	g.mu.Lock()
	for _, ch := range changes {
		if ch.Update != nil {
			for i := range g.ledger {
				if g.ledger[i].ID == ch.Update.ID {
					g.ledger[i].Status = ch.Update.Status
					g.ledger[i].ConflictEvidenceIDs = ch.Update.ConflictEvidenceIDs
				}
			}
		}
	}
	g.mu.Unlock()
	if len(approved) > 0 {
		block, sha := c.RenderPersona(g.ledger)
		g.snapshots = append(g.snapshots, sha+":"+block)
	}
	return c.Phase2CommitResult{Written: len(changes), Skips: skips}, nil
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

func TestGrowthPartialUsageConservativeSettlementAcrossPhasesAndSteps(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := newMemGrowthStore()

	// Phase 1：仅返回正 InputTokens（缺 OutputTokens）成功 + 仅返回正 OutputTokens（缺 InputTokens）异常，均按预留保守扣缺失维度
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "p1-partial-ok", Scope: event.ScopePublic, RawPayload: "普通寒暄", SourceExperienceIDs: []string{"ep-u1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "p1-partial-err", Scope: event.ScopePublic, RawPayload: "普通寒暄2", SourceExperienceIDs: []string{"ep-u2"},
	}); err != nil {
		t.Fatal(err)
	}

	var p1Call int
	var p1EstIn2 int
	svc := growth.NewService(growth.Config{
		WorkerID:                  "worker-partial-usage",
		TotalDailyTokenBudget:     1_000_000,
		Phase1EstOutputTokens:     200,
		Phase2StepEstOutputTokens: 300,
		Clock:                     func() time.Time { return now },
	}, store, extractorFunc(func(_ context.Context, req c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
		p1Call++
		if p1Call == 1 {
			// 成功但仅上报输入 111，缺输出 -> 输出应按预留 200 保守扣
			return c.GrowthExtractionResult{Status: "noop", Reason: "ok", InputTokens: 111, OutputTokens: 0}, nil
		}
		// 异常且仅上报输出 77，缺输入 -> 输入应按预留 req.MaxInputTokens 保守扣
		p1EstIn2 = req.MaxInputTokens
		return c.GrowthExtractionResult{InputTokens: 0, OutputTokens: 77}, c.ErrGrowthInvalidPayload
	}), nil, nil, nil)

	if _, err := svc.RunPhase1Once(context.Background()); err != nil {
		t.Fatalf("Phase 1 部分 usage 成功调用失败: %v", err)
	}
	want1 := int64(111 + 200)
	if got := svc.Budget().Used(now); got != want1 {
		t.Fatalf("Phase 1 缺输出维度应按预留 200 保守扣，期望 %d，实际 %d", want1, got)
	}
	if _, err := svc.RunPhase1Once(context.Background()); !errors.Is(err, c.ErrGrowthInvalidPayload) {
		t.Fatalf("Phase 1 部分 usage 异常调用应返回错误: %v", err)
	}
	want2 := want1 + int64(p1EstIn2+77)
	if got := svc.Budget().Used(now); got != want2 {
		t.Fatalf("Phase 1 异常缺输入维度应按预留 %d 保守扣，期望 %d，实际 %d", p1EstIn2, want2, got)
	}

	// Phase 2 多步：Step 1 缺输出(400,0 -> 400+300)，Step 2 缺输入(0,90 -> estIn2+90)
	store2 := newMemGrowthStore()
	seedReadyPhase2Jobs(t, store2)
	var step2EstIn int
	svc2 := growth.NewService(growth.Config{
		WorkerID:                  "worker-p2-partial",
		TotalDailyTokenBudget:     1_000_000,
		Phase2StepEstOutputTokens: 300,
		Clock:                     func() time.Time { return now },
	}, store2, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		if req.Step == 1 {
			return c.GrowthStepResult{Done: false, InputTokens: 400, OutputTokens: 0}, nil
		}
		step2EstIn = req.MaxInputTokens
		return c.GrowthStepResult{Done: true, InputTokens: 0, OutputTokens: 90}, nil
	}), nil, nil)

	if out, err := svc2.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal); err != nil || !out.Committed || out.StepsExecuted != 2 {
		t.Fatalf("Phase 2 多步部分 usage 应提交: out=%+v err=%v", out, err)
	}
	wantP2 := int64(400 + 300 + step2EstIn + 90)
	if got := svc2.Budget().Used(now); got != wantP2 {
		t.Fatalf("Phase 2 多步缺失维度保守累计异常: 期望 %d，实际 %d", wantP2, got)
	}
}

func TestGrowthPhase2BatchShrinkingSinglePoisonIsolationAndTransientBudget(t *testing.T) {
	baseNow := time.Now().UTC().Truncate(time.Second)

	// 1. 多条合计 > 40k 字节但单条可装下：按单轮 40k 物理上限缩批，仅消费选中子集 ID
	storeShrink := newMemGrowthStore()
	extAt := baseNow.Add(-2 * time.Hour)
	medText := strings.Repeat("a", 12000) // 每条 ~12k 字节，5 条 ~60k > 40k，前缀 2~3 条可装下
	for i := 0; i < 5; i++ {
		id := "med-" + string(rune('a'+i))
		if err := storeShrink.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: id, Scope: c.GrowthScopeSelf, ConsolidationScope: c.ConsolidationScopeGlobal,
			Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-" + id},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"` + medText + `"}`),
			ExtractedAt:   &extAt, CreatedAt: extAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var seenBatchLen int
	svcShrink := growth.NewService(growth.Config{
		WorkerID:              "worker-shrink",
		TotalDailyTokenBudget: 1_000_000,
		Clock:                 func() time.Time { return baseNow },
	}, storeShrink, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		seenBatchLen = len(req.Jobs)
		return c.GrowthStepResult{Done: true, InputTokens: 1000, OutputTokens: 100}, nil
	}), nil, nil)

	outShrink, err := svcShrink.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if err != nil || !outShrink.Committed || seenBatchLen <= 0 || seenBatchLen >= 5 || outShrink.ConsumedJobs != seenBatchLen {
		t.Fatalf("超大正常批次应缩批并仅消费选中 ID: out=%+v seen=%d err=%v", outShrink, seenBatchLen, err)
	}
	unconsumed := 0
	for i := 0; i < 5; i++ {
		if storeShrink.jobs["med-"+string(rune('a'+i))].Status == c.GrowthJobExtracted {
			unconsumed++
		}
	}
	if unconsumed != 5-seenBatchLen {
		t.Fatalf("未选中作业必须保持 extracted 未消费，期望 %d，实际 %d", 5-seenBatchLen, unconsumed)
	}

	// 2. 单条永远放不下 (>40k)：走 5m/30m/2h/dead_letter 仅隔离该单条，不污染正常项，且在 RunCycle 不阻塞其他作用域
	storePoison := newMemGrowthStore()
	hugeText := strings.Repeat("超", 15000) // 45000 UTF-8 bytes > 40k
	if err := storePoison.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "poison-huge", Scope: c.GrowthScopeSelf, ConsolidationScope: c.ConsolidationScopeGlobal,
		Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-poison"},
		ExtractedJSON: []byte(`{"status":"extracted","summary":"` + hugeText + `"}`),
		ExtractedAt:   &extAt, CreatedAt: extAt,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		id := "norm-" + string(rune('a'+i))
		if err := storePoison.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: id, Scope: c.GrowthScopeSelf, ConsolidationScope: c.ConsolidationScopeGlobal,
			Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-" + id},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"正常小条"}`),
			ExtractedAt:   &extAt, CreatedAt: extAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 同时在另一个作用域放入 5 条健康私聊作业，验证 RunCycle 不会被 global_self 的单条毒丸阻塞
	for i := 0; i < 5; i++ {
		id := "dm-ok-" + string(rune('a'+i))
		if err := storePoison.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: id, OwnerPersonID: "person:b", Scope: event.ScopeUserPrivate,
			ConsolidationScope: c.PrivateDMScope("person:b"),
			Status:             c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-" + id},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"私聊正常"}`),
			ExtractedAt:   &extAt, CreatedAt: extAt,
		}); err != nil {
			t.Fatal(err)
		}
	}

	svcPoison := growth.NewService(growth.Config{
		WorkerID:              "worker-single-poison",
		TotalDailyTokenBudget: 1_000_000,
		Clock:                 func() time.Time { return baseNow },
	}, storePoison, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		return c.GrowthStepResult{Done: true, InputTokens: 200, OutputTokens: 50}, nil
	}), nil, nil)

	// RunCycle 首轮：global_self 命中单条超大退避，但 private_dm:person:b 仍正常巩固提交（不阻塞其他作用域）
	cyc, _ := svcPoison.RunCycle(context.Background())
	if cyc.Phase2Committed != 1 {
		t.Fatalf("单作用域毒丸不得阻塞其他作用域巩固，期望 committed=1，实际 %+v", cyc)
	}
	glLease := storePoison.leases[leaseKey(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)]
	if glLease.ConsecutiveFailures != 1 || glLease.NextRetryAt == nil || glLease.NextRetryAt.Sub(baseNow) != 5*time.Minute {
		t.Fatalf("单条超大首败应进入 5m 退避，实际 lease=%+v", glLease)
	}
	// 推进剩余 3 次重试（原重试批次仅 1 条仍须推进至 30m -> 2h -> dead_letter，不能被 <5 阈值卡住）
	for _, wantDelay := range []time.Duration{30 * time.Minute, 2 * time.Hour, 0} {
		past := time.Now().UTC().Add(-time.Second)
		glLease.NextRetryAt = &past
		out, err := svcPoison.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
		if !errors.Is(err, c.ErrGrowthBudgetExceeded) || !out.SkippedLLM {
			t.Fatalf("单条超大重试应返回 ErrGrowthBudgetExceeded: out=%+v err=%v", out, err)
		}
		if wantDelay > 0 && (glLease.NextRetryAt == nil || glLease.NextRetryAt.Sub(baseNow) != wantDelay) {
			t.Fatalf("期望退避 %v，实际 %v", wantDelay, glLease.NextRetryAt)
		}
	}
	if storePoison.jobs["poison-huge"].Status != c.GrowthJobDeadLetter {
		t.Fatalf("单条超大 4 次后应仅该条转 dead_letter，实际 %s", storePoison.jobs["poison-huge"].Status)
	}
	for i := 0; i < 4; i++ {
		if st := storePoison.jobs["norm-"+string(rune('a'+i))].Status; st != c.GrowthJobExtracted {
			t.Fatalf("正常项 norm-%c 不得被单条毒丸污染，实际状态 %s", rune('a'+i), st)
		}
	}

	// 3. 瞬时剩余额度不足（固定容量 10k 小时可装下，但当前小时剩余仅 205）必须释放租约降级，绝不得当毒丸增加失败计数
	storeTrans := newMemGrowthStore()
	seedReadyPhase2Jobs(t, storeTrans)
	maintTrans := &recordingMaint{}
	svcTrans := growth.NewService(growth.Config{
		WorkerID:               "worker-transient-budget",
		TotalDailyTokenBudget:  1_000_000,
		TotalHourlyTokenBudget: 66_700, // hourlyCap = 10,005
		Clock:                  func() time.Time { return baseNow },
	}, storeTrans, nil, consolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		t.Fatal("瞬时剩余额度不足不应调 LLM")
		return c.GrowthStepResult{}, nil
	}), nil, maintTrans)
	// 先消耗 9800，剩余 205（>0 但不足一次 Phase 2 预留）
	rPre, err := svcTrans.Budget().Reserve(baseNow, 0, 0, 7800, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svcTrans.Budget().Settle(rPre, 0, 0, 7800, 2000, false); err != nil {
		t.Fatal(err)
	}
	outTrans, errTrans := svcTrans.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if !errors.Is(errTrans, c.ErrGrowthBudgetExceeded) || !outTrans.Degraded || outTrans.DeadLetter {
		t.Fatalf("瞬时剩余额度不足应降级释放租约而非毒丸: out=%+v err=%v", outTrans, errTrans)
	}
	lTrans := storeTrans.leases[leaseKey(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)]
	if lTrans.Status != c.GrowthLeaseIdle || lTrans.ConsecutiveFailures != 0 {
		t.Fatalf("瞬时剩余额度不足不得记失败计数或进入 backoff: lease=%+v", lTrans)
	}

	// 4. 10k 小时固定上限 + 15k 批次：多条合计 15k 按固定容量(10005-2048=7957)缩批成功，单条 15k 毒丸隔离且不阻塞后续健康 scope
	store10k := newMemGrowthStore()
	text3k := strings.Repeat("b", 3000) // 5 条合计 ~15k > 7957，单条 ~3k 可装下
	for i := 0; i < 5; i++ {
		id := "cap10k-" + string(rune('a'+i))
		if err := store10k.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: id, Scope: c.GrowthScopeSelf, ConsolidationScope: c.ConsolidationScopeGlobal,
			Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-" + id},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"` + text3k + `"}`),
			ExtractedAt:   &extAt, CreatedAt: extAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var seen10k int
	svc10k := growth.NewService(growth.Config{
		WorkerID:               "worker-10k-shrink",
		TotalDailyTokenBudget:  1_000_000,
		TotalHourlyTokenBudget: 66_700, // hourlyCap = 10,005 -> fixedCap = 7,957
		Clock:                  func() time.Time { return baseNow },
	}, store10k, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		seen10k = len(req.Jobs)
		return c.GrowthStepResult{Done: true, InputTokens: 3500, OutputTokens: 200}, nil
	}), nil, nil)
	out10k, err := svc10k.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if err != nil || !out10k.Committed || seen10k <= 0 || seen10k >= 5 || out10k.ConsumedJobs != seen10k {
		t.Fatalf("10k 小时上限下 15k 批次应按固定容量缩批提交: out=%+v seen=%d err=%v", out10k, seen10k, err)
	}

	// 4b. 10k 小时固定上限下，单条 15k 无法装下 -> 毒丸隔离该 scope 且不阻塞后续健康 scope
	store10kPoison := newMemGrowthStore()
	text15k := strings.Repeat("c", 15000)
	if err := store10kPoison.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "cap10k-poison", Scope: c.GrowthScopeSelf, ConsolidationScope: c.ConsolidationScopeGlobal,
		Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-15k"},
		ExtractedJSON: []byte(`{"status":"extracted","summary":"` + text15k + `"}`),
		ExtractedAt:   &extAt, CreatedAt: extAt,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		id := "cap10k-ok-" + string(rune('a'+i))
		if err := store10kPoison.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: id, Scope: c.GrowthScopeSelf, ConsolidationScope: c.ConsolidationScopeGlobal,
			Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-" + id},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"ok"}`),
			ExtractedAt:   &extAt, CreatedAt: extAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		id := "cap10k-dm-" + string(rune('a'+i))
		if err := store10kPoison.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: id, OwnerPersonID: "person:healthy", Scope: event.ScopeUserPrivate,
			ConsolidationScope: c.PrivateDMScope("person:healthy"),
			Status:             c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-" + id},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"健康私聊"}`),
			ExtractedAt:   &extAt, CreatedAt: extAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	svc10kPoison := growth.NewService(growth.Config{
		WorkerID:               "worker-10k-poison",
		TotalDailyTokenBudget:  1_000_000,
		TotalHourlyTokenBudget: 66_700, // hourlyCap = 10,005
		Clock:                  func() time.Time { return baseNow },
	}, store10kPoison, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		return c.GrowthStepResult{Done: true, InputTokens: 600, OutputTokens: 100}, nil
	}), nil, nil)
	cyc10k, _ := svc10kPoison.RunCycle(context.Background())
	if cyc10k.Phase2Committed != 1 {
		t.Fatalf("10k 小时上限单条 15k 退避不得阻塞后续健康 scope: out=%+v", cyc10k)
	}

	// 5. 全局极小预算连首步输出都放不下：只释放租约跑维护，绝不得将队列死信或记失败计数
	storeTiny := newMemGrowthStore()
	seedReadyPhase2Jobs(t, storeTiny)
	maintTiny := &recordingMaint{}
	svcTiny := growth.NewService(growth.Config{
		WorkerID:                  "worker-tiny-budget",
		TotalDailyTokenBudget:     10_000, // dailyCap = 1500 < Phase2StepEstOutputTokens(2048)
		Phase2StepEstOutputTokens: 2048,
		Clock:                     func() time.Time { return baseNow },
	}, storeTiny, nil, consolidatorFunc(func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		t.Fatal("极小预算不应调 LLM")
		return c.GrowthStepResult{}, nil
	}), nil, maintTiny)
	outTiny, errTiny := svcTiny.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if !errors.Is(errTiny, c.ErrGrowthBudgetExceeded) || !outTiny.Degraded || !outTiny.SkippedLLM || outTiny.DeadLetter || maintTiny.calls.Load() != 1 {
		t.Fatalf("全局极小预算应只跑维护并释放租约: out=%+v maint=%d err=%v", outTiny, maintTiny.calls.Load(), errTiny)
	}
	lTiny := storeTiny.leases[leaseKey(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)]
	if lTiny.Status != c.GrowthLeaseIdle || lTiny.ConsecutiveFailures != 0 {
		t.Fatalf("全局极小预算不得记毒丸失败或死信队列: lease=%+v", lTiny)
	}
}

func TestGrowthPhase2MidStepPressureDegradesCleanlyAndNoKeyRunCycleSkipsFeed(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// 1. Phase 2 Step 1 正常，Step 2 预留前压力升高 -> 释放租约、仅跑维护、不记失败
	store := newMemGrowthStore()
	seedReadyPhase2Jobs(t, store)
	var highLoad atomic.Bool
	maint := &recordingMaint{}
	var stepsCalled atomic.Int32
	svc := growth.NewService(growth.Config{
		WorkerID:              "worker-midstep-pressure",
		TotalDailyTokenBudget: 1_000_000,
		Clock:                 func() time.Time { return now },
	}, store, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		stepsCalled.Add(1)
		if req.Step == 1 {
			highLoad.Store(true) // Step 1 结束后前台负载升高
			return c.GrowthStepResult{Done: false, InputTokens: 200, OutputTokens: 80}, nil
		}
		t.Fatal("压力升高后不得再调用 Step 2 LLM")
		return c.GrowthStepResult{}, nil
	}), pressureFunc(func(context.Context) (bool, string) {
		if highLoad.Load() {
			return true, "foreground_high_load"
		}
		return false, ""
	}), maint)

	out, err := svc.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if err != nil || !out.Degraded || !out.SkippedLLM || stepsCalled.Load() != 1 || maint.calls.Load() != 1 {
		t.Fatalf("Step 2 前压力升高应释放租约仅跑维护且不报错: out=%+v steps=%d maint=%d err=%v", out, stepsCalled.Load(), maint.calls.Load(), err)
	}
	l := store.leases[leaseKey(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)]
	if l.Status != c.GrowthLeaseIdle || l.ConsecutiveFailures != 0 {
		t.Fatalf("中途压力降级不得记为失败退避: lease=%+v", l)
	}

	// 2. 双客户端 nil（无 key 降级）在 RunCycle 拉取触发前直接维护且禁入队，但手动触发仍可用
	storeNoKey := newMemGrowthStore()
	var feedPolls atomic.Int32
	maintNoKey := &recordingMaint{}
	svcNoKey := growth.NewService(growth.Config{
		WorkerID: "worker-nokey-cycle",
		Clock:    func() time.Time { return now },
		TriggerFeed: triggerFeedFunc(func(context.Context, time.Time, time.Duration, int) ([]c.GrowthTriggerEvent, error) {
			feedPolls.Add(1)
			return []c.GrowthTriggerEvent{{
				Source: c.GrowthTriggerSessionSettled, SignalKey: "should-not-poll",
				Scope: event.ScopePublic, RawPayload: "不应自动入队",
			}}, nil
		}),
	}, storeNoKey, nil, nil, nil, maintNoKey)

	cyc, err := svcNoKey.RunCycle(context.Background())
	if err != nil || !cyc.Degraded || feedPolls.Load() != 0 || len(storeNoKey.jobs) != 0 || maintNoKey.calls.Load() != 1 {
		t.Fatalf("无 key 双客户端 nil 时 RunCycle 应在拉取触发前直接维护并禁入队: out=%+v polls=%d jobs=%d maint=%d err=%v",
			cyc, feedPolls.Load(), len(storeNoKey.jobs), maintNoKey.calls.Load(), err)
	}
	// 手动触发语义仍保持可用
	enq, err := svcNoKey.OnSessionSettled(context.Background(), c.GrowthTriggerEvent{
		SignalKey: "manual-ok", Scope: event.ScopePublic, RawPayload: "手动触发仍允许入队",
	})
	if err != nil || !enq || len(storeNoKey.jobs) != 1 {
		t.Fatalf("双客户端 nil 时手动触发应保持可用: enq=%v jobs=%d err=%v", enq, len(storeNoKey.jobs), err)
	}
}

type pressureFunc func(context.Context) (bool, string)

func (f pressureFunc) ShouldDegrade(ctx context.Context) (bool, string) { return f(ctx) }

func TestGrowthServicePhase1TokenKVIdempotentRedactionHTTPAccounting(t *testing.T) {
	fakeKey := "sk-" + "syntheticTokenKVTestKey12345"
	var httpCount atomic.Int32
	var seenUser string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCount.Add(1)
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("解码请求失败: %v", err)
		}
		if len(body.Messages) == 2 {
			seenUser = body.Messages[1].Content
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"kv1","model":"m","choices":[{"message":{"role":"assistant","content":"{\"status\":\"noop\",\"reason\":\"含脱敏占位普通对话\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":145,"completion_tokens":25}}`))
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

	now := time.Now().UTC().Truncate(time.Second)
	store := newMemGrowthStore()
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID:                  "p1-token-kv",
		Scope:               event.ScopePublic,
		RawPayload:          "用户提到了 token=abc 以及 [api_key=xyz]",
		SourceExperienceIDs: []string{"ep-kv-1"},
	}); err != nil {
		t.Fatal(err)
	}

	svc := growth.NewService(growth.Config{
		WorkerID:              "worker-token-kv",
		TotalDailyTokenBudget: 1_000_000,
		Clock:                 func() time.Time { return now },
	}, store, client, nil, nil, nil)

	out, err := svc.RunPhase1Once(context.Background())
	if err != nil || out.Degraded || out.SkippedLLM || out.Status != c.GrowthJobNoop {
		t.Fatalf("Phase 1 含 token=abc 输入应正常完成而非超预留降级: out=%+v err=%v", out, err)
	}
	if httpCount.Load() != 1 {
		t.Fatalf("应精确发起 1 次 HTTP 请求，实际 %d", httpCount.Load())
	}
	if !strings.Contains(seenUser, "token=[REDACTED_SECRET] 以及 [api_key=[REDACTED_SECRET]]") ||
		strings.Contains(seenUser, "abc") || strings.Contains(seenUser, "xyz") || strings.Contains(seenUser, "[REDACTED_SECRET]]]") {
		t.Fatalf("HTTP 正文脱敏结果异常: %q", seenUser)
	}
	if got := svc.Budget().Used(now); got != 170 {
		t.Fatalf("预算应按响应精确计费 170 tokens，实际 %d", got)
	}
}
