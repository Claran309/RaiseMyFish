package growth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/runtime/growth"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestM47Phase2DeterministicGateSkipsWithoutRetryOrDeadLetter(t *testing.T) {
	now := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)

	t.Run("l2_under_3_days_and_l1_under_30_days_skip_with_desensitized_log", func(t *testing.T) {
		store := newGatedMemGrowthStore()
		for i, id := range []string{"ep-d1", "ep-d2"} {
			at := now.Add(-time.Duration(2-i) * 24 * time.Hour)
			store.evidence[id] = c.PersonaEvidence{
				ID: id, Owner: "", Person: "person:viewer1", Channel: "qq", Thread: "room-1",
				Scope: event.ScopePublic, Source: c.UserClaim, Modality: string(c.ModalityDialogue),
				Authenticity: c.RecordedInbound, At: at, Start: at.Add(-time.Minute), End: at.Add(time.Minute),
			}
		}
		extAt := now.Add(-25 * time.Hour)
		if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: "j-l2-2days", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
			Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-d1", "ep-d2"},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"两天聊到乌龙茶"}`),
			ExtractedAt:   &extAt, CreatedAt: extAt,
		}); err != nil {
			t.Fatal(err)
		}

		core, recorded := observer.New(zap.InfoLevel)
		svc := growth.NewService(growth.Config{
			WorkerID: "worker-m47-gate",
			Logger:   zap.New(core),
			Clock:    func() time.Time { return now },
		}, store, nil, consolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			return c.GrowthStepResult{
				Done: true,
				Proposals: []c.GrowthCandidate{
					{
						Layer:              c.LayerL2Pref,
						CanonicalKey:       "pref.secret_canary_key",
						Statement:          "私密正文CANARY喜欢喝乌龙茶",
						EvidenceEpisodeIDs: []string{"ep-d1", "ep-d2"},
						DeltaConfidence:    0.1,
					},
					{
						Layer:              c.LayerL1Trait,
						CanonicalKey:       "trait.secret_canary_key",
						Statement:          "私密特质CANARY温和耐心",
						EvidenceEpisodeIDs: []string{"ep-d1", "ep-d2"},
						DeltaStance:        0.02,
						DeltaConfidence:    0.02,
					},
				},
				InputTokens:  200,
				OutputTokens: 60,
			}, nil
		}), nil, nil)

		out, err := svc.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
		if err != nil || !out.Committed || out.DeadLetter || out.WrittenLedger != 0 || out.SkippedProposals != 2 {
			t.Fatalf("不足3天 L2 与不足30天 L1 应提案级正常跳过且不报错不死信，实际 out=%+v err=%v", out, err)
		}
		lease := store.leases[leaseKey(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)]
		if lease.Status != c.GrowthLeaseIdle || lease.ConsecutiveFailures != 0 {
			t.Fatalf("正常确定性门控不应消耗重试或进入退避，实际 lease=%+v", lease)
		}
		if store.jobs["j-l2-2days"].Status != c.GrowthJobConsolidated {
			t.Fatalf("作业应正常标记 consolidated（保留累积而非 dead_letter），实际 %s", store.jobs["j-l2-2days"].Status)
		}

		logs := recorded.All()
		if len(logs) != 2 {
			t.Fatalf("应输出 2 条结构化脱敏跳过日志，实际 %d: %+v", len(logs), logs)
		}
		rawLog, _ := json.Marshal(logs)
		for _, canary := range []string{"secret_canary_key", "私密正文CANARY", "私密特质CANARY", "person:viewer1"} {
			if strings.Contains(string(rawLog), canary) {
				t.Fatalf("确定性门控日志不得包含正文、键名或 PII (%q): %s", canary, string(rawLog))
			}
		}
		if !strings.Contains(string(rawLog), "l2_insufficient_days_or_sessions") || !strings.Contains(string(rawLog), "l1_insufficient_span_days") {
			t.Fatalf("结构化日志缺少固定确定性原因码: %s", string(rawLog))
		}
	})

	t.Run("mixed_batch_commits_valid_item_while_deferring_immature_l2", func(t *testing.T) {
		store := newGatedMemGrowthStore()
		at := now.Add(-25 * time.Hour)
		store.evidence["ep-mix-1"] = c.PersonaEvidence{
			ID: "ep-mix-1", Owner: "", Person: "person:viewer2", Channel: "qq", Thread: "room-1",
			Scope: event.ScopePublic, Source: c.UserClaim, Modality: string(c.ModalityDialogue),
			Authenticity: c.RecordedInbound, At: at, Start: at.Add(-time.Minute), End: at.Add(time.Minute),
		}
		if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: "j-mix-1", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
			Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-mix-1"},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"混合批次"}`),
			ExtractedAt:   &at, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}

		svc := growth.NewService(growth.Config{
			WorkerID: "worker-m47-mixed",
			Clock:    func() time.Time { return now },
		}, store, nil, consolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			return c.GrowthStepResult{
				Done: true,
				Proposals: []c.GrowthCandidate{
					{
						Layer:              c.LayerL2Pref,
						CanonicalKey:       "pref.short",
						Statement:          "刚提一次的偏好",
						EvidenceEpisodeIDs: []string{"ep-mix-1"},
					},
					{
						Layer:              c.LayerL3Relation,
						CanonicalKey:       "rel.viewer2.codeword",
						TargetPersonID:     "person:viewer2",
						Statement:          "和对方约定暗号星光",
						EvidenceEpisodeIDs: []string{"ep-mix-1"},
					},
				},
				InputTokens:  220,
				OutputTokens: 80,
			}, nil
		}), nil, nil)

		out, err := svc.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
		if err != nil || !out.Committed || out.WrittenLedger != 1 || out.SkippedProposals != 1 {
			t.Fatalf("混合批次应跳过不足3天 L2 并照常提交合法 L3，实际 out=%+v err=%v", out, err)
		}
		if len(store.ledger) != 1 || store.ledger[0].Layer != c.LayerL3Relation {
			t.Fatalf("混合批次落账内容异常: %+v", store.ledger)
		}
	})

	t.Run("bad_evidence_permission_and_truncation_still_fail_and_never_persist", func(t *testing.T) {
		store := newGatedMemGrowthStore()
		at := now.Add(-25 * time.Hour)
		// 注入跨主体私聊证据到公域，验证不放松证据权限校验
		store.evidence["ep-priv-leak"] = c.PersonaEvidence{
			ID: "ep-priv-leak", Owner: "person:other", Person: "person:other", Channel: "dm", Thread: "dm-other",
			Scope: event.ScopeUserPrivate, Source: c.UserClaim, Modality: string(c.ModalityDialogue),
			Authenticity: c.RecordedInbound, At: at, Start: at.Add(-time.Minute), End: at.Add(time.Minute),
		}
		if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: "j-bad-perm", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
			Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-priv-leak"},
			ExtractedJSON: []byte(`{"status":"extracted","summary":"越权证据"}`),
			ExtractedAt:   &at, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
		svcPerm := growth.NewService(growth.Config{
			WorkerID: "worker-m47-perm",
			Clock:    func() time.Time { return now },
		}, store, nil, consolidatorFunc(func(_ context.Context, _ c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			return c.GrowthStepResult{
				Done: true,
				Proposals: []c.GrowthCandidate{{
					Layer:              c.LayerL4Habit,
					CanonicalKey:       "habit.leak",
					Statement:          "私聊证据冒充公域",
					EvidenceEpisodeIDs: []string{"ep-priv-leak"},
				}},
				InputTokens: 100, OutputTokens: 40,
			}, nil
		}), nil, nil)
		outPerm, errPerm := svcPerm.RunPhase2Once(context.Background(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
		if !errors.Is(errPerm, c.ErrGrowthScopeViolation) || outPerm.Committed {
			t.Fatalf("跨作用域证据必须继续拒绝并进入退避，实际 out=%+v err=%v", outPerm, errPerm)
		}
		if store.leases[leaseKey(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)].ConsecutiveFailures != 1 {
			t.Fatal("权限校验失败应照常计入退避失败次数")
		}

		// Phase 1 截断响应绝不落库为 extracted
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"t1","model":"m","choices":[{"message":{"role":"assistant","content":"{\"status\":\"extracted\",\"summary\":\"truncated\",\"candidates\":[{\"layer\":\"L4_HABIT\",\"canonical_key\":\"h\",\"statement\":\"s\"}]}"},"finish_reason":"length"}],"usage":{"prompt_tokens":90,"completion_tokens":2048}}`))
		}))
		defer srv.Close()
		client, err := llm.NewGrowthClient(llm.GrowthClientOptions{
			BaseURL: srv.URL + "/v1", APIKey: "sk-" + "syntheticM47Trunc123456", Model: "m", Timeout: time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		storeP1 := newMemGrowthStore()
		if err := storeP1.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID: "j-p1-trunc", Scope: event.ScopePublic, RawPayload: "截断测试", SourceExperienceIDs: []string{"ep-1"},
		}); err != nil {
			t.Fatal(err)
		}
		svcP1 := growth.NewService(growth.Config{WorkerID: "w-p1-trunc", Clock: func() time.Time { return now }}, storeP1, client, nil, nil, nil)
		outP1, errP1 := svcP1.RunPhase1Once(context.Background())
		if !errors.Is(errP1, c.ErrGrowthOutputTruncated) || outP1.Status != c.GrowthJobFailed || outP1.Reason != "output_truncated" {
			t.Fatalf("Phase 1 截断应拒绝且不落库 extracted，实际 out=%+v err=%v", outP1, errP1)
		}
		if len(storeP1.jobs["j-p1-trunc"].ExtractedJSON) != 0 {
			t.Fatalf("截断响应不得写入 extracted_json: %s", string(storeP1.jobs["j-p1-trunc"].ExtractedJSON))
		}
	})
}

func TestM47Phase2ActiveRelationContextDedupUpdateAndCrossScopeGuard(t *testing.T) {
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	store := newGatedMemGrowthStore()

	// 预置两个不同作用域的活跃 L3_RELATION，验证严格同作用域注入与防跨域
	store.ledger = append(store.ledger,
		c.PersonaLedgerEntry{
			ID: "pl-azhe-1", OwnerPersonID: "person:azhe", Scope: event.ScopeUserPrivate,
			Layer: c.LayerL3Relation, CanonicalKey: "relazhecodeword", TargetPersonID: "person:azhe",
			Statement: "对方说「星海起浪」时我回「小鱼归港」", Status: "active",
			EvidenceEpisodeIDs: []string{"ep-azhe-1"}, Version: 1,
		},
		c.PersonaLedgerEntry{
			ID: "pl-laodan-1", OwnerPersonID: "person:laodan", Scope: event.ScopeUserPrivate,
			Layer: c.LayerL3Relation, CanonicalKey: "rellaodancodeword", TargetPersonID: "person:laodan",
			Statement: "烤冷面私聊暗号", Status: "active",
			EvidenceEpisodeIDs: []string{"ep-laodan-1"}, Version: 1,
		},
	)
	at := now.Add(-25 * time.Hour)
	store.evidence["ep-azhe-2"] = c.PersonaEvidence{
		ID: "ep-azhe-2", Owner: "person:azhe", Person: "person:azhe", Channel: "dm", Thread: "dm:fish:azhe",
		Scope: event.ScopeUserPrivate, Source: c.UserClaim, Modality: string(c.ModalityDialogue),
		Authenticity: c.RecordedInbound, At: at, Start: at.Add(-time.Minute), End: at.Add(time.Minute),
	}
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "j-azhe-2", OwnerPersonID: "person:azhe", Scope: event.ScopeUserPrivate,
		ConsolidationScope: c.PrivateDMScope("person:azhe"), Status: c.GrowthJobExtracted,
		SourceExperienceIDs: []string{"ep-azhe-2"},
		ExtractedJSON:       []byte(`{"status":"extracted","summary":"再次约定暗号星海起浪回小鱼归港"}`),
		ExtractedAt:         &at, CreatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}

	var seenRels []c.ActiveRelationSummary
	svc := growth.NewService(growth.Config{
		WorkerID: "worker-m47-rel",
		Clock:    func() time.Time { return now },
	}, store, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		seenRels = append([]c.ActiveRelationSummary(nil), req.ExistingRelations...)
		return c.GrowthStepResult{
			Done: true,
			Proposals: []c.GrowthCandidate{{
				Layer:              c.LayerL3Relation,
				CanonicalKey:       "rel.azhe.codeword_alias", // 故意传不同别名，验证按 target_ledger_id 统一 key 更新而不产生双 active
				TargetPersonID:     "person:azhe",
				TargetLedgerID:     "pl-azhe-1",
				Operation:          "reinforce",
				Statement:          "对方说「星海起浪」时我回「小鱼归港」（再次确认）",
				EvidenceEpisodeIDs: []string{"ep-azhe-2"},
				DeltaConfidence:    0.1,
			}},
			InputTokens: 250, OutputTokens: 80,
		}, nil
	}), nil, nil)

	out, err := svc.RunPhase2Once(context.Background(), "person:azhe", c.PrivateDMScope("person:azhe"))
	if err != nil || !out.Committed || out.WrittenLedger != 1 {
		t.Fatalf("同作用域 L3_RELATION reinforce 更新失败: out=%+v err=%v", out, err)
	}
	if len(seenRels) != 1 || seenRels[0].ID != "pl-azhe-1" {
		t.Fatalf("Phase 2 应仅注入严格同作用域活跃 L3_RELATION（禁止泄漏他人），实际 %+v", seenRels)
	}
	activeCount := 0
	supersededOld := false
	for _, row := range store.ledger {
		if row.OwnerPersonID != "person:azhe" {
			continue
		}
		if row.ID == "pl-azhe-1" && row.Status == "superseded" {
			supersededOld = true
		}
		if row.Status == "active" {
			activeCount++
			if row.CanonicalKey != "relazhecodeword" || row.SupersedesID != "pl-azhe-1" || len(row.EvidenceEpisodeIDs) != 2 {
				t.Fatalf("更新后的活跃行应统一 canonical_key、链接 supersedes_id 并保留合并证据: %+v", row)
			}
		}
	}
	if !supersededOld || activeCount != 1 {
		t.Fatalf("同暗号更新后旧行应 superseded 且仅保留 1 条 active，实际 superseded=%v activeCount=%d", supersededOld, activeCount)
	}
}

type historyStore struct{ *memGrowthStore }

func (historyStore) ListGlobalGrowthHistory(context.Context) ([]c.GrowthCandidate, error) {
	return []c.GrowthCandidate{{Layer: c.LayerL2Pref, CanonicalKey: "tea", Statement: "喜欢茶", EvidenceEpisodeIDs: []string{"old"}}}, nil
}

func TestM47Phase2History(t *testing.T) {
	for _, tc := range []struct {
		layer c.PersonaLayer
		ids   []string
		ok    bool
	}{
		{c.LayerL2Pref, []string{"new", "old"}, true},
		{c.LayerL2Pref, []string{"old"}, false},
		{c.LayerL2Pref, []string{"new", "fake"}, false},
		{c.LayerL2Pref, []string{"new", "old", "old"}, false},
		{c.LayerL4Habit, []string{"new", "old"}, false},
	} {
		now := time.Now().UTC()
		store := historyStore{newMemGrowthStore()}
		if err := store.EnqueueExtractionJob(t.Context(), c.GrowthExtractionJob{ID: "job", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal, Status: c.GrowthJobExtracted, CreatedAt: now.Add(-25 * time.Hour), SourceExperienceIDs: []string{"new"}, ExtractedJSON: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
		svc := growth.NewService(growth.Config{Clock: func() time.Time { return now }}, store, nil, consolidatorFunc(func(_ context.Context, r c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			sys, wire, allowed, err := c.BuildPhase2WireInputWithRelations(r.OwnerPersonID, r.ConsolidationScope, r.Step, r.MaxSteps, r.Jobs, r.PriorCandidates, r.ExistingRelations, true, r.History...)
			if err != nil || len(r.Jobs) != 1 || len(allowed) != 2 || !strings.Contains(wire, "history_candidates") || r.MaxInputTokens != c.EstimateGrowthInputTokenUpperBound(sys, wire) {
				t.Fatalf("历史上下文或预算不符 %v %s", err, wire)
			}
			return c.GrowthStepResult{Done: true, InputTokens: 1, OutputTokens: 1, Proposals: []c.GrowthCandidate{{Layer: tc.layer, CanonicalKey: "tea", Statement: "喜欢茶", EvidenceEpisodeIDs: tc.ids}}}, nil
		}), nil, nil)
		out, err := svc.RunPhase2Once(t.Context(), "", c.ConsolidationScopeGlobal)
		if out.Committed != tc.ok || (!tc.ok && !errors.Is(err, c.ErrGrowthInvalidPayload)) {
			t.Errorf("%v: %+v %v", tc, out, err)
		}
	}
}
