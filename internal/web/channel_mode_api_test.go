package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/app"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	webv2 "RaiseMyFish/internal/web"
)

type stubChannelControl struct {
	mu       sync.Mutex
	accounts map[event.Channel]webv2.Account
	order    []event.Channel
	locked   map[event.Channel]string
	now      func() time.Time
}

func (s *stubChannelControl) ListAccounts(_ context.Context, _ int) ([]webv2.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]webv2.Account, 0, len(s.order))
	for _, ch := range s.order {
		out = append(out, s.accounts[ch])
	}
	return out, nil
}

func (s *stubChannelControl) SetChannelMode(_ context.Context, ch event.Channel, mode channel.RunMode, actor, _ string) (webv2.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if reason, ok := s.locked[ch]; ok {
		return webv2.Account{}, fmt.Errorf("%w：%s", channel.ErrModeLocked, reason)
	}
	acc, ok := s.accounts[ch]
	if !ok {
		return webv2.Account{}, channel.ErrInvalidChannel
	}
	now := s.now().UTC()
	prev := channel.RunMode(acc.RunMode)
	acc.RunMode = string(mode)
	acc.ModeUpdatedAt = &now
	acc.ModeUpdatedBy = actor
	if mode == channel.ModeOff {
		acc.ChannelStatus = "stopped"
		acc.Status = "stopped"
	} else {
		acc.ChannelStatus = "active"
		acc.Status = "active"
	}
	if mode == channel.ModeAutoReply && prev != channel.ModeAutoReply {
		t := now
		acc.AutoReplySince = &t
	}
	s.accounts[ch] = acc
	return acc, nil
}

func TestAccountsChannelModeAPIAndPageAssertions(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 13, 0, 0, 0, time.UTC)
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Sender: dryrun.New(), Script: func(reasoner.Request) (reasoner.Response, error) {
			return reasoner.Response{Text: "收到"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	ctrl := &stubChannelControl{
		order: []event.Channel{event.ChannelLive, event.ChannelDM, event.ChannelComment, event.ChannelQQ},
		accounts: map[event.Channel]webv2.Account{
			event.ChannelQQ: {ID: "qq", Channel: "qq", Configured: true, CanControl: true, RunMode: "auto_reply"},
			event.ChannelLive: {
				ID: "live", Channel: "live", Platform: "bilibili", DisplayName: "B站直播",
				Configured: true, CanControl: true, RunMode: "auto_reply",
				Status: "active", ChannelStatus: "active", LoginStatus: "authenticated",
				CredentialSource: "凭据文件 FISH_BILI_COOKIE_FILE（已配置）", RoomID: "100001",
			},
			event.ChannelDM: {
				ID: "dm", Channel: "dm", Platform: "bilibili", DisplayName: "B站私信",
				Configured: false, CanControl: false, RunMode: "off",
				UnconfiguredReason: "房间专用入口禁止启用私信通道（live_direct_only=true 且 channels.dm.enabled=false）",
				ModeLockedReason:   "房间专用入口禁止启用私信通道（live_direct_only=true 且 channels.dm.enabled=false）",
				Status:             "unconfigured", ChannelStatus: "unconfigured", LoginStatus: "configured_unverified",
			},
			event.ChannelComment: {
				ID: "comment", Channel: "comment", Platform: "bilibili", DisplayName: "B站评论",
				Configured: false, CanControl: false, RunMode: "off",
				UnconfiguredReason: "配置未启用评论通道（channels.comment.enabled=false）",
				ModeLockedReason:   "配置未启用评论通道（channels.comment.enabled=false）",
				Status:             "unconfigured", ChannelStatus: "unconfigured", LoginStatus: "missing",
			},
		},
		locked: map[event.Channel]string{
			event.ChannelDM:      "房间专用入口禁止启用私信通道（live_direct_only=true 且 channels.dm.enabled=false）",
			event.ChannelComment: "配置未启用评论通道（channels.comment.enabled=false）",
		},
		now: func() time.Time { return now },
	}

	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "secret-token", DryRun: true, Operator: a.Operator,
		Events: a.Stores.Events, Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts,
		Actions: a.Stores.Actions, Attention: a.Stores.Attention, Self: a.Stores.Self,
		Memory: a.Stores.Memory, Viewer: a.Stores.Viewer, Approvals: a.Stores.Operator,
		Audit: a.Stores.Audit, Usage: a.Stores.Usage, Metrics: a.Metrics,
		Accounts: ctrl, ChannelControl: ctrl, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(method, path, body string, withToken bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54321"
		if withToken {
			req.Header.Set("X-Operator-Token", "secret-token")
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. 未鉴权写请求必须被 401 拦截。
	if rec := doReq(http.MethodPost, "/api/accounts/live/mode", `{"mode":"off"}`, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未授权切换通道模式应返回 401，实际 %d", rec.Code)
	}

	// 2. 页面断言：/accounts HTML 与嵌入脚本必须包含三态开关、未配置说明与接口路径。
	pageRec := doReq(http.MethodGet, "/accounts", "", true)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /accounts 失败：%d", pageRec.Code)
	}
	html := pageRec.Body.String()
	for _, needle := range []string{
		"账号与通道",
		"独立运行开关", "QQ 通道", `ch === "qq"`,
		"关闭",
		"仅采集",
		"自动回复",
		"/api/accounts/",
		"全局回复已暂停",
		"不可切换原因",
	} {
		if !strings.Contains(html, needle) {
			t.Fatalf("/accounts 页面缺少关键内容 %q", needle)
		}
	}

	// 3. GET /api/accounts 返回四通道及全局暂停状态。
	getRec := doReq(http.MethodGet, "/api/accounts", "", true)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/accounts 失败：%d %s", getRec.Code, getRec.Body.String())
	}
	var listResp struct {
		Accounts              []webv2.Account `json:"accounts"`
		GlobalPaused          bool            `json:"global_paused"`
		ChannelControlEnabled bool            `json:"channel_control_enabled"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if !listResp.ChannelControlEnabled || listResp.GlobalPaused || len(listResp.Accounts) != 4 || listResp.Accounts[3].ID != "qq" {
		t.Fatalf("GET /api/accounts 返回异常：%+v", listResp)
	}

	if rec := doReq(http.MethodPost, "/api/accounts/qq/mode", `{"mode":"collect_only"}`, true); rec.Code != 200 || !strings.Contains(rec.Body.String(), "collect_only") {
		t.Fatal(rec.Body.String())
	}
	// 4. 正常切换已配置通道 live：auto_reply -> collect_only -> off -> auto_reply。
	for _, target := range []string{"collect_only", "off", "auto_reply"} {
		now = now.Add(time.Minute)
		rec := doReq(http.MethodPost, "/api/accounts/live/mode", `{"mode":"`+target+`","reason":"单测切换"}`, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("切换 live 到 %s 应成功，实际 %d %s", target, rec.Code, rec.Body.String())
		}
		var resp struct {
			Account webv2.Account `json:"account"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Account.RunMode != target {
			t.Fatalf("期望返回 run_mode=%s，实际 %s", target, resp.Account.RunMode)
		}
	}

	// 5. 房间专用入口锁定私信：POST /api/accounts/dm/mode 返回 403 且包含原因。
	dmRec := doReq(http.MethodPost, "/api/accounts/dm/mode", `{"mode":"auto_reply"}`, true)
	if dmRec.Code != http.StatusForbidden || !strings.Contains(dmRec.Body.String(), "房间专用入口") {
		t.Fatalf("房间专用入口启用私信应返回 403 与锁定原因，实际 %d %s", dmRec.Code, dmRec.Body.String())
	}

	// 6. 未配置评论通道：POST /api/accounts/comment/mode 返回 403。
	cmRec := doReq(http.MethodPost, "/api/accounts/comment/mode", `{"mode":"collect_only"}`, true)
	if cmRec.Code != http.StatusForbidden || !strings.Contains(cmRec.Body.String(), "channels.comment.enabled=false") {
		t.Fatalf("未配置评论通道应返回 403，实际 %d %s", cmRec.Code, cmRec.Body.String())
	}

	// 7. 非法通道名与非法模式返回 400。
	if rec := doReq(http.MethodPost, "/api/accounts/unknown/mode", `{"mode":"off"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("不支持的通道应返回 400，实际 %d", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/api/accounts/live/mode", `{"mode":"turbo"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法模式应返回 400，实际 %d", rec.Code)
	}

	// 8. 全局暂停后 GET /api/accounts 明确标注 global_paused=true。
	if err := a.Operator.Pause(ctx, "operator", "暂停验证"); err != nil {
		t.Fatal(err)
	}
	pausedRec := doReq(http.MethodGet, "/api/accounts", "", true)
	if pausedRec.Code != http.StatusOK {
		t.Fatalf("暂停后 GET /api/accounts 失败：%d", pausedRec.Code)
	}
	var pausedResp struct {
		GlobalPaused bool            `json:"global_paused"`
		Accounts     []webv2.Account `json:"accounts"`
	}
	if err := json.Unmarshal(pausedRec.Body.Bytes(), &pausedResp); err != nil {
		t.Fatal(err)
	}
	if !pausedResp.GlobalPaused || !pausedResp.Accounts[0].GlobalPaused {
		t.Fatalf("全局暂停后 accounts 接口应同步标记 global_paused=true：%+v", pausedResp)
	}
}

func TestLiveRoomProactiveToggleAPIAndOperatorPageAssertions(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 17, 15, 0, 0, time.UTC)
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Sender: dryrun.New(), LiveDirectOnly: true,
		Script: func(reasoner.Request) (reasoner.Response, error) {
			return reasoner.Response{Text: "收到"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	srv, err := webv2.New(webv2.Deps{
		Addr: "127.0.0.1:0", Token: "secret-token", DryRun: true, Operator: a.Operator,
		Events: a.Stores.Events, Scenes: a.Stores.Scenes, Contexts: a.Stores.Contexts,
		Actions: a.Stores.Actions, Attention: a.Stores.Attention, Self: a.Stores.Self,
		Memory: a.Stores.Memory, Viewer: a.Stores.Viewer, Approvals: a.Stores.Operator,
		Audit: a.Stores.Audit, Usage: a.Stores.Usage, Metrics: a.Metrics,
		LiveDirectOnly: true, LiveRoomProactive: a, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(method, path, body string, withToken bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54321"
		if withToken {
			req.Header.Set("X-Operator-Token", "secret-token")
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. /operator 页面包含直播主动接话开关与接口路径。
	pageRec := doReq(http.MethodGet, "/operator", "", true)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /operator 失败：%d", pageRec.Code)
	}
	html := pageRec.Body.String()
	for _, needle := range []string{"开启直播主动接话", "关闭直播主动接话", "/api/operator/live_room_proactive", "直播主动接话"} {
		if !strings.Contains(html, needle) {
			t.Fatalf("/operator 页面缺少直播主动接话关键内容 %q", needle)
		}
	}

	// 2. 默认关闭，GET /api/status 透出 live_room_proactive=false 与 live_direct_only=true。
	stRec := doReq(http.MethodGet, "/api/status", "", true)
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/status 失败：%d", stRec.Code)
	}
	var st struct {
		LiveDirectOnly      bool `json:"live_direct_only"`
		LiveRoomProactive   bool `json:"live_room_proactive"`
		LiveRoomProactiveOK bool `json:"live_room_proactive_control_available"`
	}
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.LiveDirectOnly || st.LiveRoomProactive || !st.LiveRoomProactiveOK {
		t.Fatalf("默认状态不符合预期：%+v", st)
	}

	// 3. 未鉴权 401，缺参数 400。
	if rec := doReq(http.MethodPost, "/api/operator/live_room_proactive", `{"enabled":true}`, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未鉴权应返回 401，实际 %d", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/api/operator/live_room_proactive", `{"reason":"missing_enabled"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺少 enabled 应返回 400，实际 %d", rec.Code)
	}

	// 4. 开启与关闭即时生效并写入审计。
	onRec := doReq(http.MethodPost, "/api/operator/live_room_proactive", `{"enabled":true,"reason":"试开主动接话"}`, true)
	if onRec.Code != http.StatusOK || !a.LiveRoomProactive() {
		t.Fatalf("开启直播主动接话失败：code=%d on=%v body=%s", onRec.Code, a.LiveRoomProactive(), onRec.Body.String())
	}
	offRec := doReq(http.MethodPost, "/api/operator/live_room_proactive", `{"enabled":false,"reason":"关闭主动接话"}`, true)
	if offRec.Code != http.StatusOK || a.LiveRoomProactive() {
		t.Fatalf("关闭直播主动接话失败：code=%d on=%v body=%s", offRec.Code, a.LiveRoomProactive(), offRec.Body.String())
	}
	audits, err := a.Stores.Audit.ListAudit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	toggleAudits := 0
	for _, entry := range audits {
		if entry.Action == "live_room_proactive_toggle" {
			toggleAudits++
		}
	}
	if toggleAudits < 2 {
		t.Fatalf("期望至少 2 条直播主动接话切换审计，实际 %d", toggleAudits)
	}
}
