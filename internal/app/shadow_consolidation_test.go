package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
