package app

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/obs"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	sc "RaiseMyFish/internal/runtime/shadowcog"
)

func TestConsolidationSchedulePG(t *testing.T) {
	ctx, db, s := shadowDB(t)
	e := shadowAppend(t, ctx, db.DB, 1)
	shadowCheck(t, shadowWorker(s).Replay(ctx, e.Seq, e.Seq))
	shadowCheck(t, s.AdvanceFastSeq(ctx, e.Seq))
	shadowCheck(t, s.AdvanceSafeSeq(ctx, e.Seq))
	shadowCheck(t, s.ScheduleConsolidation(ctx, c.Schedule{}))
	for range 2 {
		shadowCheck(t, s.ScheduleConsolidation(ctx, c.Schedule{L2Enabled: true, Backlog: 1}))
	}
	runner := sc.NewConsolidationRunner(s, sc.MockReasoner{})
	for range 2 {
		shadowCheck(t, runner.Step(ctx))
	}
	shadowCheck(t, s.ScheduleConsolidation(ctx, c.Schedule{L2Enabled: true, Backlog: 1}))
	var total, done int
	shadowCheck(t, db.DB.WithContext(ctx).Raw("SELECT count(*),count(*) FILTER (WHERE status='done') FROM job WHERE kind='shadow_cognition_consolidate'").Row().Scan(&total, &done))
	if done != 1 || total != done {
		t.Fatal("分层调度或幂等错误", total, done)
	}
	var leak bool
	shadowCheck(t, db.DB.WithContext(ctx).Raw("SELECT EXISTS(SELECT 1 FROM cog_consolidation_run r WHERE to_jsonb(r)::text LIKE '%private-canary%' OR to_jsonb(r)::text LIKE '%synthetic%')").Row().Scan(&leak))
	if leak {
		t.Fatal("审计包含正文或账号")
	}
}

func TestConsolidationCLI(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fixture.toml")
	shadowCheck(t, os.WriteFile(file, []byte("config_version=2\n"), 0600))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/shadow/consolidation" || r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"success":7,"body":"private-canary","account":"user-canary"}`))
	}))
	defer srv.Close()
	out, code := captureStdout(t, func() int {
		return CtlMain([]string{"--url", srv.URL, "--config", file, "--token", "fixture", "shadow", "consolidation"}, "test")
	})
	if code != 0 || strings.Contains(out, "canary") || !strings.Contains(out, `"success":7`) {
		t.Fatal("巩固 CLI 未按白名单输出")
	}
}

func TestW1MainConsolidation(t *testing.T) {
	a := &App{Config: config.Default()}
	a.Config.ShadowMemory.Enabled = true
	a.Config.ShadowMemory.L2Enabled = true
	a.Config.ShadowMemory.ConsolidationEnabled = true
	a.Config.LLM.Enabled = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "main" {
			t.Error("未复用主模型")
		}
		_, _ = w.Write([]byte(`{"model":"main","choices":[{"finish_reason":"stop","message":{"content":"成功"}}]}`))
	}))
	defer srv.Close()
	a.Config.LLM.BaseURL = srv.URL + "/v1"
	a.Config.LLM.Model = "main"
	a.Config.LLM.APIKeyEnv = "TEST_W1_MODEL_KEY"
	t.Setenv("TEST_W1_MODEL_KEY", "fixture")
	client, err := a.consolidationClient()
	shadowCheck(t, err)
	if text, _, err := client.Answer(t.Context(), "离线测试"); err != nil || text != "成功" {
		t.Fatal(text, err)
	}
	if err := a.startConsolidation(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestConsolidationPeakMeter(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	a := &App{Config: config.Default(), Usage: &obs.UsageRecorder{Store: db.Usage}, Now: func() time.Time { return now }}
	a.Config.ShadowMemory.Enabled = true
	a.Config.ShadowMemory.L2Enabled = true
	a.Config.ShadowMemory.ConsolidationEnabled = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"fixture","usage":{"prompt_tokens":10,"completion_tokens":2,"prompt_cache_hit_tokens":4},"choices":[{"finish_reason":"stop","message":{"content":"{\"changes\":[]}"}}]}`))
	}))
	defer srv.Close()
	a.Config.LLM.Enabled = true
	a.Config.LLM.BaseURL = srv.URL
	a.Config.LLM.Model = "fixture"
	a.Config.LLM.APIKeyEnv = "TEST_CONSOLIDATION_KEY"
	t.Setenv(a.Config.LLM.APIKeyEnv, "fixture")
	cached := .5
	a.Config.Billing.Prices = []config.ModelPrice{{Model: "fixture", InputPer1M: 3, CachedInputPer1M: &cached, OutputPer1M: 5, PeakMultiplier: 2}}
	client, err := a.consolidationClient()
	shadowCheck(t, err)
	req := c.Request{RunID: "r", Trigger: c.ExperienceTrigger, Partition: c.Partition{Level: "l2", Access: person.Access{Scope: event.ScopePublic}}}
	ev := c.Observation{ExperienceEvent: c.ExperienceEvent{Access: req.Access, ID: "a", SourceEventID: "a", SourceSeq: 1, Status: c.Active, EventAuthenticity: c.RecordedInbound, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim, Body: "合成经历"}}
	snap, err := c.BuildSnapshot(req, c.Limits{Count: 5, Page: 5, Tokens: 2048}, c.Cursor{}, []c.Observation{ev}, nil)
	shadowCheck(t, err)
	in := snap.Input()
	if input, output := (consolidationMeter{app: a, catalog: pricingCatalogFromConfig(a.Config.Billing)}).reserveRates(); input != 6 || output != 10 {
		t.Fatal("预算未采用配置上界", input, output)
	}
	for _, want := range []int64{60, 30} {
		_, u, err := client.Propose(ctx, in)
		shadowCheck(t, err)
		if u.Cost != want || client.Estimate(in).Cost < u.Cost {
			t.Errorf("结算 %d，期望 %d", u.Cost, want)
		}
		now = now.Add(3 * time.Hour)
	}
	in.Events = nil
	_, _, err = client.Propose(ctx, in)
	shadowCheck(t, err)
	s, err := db.Usage.SummarizeUsage(ctx, obs.UsageQuery{})
	shadowCheck(t, err)
	if s.Total.Calls != 2 || s.ByPurpose["l2_reflect"].OKCalls != 2 || s.PeakByModel["fixture"].Calls != 1 || obs.EstimateCost(s, pricingCatalogFromConfig(a.Config.Billing)).TotalCost != .00009 {
		t.Fatalf("巩固记账次数 %d，高峰 %d", s.Total.Calls, s.PeakByModel["fixture"].Calls)
	}
}
