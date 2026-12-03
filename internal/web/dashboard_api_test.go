package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/app"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/viewer"
	oldevent "RaiseMyFish/internal/event"
	"RaiseMyFish/internal/knowledge"
	webv2 "RaiseMyFish/internal/web"
)

func seedTempKnowledgeDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"lore.md":    "---\nschema: fish-knowledge/v1\nentries:\n  - id: \"lore-origin\"\n    title: \"大肥鱼设定\"\n    channel: [\"live\", \"comment\", \"dm\", \"qq_private\", \"qq_group\"]\n    keywords: [\"肥鱼\"]\n    tags: [\"设定\"]\n    priority: 80\n    visibility: \"public\"\n    source: \"manual:lore\"\n    summary: \"住在直播间里爱接梗的鱼。\"\n    usage: \"\"\n---\n",
		"memes.md":   "---\nschema: fish-knowledge/v1\nentries:\n  - id: \"meme-koi\"\n    title: \"锦鲤\"\n    channel: [\"live\", \"comment\", \"dm\", \"qq_private\", \"qq_group\"]\n    keywords: [\"欧皇\", \"好运\"]\n    tags: [\"抽奖\"]\n    priority: 50\n    visibility: \"public\"\n    source: \"manual:memes\"\n    summary: \"\"\n    usage: \"抽卡前求好运直接发一句。\"\n---\n",
		"viewers.md": "---\nschema: fish-knowledge/v1\nentries: []\n---\n",
		"games.md":   "---\nschema: fish-knowledge/v1\nentries: []\n---\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("写入临时知识文件 %s 失败：%v", name, err)
		}
	}
	return dir
}

type fakeAccountLister struct {
	accounts []webv2.Account
}

func (f fakeAccountLister) ListAccounts(_ context.Context, _ int) ([]webv2.Account, error) {
	return f.accounts, nil
}

func TestDashboardMemoryViewerKnowledgeAccountsAndInjections(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)
	sender := dryrun.New()
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Sender: sender, Script: func(req reasoner.Request) (reasoner.Response, error) {
			return reasoner.Response{Text: "收到啦。", Model: "test-chat"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	// 准备记忆、证据与观众档案（含公开与私密，验证查询层隔离）。
	_, err = a.Stores.Memory.Upsert(ctx, memory.Item{
		ID: "mem-pub-1", Kind: memory.KindPreference, Scope: event.ScopeRoom,
		OwnerID: "u100", ThreadID: "live:100", Content: "观众甲喜欢橘猫",
		Authority: memory.AuthorityFact, Status: memory.StatusActive,
		SourceEventIDs: []string{"ev-1"}, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Stores.Memory.SaveEvidence(ctx, []memory.Evidence{{
		ID: "evd-1", MemoryID: "mem-pub-1", EventID: "ev-1", Quote: "我最喜欢橘猫了", Method: "rule_extract", CreatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	_, err = a.Stores.Memory.Upsert(ctx, memory.Item{
		ID: "mem-priv-1", Kind: memory.KindPreference, Scope: event.ScopeUserPrivate,
		OwnerID: "u100", ThreadID: "dm:u100", Content: "私密秘密：偷偷想买猫爬架",
		Authority: memory.AuthorityFact, Status: memory.StatusActive, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Stores.Memory.Upsert(ctx, memory.Item{
		ID: "mem-bound-1", Kind: memory.KindBoundary, Scope: event.ScopeRoom,
		OwnerID: "u100", ThreadID: "live:100", Content: "不要开身高玩笑",
		Authority: memory.AuthoritySelfLedger, Status: memory.StatusActive, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Stores.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID: "u100", Scope: event.ScopeRoom, ThreadID: "live:100",
		DisplayName: "橘猫控", Summary: "喜欢橘猫的老观众", StableFacts: []string{"喜欢橘猫"}, RecentTopics: []string{"猫"}, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Stores.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID: "u100", Scope: event.ScopeUserPrivate, ThreadID: "dm:u100",
		DisplayName: "橘猫控私信", Summary: "私信档案", StableFacts: []string{"私密话题"}, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// 准备临时知识目录。
	kDir := seedTempKnowledgeDir(t)
	kReader, err := knowledge.NewFileReader(ctx, kDir)
	if err != nil {
		t.Fatal(err)
	}

	checkedAt := now.Add(-10 * time.Second)
	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "secret", DryRun: true, Operator: a.Operator,
		Events: a.Stores.Events, Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts,
		Actions: a.Stores.Actions, Attention: a.Stores.Attention,
		Self: a.Stores.Self, Memory: a.Stores.Memory, Viewer: a.Stores.Viewer,
		Knowledge: kReader, KnowledgeLive: true,
		Approvals: a.Stores.Operator, Audit: a.Stores.Audit, Usage: a.Stores.Usage,
		Metrics: a.Metrics, Now: func() time.Time { return now }, StartedAt: now,
		Accounts: fakeAccountLister{accounts: []webv2.Account{{
			ID: "live", Platform: "bilibili", DisplayName: "B站直播",
			Status: "active", ChannelStatus: "active", LoginStatus: "authenticated",
			CredentialSource: "环境变量 FISH_BILI_COOKIE（已配置）",
			RoomID:           "1992099976", LastCheckedAt: &checkedAt, Reconnects: 0,
		}}},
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

	// 1. 未鉴权访问新增端点均应返回 401。
	for _, ep := range []string{"/api/memory", "/api/viewers", "/api/knowledge", "/api/operator/injections", "/api/operator/injections/history?thread_id=live:100", "/api/snapshots"} {
		if rec := do(http.MethodGet, ep, "", false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("未鉴权访问 %s 应返回 401，实际 %d", ep, rec.Code)
		}
	}

	// 2. 长期记忆列表：默认后台查询层强制隔离 user_private。
	rec := do(http.MethodGet, "/api/memory?q=猫", "", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "mem-pub-1") || strings.Contains(rec.Body.String(), "mem-priv-1") {
		t.Fatalf("默认记忆列表不得泄露 user_private：%d %s", rec.Code, rec.Body.String())
	}
	// 显式要求 user_private 但未开启 include_private 时应返回空并给隔离说明。
	rec = do(http.MethodGet, "/api/memory?scope=user_private", "", true)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "mem-priv-1") || !strings.Contains(rec.Body.String(), "isolation_note") {
		t.Fatalf("未显式开启私密开关不应返回私密记忆：%d %s", rec.Code, rec.Body.String())
	}
	// 详情接口也执行隔离校验。
	if rec := do(http.MethodGet, "/api/memory/mem-priv-1", "", true); rec.Code != http.StatusForbidden {
		t.Fatalf("未开启 include_private 读取私密记忆详情应返回 403，实际 %d", rec.Code)
	}
	// 开启 include_private 后可见。
	if rec := do(http.MethodGet, "/api/memory/mem-priv-1?include_private=true", "", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "猫爬架") {
		t.Fatalf("开启 include_private 后应可读取私密记忆详情：%d %s", rec.Code, rec.Body.String())
	}
	// 查看公开记忆详情应含证据。
	if rec := do(http.MethodGet, "/api/memory/mem-pub-1", "", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "我最喜欢橘猫了") {
		t.Fatalf("记忆详情应包含提炼证据：%d %s", rec.Code, rec.Body.String())
	}

	// 3. 归档必须显式 confirmed=true；归档后从正常召回退出并写审计。
	if rec := do(http.MethodPost, "/api/memory/mem-pub-1/archive", `{"confirmed":false,"reason":"test"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("未确认归档应返回 400，实际 %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/memory/mem-pub-1/archive", `{"confirmed":true,"reason":"信息已过期"}`, true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"archived":true`) {
		t.Fatalf("归档公开记忆失败：%d %s", rec.Code, rec.Body.String())
	}
	// 验证归档后已从正常记忆召回退出。
	hits, err := a.Stores.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:100", ActorID: "u100"},
		OwnerID:  "u100", ThreadID: "live:100", Text: "橘猫", Limit: 5, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("已归档记忆应退出正常召回，实际仍命中：%+v", hits)
	}
	// 受保护类别（boundary）按核心规则不直接归档，如实返回 protected=true。
	if rec := do(http.MethodPost, "/api/memory/mem-bound-1/archive", `{"confirmed":true,"reason":"test"}`, true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"protected":true`) {
		t.Fatalf("受保护类别归档反馈异常：%d %s", rec.Code, rec.Body.String())
	}
	// 审计日志应记录 memory_archive。
	if rec := do(http.MethodGet, "/api/logs?action=memory_archive", "", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "mem-pub-1") {
		t.Fatalf("审计日志缺少 memory_archive：%d %s", rec.Code, rec.Body.String())
	}

	// 4. 观众档案列表同样在查询层隔离 user_private。
	if rec := do(http.MethodGet, "/api/viewers", "", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "橘猫控") || strings.Contains(rec.Body.String(), "橘猫控私信") {
		t.Fatalf("观众档案列表公私隔离失败：%d %s", rec.Code, rec.Body.String())
	}

	// 5. 梗库列表、搜索、校验、新增、编辑与热重载召回验收。
	if rec := do(http.MethodGet, "/api/knowledge?q=欧皇", "", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "meme-koi") {
		t.Fatalf("梗库按别名搜索失败：%d %s", rec.Code, rec.Body.String())
	}
	// 校验非法条目（memes.md 缺少 usage）应被拒绝且不改磁盘。
	if rec := do(http.MethodPost, "/api/knowledge", `{"id":"meme-bad","file":"memes.md","title":"缺接法","channels":["live"],"visibility":"public","source":"operator:web"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法梗库条目应返回 400，实际 %d %s", rec.Code, rec.Body.String())
	}
	// 新增合法条目并验证立即热重载生效且可被 Recall 命中。
	rec = do(http.MethodPost, "/api/knowledge", `{"id":"meme-fish-meal","file":"memes.md","title":"奖励吃大餐","keywords":["加鸡腿","大餐"],"tags":["直播","鼓励"],"channels":["live","dm"],"priority":75,"visibility":"public","source":"operator:web","usage":"干得好时夸一句奖励吃大餐。"}`, true)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"effect_status":"effective_now"`) {
		t.Fatalf("新增梗库条目失败：%d %s", rec.Code, rec.Body.String())
	}
	recalled, err := kReader.Recall(ctx, knowledge.Query{
		Scope: knowledge.Scope{Channel: oldevent.ChLive, Session: "live:100", Private: false},
		Text:  "干得漂亮加鸡腿",
	})
	if err != nil || len(recalled.Items) == 0 || recalled.Items[0].ID != "meme-fish-meal" {
		t.Fatalf("新增梗热重载后应立即进入召回：%+v err=%v", recalled, err)
	}
	// 编辑条目并验证更新落盘与召回文案同步更新。
	rec = do(http.MethodPut, "/api/knowledge/meme-fish-meal", `{"file":"memes.md","title":"奖励吃海鲜大餐","keywords":["海鲜大餐"],"tags":["直播"],"channels":["live"],"priority":80,"visibility":"public","source":"operator:web","usage":"夸奖升级为海鲜大餐。"}`, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "奖励吃海鲜大餐") {
		t.Fatalf("编辑梗库条目失败：%d %s", rec.Code, rec.Body.String())
	}

	// 6. 账号与通道：分开展示通道状态与账号登录状态，绝不含凭据原文。
	rec = do(http.MethodGet, "/api/accounts", "", true)
	if rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"channel_status":"active"`) ||
		!strings.Contains(rec.Body.String(), `"login_status":"authenticated"`) ||
		!strings.Contains(rec.Body.String(), `"qr_login":false`) {
		t.Fatalf("账号接口缺少分离状态或能力标注：%d %s", rec.Code, rec.Body.String())
	}

	// 7. 临时注入 CRUD 与校验。
	if rec := do(http.MethodPost, "/api/operator/injections", `{"thread_id":"*","kind":"tone","content":"全房间生效","duration_minutes":30}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("通配符 thread_id 应被拒绝：%d %s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodPost, "/api/operator/injections", `{"thread_id":"live:100","kind":"tone","content":"今天说话更欢快一点","duration_minutes":45}`, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("创建临时注入失败：%d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Injection struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"injection"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Injection.ID == "" || created.Injection.Status != "active" {
		t.Fatalf("解析创建临时注入响应失败：%v %s", err, rec.Body.String())
	}
	now = now.Add(time.Minute)
	if rec := do(http.MethodPut, "/api/operator/injections/"+created.Injection.ID, `{"content":"今天说话稍微温柔一点","duration_minutes":60}`, true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "温柔一点") {
		t.Fatalf("修改临时注入失败：%d %s", rec.Code, rec.Body.String())
	}
	now = now.Add(time.Minute)
	if rec := do(http.MethodPost, "/api/operator/injections/"+created.Injection.ID+"/revoke", `{"reason":"结束活动"}`, true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"revoked"`) {
		t.Fatalf("撤回临时注入失败：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/operator/injections/history?thread_id=live:100", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "欢快一点") || !strings.Contains(rec.Body.String(), "温柔一点") {
		t.Fatalf("缺少编辑前和撤回前的历史版本：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/operator/injections/history?thread_id=live:200", "", true); rec.Code != http.StatusOK ||
		strings.Contains(rec.Body.String(), "欢快一点") {
		t.Fatalf("历史查询跨场景：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/operator/injections/history", "", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("历史查询须指定场景：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/operator", "", true); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "查看所选场景的注入历史") {
		t.Fatalf("主人控制页缺少注入历史按钮：%d", rec.Code)
	}
}

func TestDashboardHistoricalApprovalAndActionReceiptClassification(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 4, 0, 0, 0, time.UTC)
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	// 写入一条历史待审（早于服务启动 2 小时）和一条当前待审。
	oldAct, _, err := a.Stores.Actions.Propose(ctx, action.Proposal{
		ID: "act-old", IdempotencyKey: "key-old", ThreadID: "dm:old", Channel: event.ChannelDM,
		ActorID: "fish", Text: "旧会话遗留草稿", Mode: action.ModeFast,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Stores.Actions.Authorize(ctx, oldAct.ID, action.Decision{RequiresApproval: true, Code: "dm_manual", Reason: "私信需审批"}); err != nil {
		t.Fatal(err)
	}
	// 将服务启动时间设为比 oldAct 晚 1 分钟，使 oldAct 稳定归类为历史待审。
	startedAt := time.Now().UTC().Add(time.Minute)
	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "secret", DryRun: true, Operator: a.Operator,
		Events: a.Stores.Events, Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts,
		Actions: a.Stores.Actions, Attention: a.Stores.Attention,
		Approvals: a.Stores.Operator, Audit: a.Stores.Audit, Metrics: a.Metrics,
		Now: func() time.Time { return startedAt.Add(time.Minute) }, StartedAt: startedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/approvals", nil)
	req.Header.Set("X-Operator-Token", "secret")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/approvals 失败：%d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Current    []map[string]any `json:"current"`
		Historical []map[string]any `json:"historical"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Current) != 0 || len(payload.Historical) != 1 {
		t.Fatalf("应准确区分当前待审与历史待审：current=%d historical=%d", len(payload.Current), len(payload.Historical))
	}
}

type fakeRuntimeCtrl struct {
	running   bool
	canStart  bool
	shutdowns int
}

func (f *fakeRuntimeCtrl) StartWatch(_ context.Context, _, _ string) (any, error) {
	if !f.canStart {
		return map[string]any{"running": false, "can_start": false, "state": "disabled"}, os.ErrInvalid
	}
	f.running = true
	return map[string]any{"running": true, "can_start": true, "state": "running"}, nil
}

func (f *fakeRuntimeCtrl) StopWatch(_ context.Context, _, _ string) (any, error) {
	f.running = false
	return map[string]any{"running": false, "can_start": f.canStart, "state": "stopped"}, nil
}

func (f *fakeRuntimeCtrl) RequestShutdown(_ context.Context, _, _ string) error {
	f.shutdowns++
	return nil
}

func TestDashboardWatchControlAndGracefulShutdown(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 2, 10, 0, 0, time.UTC)
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	ctrl := &fakeRuntimeCtrl{canStart: true}
	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "secret", DryRun: true, Operator: a.Operator,
		Events: a.Stores.Events, Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts,
		Actions: a.Stores.Actions, Attention: a.Stores.Attention,
		Approvals: a.Stores.Operator, Audit: a.Stores.Audit, Metrics: a.Metrics,
		Now: func() time.Time { return now },
		WatchStatus: func() any {
			return map[string]any{"enabled": true, "can_start": ctrl.canStart, "running": ctrl.running, "state": "stopped"}
		},
		WatchControl: ctrl,
		Shutdown:     ctrl,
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

	// 页面断言：概览与主人控制页包含看直播开关和一键关闭 fishd 入口。
	for _, path := range []string{"/", "/operator"} {
		rec := do(http.MethodGet, path, "", true)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "启动看直播") || !strings.Contains(rec.Body.String(), "关闭 fishd") {
			t.Fatalf("%s 缺少看直播控制或关闭 fishd 入口：%d", path, rec.Code)
		}
	}

	// 未鉴权必须拒绝。
	for _, ep := range []string{"/api/operator/watch/start", "/api/operator/watch/stop", "/api/operator/shutdown"} {
		if rec := do(http.MethodPost, ep, `{"confirmed":true}`, false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("未鉴权调用 %s 应返回 401，实际 %d", ep, rec.Code)
		}
	}

	// 启动与停止看直播。
	if rec := do(http.MethodPost, "/api/operator/watch/start", `{"reason":"test"}`, true); rec.Code != http.StatusOK || !ctrl.running {
		t.Fatalf("启动看直播失败：%d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/operator/watch/stop", `{"reason":"test"}`, true); rec.Code != http.StatusOK || ctrl.running {
		t.Fatalf("停止看直播失败：%d %s", rec.Code, rec.Body.String())
	}
	ctrl.canStart = false
	if rec := do(http.MethodPost, "/api/operator/watch/start", `{}`, true); rec.Code != http.StatusConflict {
		t.Fatalf("看播未装配时启动应返回 409，实际 %d", rec.Code)
	}

	// 关闭 fishd 必须显式 confirmed=true。
	if rec := do(http.MethodPost, "/api/operator/shutdown", `{"confirmed":false}`, true); rec.Code != http.StatusBadRequest || ctrl.shutdowns != 0 {
		t.Fatalf("未确认关闭应返回 400：%d shutdowns=%d", rec.Code, ctrl.shutdowns)
	}
	if rec := do(http.MethodPost, "/api/operator/shutdown", `{"confirmed":true,"reason":"done"}`, true); rec.Code != http.StatusOK || ctrl.shutdowns != 1 {
		t.Fatalf("确认关闭 fishd 失败：%d shutdowns=%d %s", rec.Code, ctrl.shutdowns, rec.Body.String())
	}
}

func TestTokenBrowserLoginNavigationLogoutAndAPIGuards(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 2, 25, 0, 0, time.UTC)
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	const secret = "op-secret-token-987"
	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: secret, DryRun: true, Operator: a.Operator,
		Events: a.Stores.Events, Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts,
		Actions: a.Stores.Actions, Attention: a.Stores.Attention,
		Approvals: a.Stores.Operator, Audit: a.Stores.Audit, Metrics: a.Metrics,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. 全新浏览器导航直接访问 / 或 /operator，应 303 重定向至 /login（并保留安全 next 路径）。
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/", "/login"},
		{"/operator", "/login?next=%2Foperator"},
		{"/operator?thread_id=live%3A100", "/login?next=%2Foperator%3Fthread_id%3Dlive%253A100"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != tc.want {
			t.Fatalf("浏览器访问 %s 期望 303->%s，实际 %d->%s", tc.path, tc.want, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 2. 登录页可正常打开且不含运行数据；恶意外部 next 不会造成开放重定向。
	loginReq := httptest.NewRequest(http.MethodGet, "/login?next=//evil.example/steal", nil)
	loginReq.Header.Set("Accept", "text/html")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK || !strings.Contains(loginRec.Body.String(), "login-form") || strings.Contains(loginRec.Body.String(), "evil.example") {
		t.Fatalf("登录页渲染或防开放重定向异常：%d", loginRec.Code)
	}

	// 3. 未授权访问数据 API、诊断 /metrics 和写 API（即便带 Accept: text/html）均严格返回 401。
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/overview"},
		{http.MethodGet, "/api/status"},
		{http.MethodGet, "/metrics"},
		{http.MethodPost, "/api/operator/pause"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Set("Accept", "text/html,application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("未授权访问 %s %s 应返回 401，实际 %d", tc.method, tc.path, rec.Code)
		}
	}

	// 4. 错误 Token 登录返回 401 且不下发会话 Cookie。
	badReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"token":"wrong-token","next":"/operator"}`))
	badReq.Host = "127.0.0.1:18096"
	badReq.Header.Set("Origin", "http://127.0.0.1:18096")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized || len(badRec.Result().Cookies()) != 0 {
		t.Fatalf("错误 Token 不应下发 Cookie：%d cookies=%v", badRec.Code, badRec.Result().Cookies())
	}

	// 5. 正确 Token 登录下发 HttpOnly + SameSite=Strict Cookie，且 Cookie 值不暴露原始 Token。
	okReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"token":"`+secret+`","next":"/operator"}`))
	okReq.Host = "127.0.0.1:18096"
	okReq.Header.Set("Origin", "http://127.0.0.1:18096")
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), `"/operator"`) {
		t.Fatalf("正确 Token 登录失败：%d %s", okRec.Code, okRec.Body.String())
	}
	cookies := okRec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || strings.Contains(cookies[0].Value, secret) {
		t.Fatalf("会话 Cookie 属性不安全或暴露原文：%+v", cookies)
	}
	sessionCookie := cookies[0]

	// 6. 携带会话 Cookie 可跨页导航、读数据/诊断并同源执行写操作，且页面显示「退出登录」。
	for _, path := range []string{"/", "/operator", "/scenes", "/api/overview", "/metrics"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html,application/json")
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("登录后访问 %s 失败：%d", path, rec.Code)
		}
		if path == "/" && !strings.Contains(rec.Body.String(), "退出登录") {
			t.Fatalf("Token 模式首页应包含退出登录入口")
		}
	}
	writeOK := httptest.NewRequest(http.MethodPost, "/api/operator/pause", strings.NewReader(`{"reason":"cookie_test"}`))
	writeOK.Host = "127.0.0.1:18096"
	writeOK.Header.Set("Origin", "http://127.0.0.1:18096")
	writeOK.AddCookie(sessionCookie)
	writeOKRec := httptest.NewRecorder()
	h.ServeHTTP(writeOKRec, writeOK)
	if writeOKRec.Code != http.StatusOK {
		t.Fatalf("登录后同源写操作失败：%d %s", writeOKRec.Code, writeOKRec.Body.String())
	}

	// 7. 携带合法 Cookie 的跨站写请求必须被 CSRF 拦截（401）。
	csrfReq := httptest.NewRequest(http.MethodPost, "/api/operator/resume", strings.NewReader(`{}`))
	csrfReq.Host = "127.0.0.1:18096"
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfReq.AddCookie(sessionCookie)
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusUnauthorized {
		t.Fatalf("跨站 Cookie 写请求应被拦截：%d", csrfRec.Code)
	}

	// 8. 退出登录清除 Cookie；清除后再次访问页面重定向 /login，访问 API 返回 401。
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	logoutReq.Host = "127.0.0.1:18096"
	logoutReq.Header.Set("Origin", "http://127.0.0.1:18096")
	logoutReq.AddCookie(sessionCookie)
	logoutRec := httptest.NewRecorder()
	h.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("退出登录失败：%d", logoutRec.Code)
	}
	cleared := logoutRec.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Fatalf("退出登录应清除会话 Cookie：%+v", cleared)
	}
	afterReq := httptest.NewRequest(http.MethodGet, "/operator", nil)
	afterReq.Header.Set("Accept", "text/html")
	afterRec := httptest.NewRecorder()
	h.ServeHTTP(afterRec, afterReq)
	if afterRec.Code != http.StatusSeeOther || afterRec.Header().Get("Location") != "/login?next=%2Foperator" {
		t.Fatalf("退出登录后访问 /operator 应回到登录页：%d %s", afterRec.Code, afterRec.Header().Get("Location"))
	}
}
