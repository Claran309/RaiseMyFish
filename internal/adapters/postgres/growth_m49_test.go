package postgres_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gorm.io/gorm"

	"RaiseMyFish/internal/adapters/llm"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/growth"
)

func TestPG17M49GlobalRelationDoesNotBlockThreeDayPreference(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()

	u, err := shadow.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "m49-norm-user"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	expIDs := make([]string, 0, 3)
	for i := range 3 {
		at := t0.Add(time.Duration(i*24) * time.Hour)
		eid := fmt.Sprintf("exp-m49-norm-%d", i+1)
		expIDs = append(expIDs, eid)
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: eid, SourceEventID: "src-" + eid, SourceSeq: int64(1010 + i), OccurredAt: at,
			Original: u.Account, PersonID: u.PersonID, BindingVersion: u.Version,
			Access: p.Access{Scope: event.ScopePublic}, EventAuthenticity: c.RecordedInbound,
			ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "喜欢桂花乌龙茶且今天心情不错",
		}); err != nil {
			t.Fatal(err)
		}
	}
	winEnd := t0.Add(48 * time.Hour)
	now := winEnd.Add(25 * time.Hour)
	simNow := pg.WithSimNow(ctx, now)
	if err := store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, winEnd), c.GrowthExtractionJob{
		ID: "job-m49-norm", Scope: event.ScopePublic, WindowStart: t0, WindowEnd: winEnd,
		SourceExperienceIDs: expIDs, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	if err := pg.WithGrowthTx(simNow, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Exec(`UPDATE growth_extraction_jobs SET extracted_json = '{"status":"extracted","summary":"三日茶饮偏好与状态"}'::jsonb, extracted_at = ? WHERE id = 'job-m49-norm'`, winEnd).Error
	}); err != nil {
		t.Fatal(err)
	}

	payload := fmt.Sprintf(`{"done":true,"proposals":[
{"layer":"L3_RELATION","canonical_key":"rel.m49.blocked","statement":"合成约定","evidence_episode_ids":[%q]},
{"layer":"L2_PREF","canonical_key":"pref.m49.tea","statement":"喜欢喝桂花乌龙茶","evidence_episode_ids":[%q,%q,%q],"curiosity_valence":0.7}
]}`, expIDs[0], expIDs[0], expIDs[1], expIDs[2])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp, _ := json.Marshal(map[string]any{
			"id": "m49-norm-resp", "model": "deepseek-chat",
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": payload}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 120, "completion_tokens": 80},
		})
		_, _ = w.Write(resp)
	}))
	defer srv.Close()

	client, err := llm.NewGrowthClient(llm.GrowthClientOptions{
		BaseURL: srv.URL + "/v1", APIKey: "sk-" + "syntheticM49Norm123456", Model: "deepseek-chat", Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := growth.NewService(growth.Config{
		WorkerID: "pg-m49-norm",
		Clock:    func() time.Time { return now },
	}, store.Growth, client, client, nil, nil)

	out, err := svc.RunPhase2Once(simNow, c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if err != nil || !out.Committed || out.DeadLetter || out.ConsumedJobs != 1 || out.WrittenLedger != 1 || out.SkippedProposals != 1 || out.SkipReasons[0].Reason != "global_self_l3_forbidden" {
		t.Fatalf("只允许三天偏好落库 %+v %v", out, err)
	}
	var valid bool
	if err := pg.WithGrowthTx(simNow, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT EXISTS (SELECT 1 FROM growth_extraction_jobs WHERE id='job-m49-norm' AND status='consolidated' AND consolidated_at IS NOT NULL)
AND EXISTS (SELECT 1 FROM persona_ledger WHERE status='active' AND layer='L2_PREF' AND canonical_key='prefm49tea')
AND NOT EXISTS (SELECT 1 FROM persona_ledger WHERE layer='L3_RELATION' AND canonical_key='relm49blocked')`).Row().Scan(&valid)
	}); err != nil || !valid {
		t.Fatalf("全局关系隔离或作业状态异常 valid=%v err=%v", valid, err)
	}
}
