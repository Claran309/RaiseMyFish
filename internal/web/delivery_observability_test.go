package web_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/app"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/obs"
	webv2 "RaiseMyFish/internal/web"
)

func TestWebExposesNonDeliveryReasonsInAPIMetricsAndOverviewPage(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Sender: dryrun.NewWithClock(func() time.Time { return now }),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close(ctx) }()

	a.Metrics.RecordNonDelivery(obs.NonDeliveryEvent{
		Stage:         "policy_rejected",
		Reason:        "blocked_word",
		Channel:       "dm",
		ThreadID:      "dm:fake-owner:fake-peer",
		OpportunityID: "opp-dm:fake-owner:fake-peer-1-0",
		ActionID:      "act-dead-1",
		At:            now,
	})
	a.Metrics.RecordNonDelivery(obs.NonDeliveryEvent{
		Stage:         "worker",
		Reason:        "empty_reply",
		Channel:       "qq",
		ThreadID:      "qq:fake-owner:private:fake-peer",
		OpportunityID: "opp-qq:fake-owner:private:fake-peer-2-0",
		At:            now.Add(time.Second),
	})
	if err := a.Stores.Attention.SaveOpportunity(ctx, attention.Opportunity{
		ID: "opp-dm:fake-owner:fake-peer-1-0", ThreadID: "dm:fake-owner:fake-peer", Channel: event.ChannelDM, Kind: attention.KindDirect,
		Status: attention.StatusDead, Mode: action.ModeFast, LastError: "blocked_word", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Stores.Attention.SaveOpportunity(ctx, attention.Opportunity{
		ID: "opp-qq:fake-owner:private:fake-peer-2-0", ThreadID: "qq:fake-owner:private:fake-peer", Channel: event.ChannelQQ, Kind: attention.KindDirect,
		Status: attention.StatusRetryWait, Mode: action.ModeFast, LastError: "empty_reply", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	if err := a.Stores.Attention.SaveOpportunity(ctx, attention.Opportunity{
		ID: "opp-dm:fake-owner:fake-peer-3-0", ThreadID: "dm:fake-owner:fake-peer", Channel: event.ChannelDM, Kind: attention.KindDirect,
		Status: attention.StatusExpired, Mode: action.ModeFast, LastError: "expired", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "secret", DryRun: true, Operator: a.Operator,
		Events: a.Stores.Events, Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts,
		Actions: a.Stores.Actions, Attention: a.Stores.Attention,
		Self: a.Stores.Self, Memory: a.Stores.Memory, Approvals: a.Stores.Operator,
		Audit: a.Stores.Audit, Usage: a.Stores.Usage, Metrics: a.Metrics,
		Now: func() time.Time { return now }, StartedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()
	do := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Operator-Token", "secret")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	for _, ep := range []string{"/api/status", "/api/overview"} {
		rec := do(ep)
		body := rec.Body.String()
		if strings.Contains(body, "fake-peer") || strings.Contains(body, "fake-owner") {
			t.Fatalf("%s 泄露私聊账号", ep)
		}
		if rec.Code != http.StatusOK ||
			!strings.Contains(body, `"non_delivery_reasons"`) ||
			!strings.Contains(body, `"blocked_word":1`) ||
			!strings.Contains(body, `"empty_reply":1`) ||
			!strings.Contains(body, `"latest_dead_opportunity"`) ||
			!strings.Contains(body, `"latest_retry_opportunity"`) {
			t.Fatalf("%s 缺少未发送原因可观测字段：%d %s", ep, rec.Code, body)
		}
	}

	metricsRec := do("/metrics")
	metricsBody := metricsRec.Body.String()
	if metricsRec.Code != http.StatusOK ||
		!strings.Contains(metricsBody, `fish_non_delivery_total{reason="blocked_word"} 1`) ||
		!strings.Contains(metricsBody, `fish_non_delivery_total{reason="empty_reply"} 1`) {
		t.Fatalf("/metrics 缺少 fish_non_delivery_total：%d %s", metricsRec.Code, metricsBody)
	}

	pageRec := do("/")
	pageBody := pageRec.Body.String()
	if pageRec.Code != http.StatusOK ||
		!strings.Contains(pageBody, "未发送原因分布") ||
		!strings.Contains(pageBody, `id="ov-non-delivery-reasons"`) {
		t.Fatalf("概览页缺少未发送原因分布断言：%d", pageRec.Code)
	}
}
