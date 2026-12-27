package growth_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/runtime/growth"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestM49DirectGlobalRelationSkip(t *testing.T) {
	now := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	store := newGatedMemGrowthStore()
	for i, id := range []string{"ep-d1", "ep-d2", "ep-d3"} {
		at := now.Add(-time.Duration(4-i) * 24 * time.Hour)
		store.evidence[id] = c.PersonaEvidence{
			ID: id, Owner: "", Person: "person:viewer1", Channel: "qq", Thread: "room-1",
			Scope: event.ScopePublic, Source: c.UserClaim, Modality: string(c.ModalityDialogue),
			Authenticity: c.RecordedInbound, At: at, Start: at.Add(-time.Minute), End: at.Add(time.Minute),
		}
	}
	extAt := now.Add(-25 * time.Hour)
	if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
		ID: "j-m49", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
		Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-d1", "ep-d2", "ep-d3"},
		ExtractedJSON: []byte(`{"status":"extracted","summary":"三天聊到乌龙茶"}`),
		ExtractedAt:   &extAt, CreatedAt: extAt,
	}); err != nil {
		t.Fatal(err)
	}

	core, recorded := observer.New(zap.InfoLevel)
	svc := growth.NewService(growth.Config{
		WorkerID: "worker-m49-gate",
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
					EvidenceEpisodeIDs: []string{"ep-d1", "ep-d2", "ep-d3"},
					DeltaConfidence:    0.1,
				},
				{
					Layer: c.LayerL3Relation, CanonicalKey: "rel.canary", TargetPersonID: "person:canary", Statement: "正文canary", EvidenceEpisodeIDs: []string{"fake"},
				},
			},
			InputTokens: 200, OutputTokens: 60,
		}, nil
	}), nil, nil)
	out, err := svc.RunPhase2Once(t.Context(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if err != nil || !out.Committed || out.WrittenLedger != 1 || out.SkippedProposals != 1 || out.SkipReasons[0].Reason != "global_self_l3_forbidden" {
		t.Fatalf("应只跳过全局关系 %+v %v", out, err)
	}
	logs, _ := json.Marshal(recorded.All())
	if recorded.Len() != 1 || strings.Contains(strings.ToLower(string(logs)), "canary") || !strings.Contains(string(logs), "global_self_l3_forbidden") {
		t.Fatalf("跳过日志异常 %s", logs)
	}
}

func TestM49AllGlobalRelationsSkipped(t *testing.T) {
	now := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	store := newGatedMemGrowthStore()
	at := now.Add(-25 * time.Hour)
	if err := store.EnqueueExtractionJob(t.Context(), c.GrowthExtractionJob{
		ID: "j-only", Scope: event.ScopePublic, ConsolidationScope: c.ConsolidationScopeGlobal,
		Status: c.GrowthJobExtracted, SourceExperienceIDs: []string{"ep-only"}, ExtractedAt: &at, CreatedAt: at,
		ExtractedJSON: []byte(`{"status":"extracted","summary":"合成约定"}`),
	}); err != nil {
		t.Fatal(err)
	}
	svc := growth.NewService(growth.Config{WorkerID: "worker-only", Clock: func() time.Time { return now }}, store, nil, consolidatorFunc(func(_ context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
		if len(req.PriorCandidates) != 0 {
			t.Fatal("非法关系进入下一步")
		}
		return c.GrowthStepResult{Done: req.Step == 2, Proposals: []c.GrowthCandidate{{Layer: c.LayerL3Relation}}, InputTokens: 100, OutputTokens: 20}, nil
	}), nil, nil)
	out, err := svc.RunPhase2Once(t.Context(), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if err != nil || !out.Committed || out.WrittenLedger != 0 || out.SkippedProposals != 2 || store.jobs["j-only"].Status != c.GrowthJobConsolidated {
		t.Fatalf("全过滤应成功消费 %+v %v", out, err)
	}
}
