package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/app"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	webv2 "RaiseMyFish/internal/web"
)

func TestApproveReportsConfirmedDeliveryWhenEventWriteFails(t *testing.T) {
	ctx := context.Background()
	backend := inmem.New()
	sender := dryrun.New()
	rules := policy.DefaultActionPolicy()
	rules.AutoApproveLive = false
	dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, nil)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := dispatcher.Submit(ctx, action.Proposal{ID: "fixture-action", IdempotencyKey: "fixture-key",
		ActorID: "fish", Channel: event.ChannelLive, ThreadID: "live:fixture", Text: "测试"})
	if err != nil || pending.Status != action.StatusWaitingApproval {
		t.Fatalf("测试动作未进入待审批：%s %v", pending.Status, err)
	}
	svc, err := operator.New(operator.Deps{
		SelfID: "fish", Store: backend.Operator, Self: backend.Self, Actions: backend.Actions,
		Dispatcher: dispatcher, Contexts: backend.Contexts,
		OnAcked: func(_ context.Context, act action.Action) error {
			return &action.RecordError{ActionID: act.ID, Step: "action-acked", Err: errors.New("fixture-storage-detail")}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server, err := webv2.New(webv2.Deps{Token: "fixture-token", Operator: svc, Events: backend.EventLog,
		Scenes: backend.Scenes, Contexts: backend.Contexts, Actions: backend.Actions, Approvals: backend.Operator})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"reason":`, `{"reason":42}`, `{}{}`, "null", "{}" + strings.Repeat(" ", 4095)} {
		bad := httptest.NewRequest(http.MethodPost, "/api/approvals/"+pending.ID+"/approve", strings.NewReader(raw))
		bad.Header.Set("Authorization", "Bearer fixture-token")
		rejected := httptest.NewRecorder()
		server.Handler().ServeHTTP(rejected, bad)
		if rejected.Code != http.StatusBadRequest || sender.Stats().Attempts != 0 {
			t.Fatalf("无效审批体触发操作：HTTP %d，尝试 %d", rejected.Code, sender.Stats().Attempts)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/approvals/"+pending.ID+"/approve", nil)
	req.Header.Set("Authorization", "Bearer fixture-token")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, "平台投递已确认") ||
		!strings.Contains(body, pending.ID) || !strings.Contains(body, "action-acked") ||
		strings.Contains(body, "fixture-storage-detail") || sender.Stats().Attempts != 1 {
		t.Fatalf("审批错误应保留平台确认与失败写点：%d %s", rec.Code, body)
	}
}

func TestWebPagesAndApprovalFlow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 2, 0, 0, 0, time.UTC)
	sender := dryrun.New()
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Sender: sender, Script: func(req reasoner.Request) (reasoner.Response, error) {
			return reasoner.Response{
				Text: "我在。", Model: "test-chat", RequestID: "web-req-" + req.Purpose + "-" + req.TraceID,
				Usage: reasoner.Usage{
					PromptTokens:       obs.IntPtr(100),
					CachedPromptTokens: obs.IntPtr(40),
					CompletionTokens:   obs.IntPtr(20),
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if err := a.Stores.Attention.SaveOpportunity(ctx, attention.Opportunity{
		ID: "expired-web", ThreadID: "live:1", Channel: event.ChannelLive, Kind: attention.KindLiveJoke,
		Status: attention.StatusExpired, LastError: attention.ExpiredBeforeContext, CreatedAt: now, Deadline: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Stores.Self.SaveGrowth(ctx, self.GrowthLog{
		ID: "growth-web", Kind: "belief", Candidate: "更愿意聊游戏",
		Evidence: []string{"e1", "e2", "e3"}, Gate: "等待主人审批", Status: "pending", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ingest(ctx, event.MarkDMInboundEligible(event.Event{
		ID: "dm-web-1", ThreadID: "dm-web", Channel: event.ChannelDM, ActorID: "u1", ActorName: "甲",
		AddresseeID: "fish", Kind: event.KindMessage, Text: "你在吗？", Scope: event.ScopeUserPrivate,
		OccurredAt: now, ReceivedAt: now,
	}, "fish", "u1", "dm-web-1")); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, "dm-web"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	lister := a.Stores.Actions.(action.Lister)
	pending, err := lister.ListActions(ctx, action.StatusWaitingApproval, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("私信动作应等待审批：%+v %v", pending, err)
	}
	cachedPrice := 0.5
	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "secret", DryRun: true, Operator: a.Operator, Events: a.Stores.Events,
		Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts, Actions: a.Stores.Actions,
		Attention: a.Stores.Attention,
		Approvals: a.Stores.Operator, Audit: a.Stores.Audit, Usage: a.Stores.Usage,
		Billing: obs.PricingCatalog{
			Currency: "CNY",
			Prices: []obs.ModelPrice{{
				Model: "test-chat", InputPer1M: 2.0, CachedInputPer1M: &cachedPrice, OutputPer1M: 8.0,
			}},
		},
		Metrics: a.Metrics, Now: func() time.Time { return now },
		WatchStatus: func() any {
			return map[string]any{
				"state": "degraded", "last_error": "ASR unavailable",
				"last_stream_id": "100", "last_thread_id": "live:100",
				"recent_observations": []map[string]any{{
					"id": "obs-1", "stream_id": "100", "thread_id": "live:100",
				}},
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()
	do := func(method, path, body string, token bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token {
			req.Header.Set("X-Operator-Token", "secret")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := do(http.MethodGet, "/", "", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("远程无 token 应拒绝：%d", rec.Code)
	}
	if rec := do(http.MethodGet, "/", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "概览") || !strings.Contains(rec.Body.String(), "为什么这样回复") ||
		!strings.Contains(rec.Body.String(), "过期机会") || !strings.Contains(rec.Body.String(), "看播与在场") ||
		!strings.Contains(rec.Body.String(), "投递状态") || !strings.Contains(rec.Body.String(), "下次尝试") ||
		!strings.Contains(rec.Body.String(), "已记录用量（持久化）") ||
		!strings.Contains(rec.Body.String(), "估算金额（本地报价）") ||
		!strings.Contains(rec.Body.String(), "供应商实际账单") ||
		!strings.Contains(rec.Body.String(), "未接入") {
		t.Fatalf("概览页缺少断言：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/actions", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "最近 50 条动作") || !strings.Contains(rec.Body.String(), "结果待确认") {
		t.Fatalf("动作页应展示结构化账本：%d", rec.Code)
	}
	if rec := do(http.MethodGet, "/scenes", "", true); rec.Code != http.StatusOK ||
		strings.Index(rec.Body.String(), "global.FishUI") < 0 ||
		strings.Index(rec.Body.String(), "global.FishUI") >= strings.Index(rec.Body.String(), `window.FishPages["scenes"]`) {
		t.Fatalf("场景页需要先加载公共脚本：%d", rec.Code)
	}
	for _, path := range []string{"/scenes", "/messages", "/self", "/approvals", "/growth", "/memory", "/knowledge", "/logs", "/accounts", "/why", "/operator"} {
		rec := do(http.MethodGet, path, "", true)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `<pre id="out"`) ||
			!strings.Contains(rec.Body.String(), `aria-label="主导航"`) {
			t.Fatalf("%s 应展示结构化页面：%d", path, rec.Code)
		}
	}
	if rec := do(http.MethodGet, "/why", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "ContextSnapshot") {
		t.Fatalf("解释页缺少 ContextSnapshot：%d", rec.Code)
	}
	if rec := do(http.MethodGet, "/operator", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "主人控制") {
		t.Fatalf("主人控制页缺少断言：%d", rec.Code)
	}
	if rec := do(http.MethodGet, "/growth", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "成长审批") {
		t.Fatalf("成长审批页缺少断言：%d", rec.Code)
	}
	if rec := do(http.MethodGet, "/api/growth/pending", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "growth-web") {
		t.Fatalf("成长待审批 API 缺少候选：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/growth/growth-web/approve", `{"reason":"证据足够"}`, true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "approved") {
		t.Fatalf("成长批准失败：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/metrics", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "fish_llm_calls_total") ||
		!strings.Contains(rec.Body.String(), "fish_opportunity_retries_total") ||
		!strings.Contains(rec.Body.String(), "fish_memory_extracted_total") {
		t.Fatalf("metrics 缺少 LLM token 指标：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/status", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "retry_dead") ||
		!strings.Contains(rec.Body.String(), `"opportunity_expired":1`) ||
		!strings.Contains(rec.Body.String(), attention.ExpiredBeforeContext) ||
		!strings.Contains(rec.Body.String(), "ASR unavailable") ||
		!strings.Contains(rec.Body.String(), `"stream_id":"100"`) ||
		!strings.Contains(rec.Body.String(), `"thread_id":"live:100"`) {
		t.Fatalf("status API 缺少 retry/dead/watch：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/overview", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "expired-web") ||
		!strings.Contains(rec.Body.String(), `"dry_run":true`) ||
		!strings.Contains(rec.Body.String(), `"last_stream_id":"100"`) ||
		!strings.Contains(rec.Body.String(), `"last_thread_id":"live:100"`) ||
		!strings.Contains(rec.Body.String(), `"provider_billing"`) ||
		!strings.Contains(rec.Body.String(), `"未接入"`) ||
		!strings.Contains(rec.Body.String(), `"estimate"`) ||
		!strings.Contains(rec.Body.String(), `"recorded"`) {
		t.Fatalf("overview API 缺少 stream/thread/usage 映射：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/usage", "", true); rec.Code != http.StatusOK {
		t.Fatalf("usage API 失败：%d %s", rec.Code, rec.Body.String())
	} else {
		var payload struct {
			Persistent bool `json:"persistent"`
			Recorded   struct {
				Total obs.UsageBucket `json:"total"`
			} `json:"recorded"`
			Estimate        obs.CostEstimate     `json:"estimate"`
			ProviderBilling obs.ProviderBilling  `json:"provider_billing"`
			Recent          []obs.LLMUsageRecord `json:"recent"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("解析 /api/usage 失败：%v", err)
		}
		if !payload.Persistent || payload.Recorded.Total.Calls == 0 || payload.Recorded.Total.CachedPromptTokens == 0 {
			t.Fatalf("/api/usage 缺少持久化与缓存用量：%+v", payload)
		}
		if payload.Estimate.Status != "estimated" || payload.Estimate.TotalCost <= 0 {
			t.Fatalf("/api/usage 估算金额异常：%+v", payload.Estimate)
		}
		if payload.ProviderBilling.Connected || payload.ProviderBilling.Label != "未接入" {
			t.Fatalf("供应商实际账单应继续显示未接入：%+v", payload.ProviderBilling)
		}
		if len(payload.Recent) == 0 {
			t.Fatalf("/api/usage 缺少明细记录：%+v", payload)
		}
	}
	if rec := do(http.MethodGet, "/api/usage?hours=bad", "", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 hours 参数应返回 400：%d", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/operator/ask", `{"question":"你现在在线吗？"}`, true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "账本结论") {
		t.Fatalf("主人问答失败：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/operator/pause", `{"reason":"test"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("暂停失败：%d", rec.Code)
	}
	if !a.Operator.Paused() {
		t.Fatal("暂停状态未生效")
	}
	if rec := do(http.MethodPost, "/api/operator/resume", `{"reason":"test"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("恢复失败：%d", rec.Code)
	}
	if a.Operator.Paused() {
		t.Fatal("恢复状态未生效")
	}
	rec := do(http.MethodGet, "/api/approvals", "", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), pending[0].ID) {
		t.Fatalf("审批 API 缺动作：%d %s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodPost, "/api/approvals/"+pending[0].ID+"/approve", `{"reason":"test"}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("批准失败：%d %s", rec.Code, rec.Body.String())
	}
	acked, err := lister.ListActions(ctx, action.StatusAcked, 10)
	if err != nil || len(acked) != 1 || sender.Stats().Sent != 1 {
		t.Fatalf("批准后应发送并记账：%+v %v sender=%+v", acked, err, sender.Stats())
	}
	if rec := do(http.MethodGet, "/api/overview", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"recent_confirmed_by_channel":{"dm":1}`) {
		t.Fatalf("概览应按渠道统计已确认动作：%d", rec.Code)
	}
	snapshotID := acked[0].ContextSnapshotID
	rec = do(http.MethodGet, "/api/explain?snapshot_id="+snapshotID, "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("解释 API 失败：%d %s", rec.Code, rec.Body.String())
	}
	var explanation map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &explanation); err != nil || !strings.Contains(rec.Body.String(), "Manifest") {
		t.Fatalf("解释响应缺少 manifest：%v %s", err, rec.Body.String())
	}
	rec = do(http.MethodGet, "/api/explain?snapshot_id="+snapshotID+"&action_id="+acked[0].ID, "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("匹配的动作和快照应可查询：%d %s", rec.Code, rec.Body.String())
	}
	previous := corecontext.Snapshot{ID: "ctx-synthetic-previous-attempt", ThreadID: acked[0].ThreadID, CreatedAt: now}
	if err := a.Stores.Contexts.SaveSnapshot(ctx, previous); err != nil {
		t.Fatal(err)
	}
	rec = do(http.MethodGet, "/api/explain?snapshot_id="+previous.ID+"&action_id="+acked[0].ID, "", true)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "explanation_not_found") {
		t.Fatalf("错误组合应返回 404：%d %s", rec.Code, rec.Body.String())
	}
}

func TestSelfDashboardShowsCurrentEstimateAndRestReason(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	a, err := app.NewDemo(ctx, app.DemoOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	stored := self.DefaultState(now.Add(-5 * time.Minute))
	stored.SocialBattery = 0.10
	stored.Version = 1
	if err := a.Stores.Self.SaveState(ctx, stored, 0); err != nil {
		t.Fatal(err)
	}
	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "test-token", Operator: a.Operator, Now: func() time.Time { return now },
		Events: a.Stores.Events, Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts,
		Actions: a.Stores.Actions, Approvals: a.Stores.Operator,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/self", nil)
	req.Header.Set("X-Operator-Token", "test-token")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	var resp struct {
		State    self.State `json:"state"`
		Reason   string     `json:"proactive_rest_reason"`
		Guidance string     `json:"reply_guidance"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("读取七维状态失败：%d %v", rec.Code, err)
	}
	if resp.State.SocialBattery <= stored.SocialBattery || resp.State.Version != stored.Version ||
		!resp.State.UpdatedAt.Equal(stored.UpdatedAt) || resp.Reason == "" || resp.Guidance == "" {
		t.Fatalf("面板应使用当前估算并显示暂缓原因：%+v", resp)
	}
}

func TestUsageEndpointUnpricedAndNonPersistentGuards(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	// 仅累加进程内存计数而不装配持久化 UsageStore 时，估算不得误用进程内存计数。
	a.Metrics.AddLLMTokens("reply", 5000, 1000)

	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "secret", Operator: a.Operator, Events: a.Stores.Events,
		Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts, Actions: a.Stores.Actions,
		Attention: a.Stores.Attention, Approvals: a.Stores.Operator, Audit: a.Stores.Audit,
		Metrics: a.Metrics, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/usage", nil)
	req.Header.Set("X-Operator-Token", "secret")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Persistent      bool                `json:"persistent"`
		Recorded        obs.UsageSummary    `json:"recorded"`
		Estimate        obs.CostEstimate    `json:"estimate"`
		ProviderBilling obs.ProviderBilling `json:"provider_billing"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Persistent || payload.Recorded.Total.Calls != 0 || payload.Estimate.Status != "unpriced" ||
		payload.Estimate.TotalCost != 0 || payload.ProviderBilling.Connected || payload.ProviderBilling.Label != "未接入" {
		t.Fatalf("无持久化账本和报价时不得伪造用量或金额：%+v", payload)
	}
}

func TestOverviewScriptRendersMissingZeroPartialAndCacheRange(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC)
	cachedRate := 0.5
	billing := obs.PricingCatalog{
		Currency: "CNY",
		Prices: []obs.ModelPrice{{
			Model: "test-chat", InputPer1M: 2.0, CachedInputPer1M: &cachedRate, OutputPer1M: 8.0,
		}},
	}
	buildOverview := func(t *testing.T, records ...obs.LLMUsageRecord) (string, []byte) {
		t.Helper()
		a, err := app.NewDemo(ctx, app.DemoOptions{
			SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close(ctx) })
		for _, rec := range records {
			if _, err := a.Stores.Usage.RecordUsage(ctx, rec); err != nil {
				t.Fatal(err)
			}
		}
		srv, err := webv2.New(webv2.Deps{
			Addr: "127.0.0.1:0", Token: "secret", Operator: a.Operator, Events: a.Stores.Events,
			Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts, Actions: a.Stores.Actions,
			Attention: a.Stores.Attention, Approvals: a.Stores.Operator, Audit: a.Stores.Audit,
			Usage: a.Stores.Usage, Billing: billing, Metrics: a.Metrics, Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		get := func(path string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("X-Operator-Token", "secret")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s 返回 %d: %s", path, rec.Code, rec.Body.String())
			}
			return rec
		}
		return get("/").Body.String(), get("/api/overview").Body.Bytes()
	}

	pageHTML, missingJSON := buildOverview(t, obs.LLMUsageRecord{
		Model: "test-chat", Purpose: "reply", RequestID: "miss-1", OK: true,
	})
	_, zeroJSON := buildOverview(t, obs.LLMUsageRecord{
		Model: "test-chat", Purpose: "reply", RequestID: "zero-1",
		PromptTokens: obs.IntPtr(0), CachedPromptTokens: obs.IntPtr(0), CompletionTokens: obs.IntPtr(0), OK: true,
	})
	_, partialJSON := buildOverview(t,
		obs.LLMUsageRecord{
			Model: "test-chat", Purpose: "reply", RequestID: "part-1",
			PromptTokens: obs.IntPtr(100), CachedPromptTokens: obs.IntPtr(20), CompletionTokens: obs.IntPtr(10), OK: true,
		},
		obs.LLMUsageRecord{
			Model: "test-chat", Purpose: "reply", RequestID: "part-2", OK: true,
		},
	)
	_, cacheRangeJSON := buildOverview(t, obs.LLMUsageRecord{
		Model: "test-chat", Purpose: "reply", RequestID: "range-1",
		PromptTokens: obs.IntPtr(1_000_000), CompletionTokens: obs.IntPtr(0), OK: true,
	})
	_, cachedOnlyPosJSON := buildOverview(t, obs.LLMUsageRecord{
		Model: "test-chat", Purpose: "reply", RequestID: "cached-only-pos-1",
		CachedPromptTokens: obs.IntPtr(1_000_000), OK: true,
	})
	_, cachedOnlyZeroJSON := buildOverview(t, obs.LLMUsageRecord{
		Model: "test-chat", Purpose: "reply", RequestID: "cached-only-zero-1",
		CachedPromptTokens: obs.IntPtr(0), OK: true,
	})

	// 静态断言页面已包含关键展示分支
	for _, want := range []string{"formatTokenMetric", "暂无可估算用量", "缺缓存明细"} {
		if !strings.Contains(pageHTML, want) {
			t.Fatalf("概览页缺少 %q", want)
		}
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本机未安装 node，跳过首页脚本实机渲染断言")
	}
	scriptStart := strings.LastIndex(pageHTML, "<script>")
	scriptEnd := strings.LastIndex(pageHTML, "</script>")
	if scriptStart < 0 || scriptEnd <= scriptStart {
		t.Fatal("未找到概览页内联脚本")
	}
	inlineScript := pageHTML[scriptStart+len("<script>") : scriptEnd]

	runScript := func(t *testing.T, overviewJSON []byte) map[string]string {
		t.Helper()
		harness := `
const fs = require("fs");
const payload = JSON.parse(fs.readFileSync(0, "utf8"));
const elements = {};
function makeEl(id) {
  if (!elements[id]) {
    elements[id] = {
      id, textContent: "", innerHTML: "", className: "", hidden: false, disabled: false, value: "",
      dataset: {}, classList: { toggle() {}, contains() { return false; } },
      addEventListener() {}, setAttribute() {}, querySelector() { return null; }, querySelectorAll() { return []; }
    };
  }
  return elements[id];
}
global.window = global;
global.location = { search: "" };
global.document = {
  getElementById(id) { return makeEl(id); },
  addEventListener() {},
  createElement() { return makeEl("_tmp"); },
  querySelector() { return null; },
  querySelectorAll() { return []; }
};
global.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify(payload) });
` + inlineScript + `
setTimeout(() => {
  const out = {};
  for (const [k, v] of Object.entries(elements)) out[k] = v.textContent;
  process.stdout.write(JSON.stringify(out));
}, 30);
`
		scriptFile := filepath.Join(t.TempDir(), "overview_harness.js")
		if err := os.WriteFile(scriptFile, []byte(harness), 0o600); err != nil {
			t.Fatalf("写入 node 脚本失败：%v", err)
		}
		cmd := exec.Command(node, scriptFile)
		cmd.Stdin = bytes.NewReader(overviewJSON)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node 执行首页脚本失败：%v\n%s", err, out)
		}
		var rendered map[string]string
		if err := json.Unmarshal(out, &rendered); err != nil {
			t.Fatalf("解析首页渲染输出失败：%v\n%s", err, out)
		}
		return rendered
	}

	// 1. 全缺失用量：绝不能显示 0 或 CNY 0.0000
	rMissing := runScript(t, missingJSON)
	if rMissing["overview-input"] != "未知" || rMissing["overview-cached"] != "未知" ||
		rMissing["overview-output"] != "未知" || rMissing["overview-estimate"] != "暂无可估算用量" ||
		rMissing["overview-provider-billing"] != "未接入" {
		t.Fatalf("全缺失用量渲染错误：%+v", rMissing)
	}

	// 2. 供应商明确返回 0：应显示真实 0 与 CNY 0.0000
	rZero := runScript(t, zeroJSON)
	if rZero["overview-input"] != "0" || rZero["overview-cached"] != "0" ||
		rZero["overview-output"] != "0" || rZero["overview-estimate"] != "CNY 0.0000" {
		t.Fatalf("明确返回 0 渲染错误：%+v", rZero)
	}

	// 3. 部分已知：单项应标注「（部分）」
	rPartial := runScript(t, partialJSON)
	if !strings.Contains(rPartial["overview-input"], "（部分）") ||
		!strings.Contains(rPartial["overview-cached"], "（部分）") ||
		!strings.Contains(rPartial["overview-output"], "（部分）") ||
		!strings.Contains(rPartial["overview-estimate"], "（部分）") {
		t.Fatalf("部分已知用量渲染错误：%+v", rPartial)
	}

	// 4. 缺失缓存明细但有缓存折扣：应显示区间且标明缺缓存明细
	rRange := runScript(t, cacheRangeJSON)
	if rRange["overview-cached"] != "未知" ||
		rRange["overview-estimate"] != "CNY 0.5000 ~ 2.0000（缺缓存明细）" {
		t.Fatalf("缺失缓存明细区间渲染错误：%+v", rRange)
	}

	// 5. 仅返回正数缓存 Token（总输入/输出缺失）：应显示已知缓存费用为部分估算
	rCachedPos := runScript(t, cachedOnlyPosJSON)
	if rCachedPos["overview-input"] != "未知" || rCachedPos["overview-cached"] != "1,000,000" ||
		rCachedPos["overview-output"] != "未知" || rCachedPos["overview-estimate"] != "≥ CNY 0.5000（部分）" {
		t.Fatalf("仅返回正数缓存 Token 渲染错误：%+v", rCachedPos)
	}

	// 6. 仅返回缓存 0（总输入/输出缺失）：缓存显示 0，估算为部分估算 ≥ CNY 0.0000（部分），区别于全缺失与完整 0
	rCachedZero := runScript(t, cachedOnlyZeroJSON)
	if rCachedZero["overview-input"] != "未知" || rCachedZero["overview-cached"] != "0" ||
		rCachedZero["overview-output"] != "未知" || rCachedZero["overview-estimate"] != "≥ CNY 0.0000（部分）" {
		t.Fatalf("仅返回缓存 0 渲染错误：%+v", rCachedZero)
	}
}

func TestStatusUsageAndOverviewExposeRoutingTiers(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	backend := inmem.New()
	metrics := obs.NewMetrics(64)
	metrics.RecordRoutingTurn(obs.RoutingTurnOutcome{
		Tier: obs.TierFast, Latency: 120 * time.Millisecond,
		ToolsTriggered: true, ToolCalls: 1, ToolEffective: 1,
	})
	metrics.RecordRoutingTurn(obs.RoutingTurnOutcome{
		Tier: obs.TierStrong, Latency: 950 * time.Millisecond,
		ToolsTriggered: true, ToolCalls: 2, ToolEffective: 1, NoProgressTrip: true, Degraded: true,
	})
	recorder := &obs.UsageRecorder{Store: backend.Usage, Metrics: metrics, Now: func() time.Time { return now }}
	if _, err := recorder.Record(ctx, obs.LLMUsageRecord{
		TraceID: "t-fast", Model: "fast-model", Purpose: "reply_fast", RequestID: "r-fast-1",
		PromptTokens: obs.IntPtr(1000), CachedPromptTokens: obs.IntPtr(750), CompletionTokens: obs.IntPtr(100),
		OK: true, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := recorder.Record(ctx, obs.LLMUsageRecord{
		TraceID: "t-strong", Model: "strong-model", Purpose: "reply_strong", RequestID: "r-strong-1",
		PromptTokens: obs.IntPtr(2000), CachedPromptTokens: nil, CompletionTokens: obs.IntPtr(300),
		OK: true, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	dispatcher, err := action.NewDispatcher(backend.Actions, dryrun.New(), policy.DefaultActionPolicy(), nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := operator.New(operator.Deps{
		SelfID: "fish", Store: backend.Operator, Self: backend.Self, Actions: backend.Actions,
		Dispatcher: dispatcher, Contexts: backend.Contexts, Metrics: metrics,
	})
	if err != nil {
		t.Fatal(err)
	}
	cachedRate := 0.5
	server, err := webv2.New(webv2.Deps{
		BillingStatus: func() self.Billing {
			return self.Billing{Status: "insufficient", Balance: "0", Currency: "CNY", HTTP402: true, CheckedAt: now}
		},
		Token: "fixture-token", Operator: svc, Events: backend.EventLog,
		Scenes: backend.Scenes, Contexts: backend.Contexts, Actions: backend.Actions,
		Approvals: backend.Operator, Usage: backend.Usage, Metrics: metrics, Now: func() time.Time { return now },
		Billing: obs.PricingCatalog{
			Currency: "CNY",
			Prices:   []obs.ModelPrice{{Model: "fast-model", InputPer1M: 2.0, CachedInputPer1M: &cachedRate, OutputPer1M: 8.0}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, endpoint := range []string{"/api/status", "/api/usage"} {
		req := httptest.NewRequest(http.MethodGet, endpoint, nil)
		req.Header.Set("Authorization", "Bearer fixture-token")
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 返回状态码 %d：%s", endpoint, rec.Code, rec.Body.String())
		}
		var body struct {
			RoutingTiers map[string]obs.RoutingTierStats `json:"routing_tiers"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("解析 %s 响应失败：%v", endpoint, err)
		}
		if endpoint == "/api/status" && (!strings.Contains(rec.Body.String(), `"billing":`) || !strings.Contains(rec.Body.String(), `"http_402":true`) || !strings.Contains(rec.Body.String(), `"balance":"0"`)) {
			t.Error("缺少计费状态")
		}
		fast := body.RoutingTiers[obs.TierFast]
		strong := body.RoutingTiers[obs.TierStrong]
		if fast.Turns != 1 || fast.PromptCacheHitRate == nil || *fast.PromptCacheHitRate != 0.75 || fast.AvgTurnTokenCost == nil {
			t.Fatalf("%s fast routing_tiers 异常：%+v", endpoint, fast)
		}
		if strong.Turns != 1 || strong.NoProgressTrips != 1 || strong.DegradedCount != 1 || strong.PromptCacheHitRate != nil || strong.AvgTurnTokenCost != nil {
			t.Fatalf("%s strong routing_tiers 异常：%+v", endpoint, strong)
		}
	}

	// 页面内容断言：概览页包含双档路由与缓存命中率展示节点
	pageReq := httptest.NewRequest(http.MethodGet, "/", nil)
	pageReq.Header.Set("Authorization", "Bearer fixture-token")
	pageRec := httptest.NewRecorder()
	server.Handler().ServeHTTP(pageRec, pageReq)
	htmlBody := pageRec.Body.String()
	if pageRec.Code != http.StatusOK {
		t.Fatalf("概览页返回状态码 %d", pageRec.Code)
	}
	for _, needle := range []string{"routing-tiers-summary", "双档路由与缓存命中率", "routing-tier-fast", "routing-tier-strong", "routing_tiers", "API 余额", "billing-status", "s.billing"} {
		if !strings.Contains(htmlBody, needle) {
			t.Fatalf("概览页缺少双档路由观测标记 %q", needle)
		}
	}
}
