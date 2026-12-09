package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/operator"
)

func TestMatchMessageFilter(t *testing.T) {
	dmEvt := event.Event{
		ID: "evt-dm-1", ThreadID: "dm:fish:u1", Channel: event.ChannelDM,
		ActorID: "u1", ActorName: "私聊用户", Kind: event.KindMessage,
		Scope: event.ScopeUserPrivate, Text: "合成私聊内容",
	}
	roomEvt := event.Event{
		ID: "evt-room-1", ThreadID: "live:100", Channel: event.ChannelLive,
		ActorID: "u2", ActorName: "观众乙", Kind: event.KindMessage,
		Scope: event.ScopeRoom, Text: "合成弹幕内容",
	}

	if !matchMessageFilter(dmEvt, "", "", "", "", "", false) {
		t.Fatal("未指定 scope 时控制面应保留全部可见事件（含 user_private）")
	}
	if matchMessageFilter(dmEvt, "", string(event.ScopeRoom), "", "", "", false) {
		t.Fatal("显式按 scope=room 过滤时不得匹配 user_private 事件")
	}
	if !matchMessageFilter(dmEvt, string(event.ChannelDM), string(event.ScopeUserPrivate), string(event.KindMessage), "u1", "私聊", false) {
		t.Fatal("全部筛选条件命中时应返回 true")
	}
	if matchMessageFilter(roomEvt, string(event.ChannelDM), "", "", "", "", true) {
		t.Fatal("channel 不匹配时应返回 false")
	}
	if matchMessageFilter(roomEvt, "", "", "", "", "不存在的关键词", true) {
		t.Fatal("query 不匹配时应返回 false")
	}
}

func TestHandleMessagesFilterAPI(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })

	seed := []event.Event{
		{
			ID: "msg-room-1", DedupeKey: "k-room-1", Source: "test",
			Channel: event.ChannelLive, ThreadID: "live:synth-1",
			ActorID: "u-room", ActorName: "观众", Kind: event.KindMessage,
			Scope: event.ScopeRoom, Text: "房间公开消息", OccurredAt: now, ReceivedAt: now,
		},
		{
			ID: "msg-dm-1", DedupeKey: "k-dm-1", Source: "test",
			Channel: event.ChannelDM, ThreadID: "dm:fish:u-dm",
			ActorID: "u-dm", ActorName: "私聊者", Kind: event.KindMessage,
			Scope: event.ScopeUserPrivate, Text: "私聊消息内容", OccurredAt: now.Add(time.Second), ReceivedAt: now.Add(time.Second),
		},
	}
	for _, ev := range seed {
		if _, err := backend.EventLog.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	dispatcher, err := action.NewDispatcher(backend.Actions, dryrun.New(), policy.DefaultActionPolicy(), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	opSvc, err := operator.New(operator.Deps{
		SelfID: "fish", Token: "test-op-token", Store: backend.Operator,
		Self: backend.Self, Actions: backend.Actions, Attention: backend.Attention,
		Dispatcher: dispatcher,
		Contexts:   backend.Contexts, Injections: backend.Injections, Audit: backend.Audit,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Deps{
		Token:  "test-op-token",
		Events: backend.EventLog, Scenes: backend.Scenes, Self: backend.Self,
		Actions: backend.Actions, Attention: backend.Attention, Contexts: backend.Contexts,
		Operator: opSvc, Approvals: backend.Operator, Audit: backend.Audit, Usage: backend.Usage,
		Memory: backend.Memory, Viewer: backend.Viewer,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	queryIDs := func(path string) []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer test-op-token")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s 返回 %d: %s", path, rec.Code, rec.Body.String())
		}
		var body struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("解析响应失败：%v", err)
		}
		ids := make([]string, 0, len(body.Messages))
		for _, m := range body.Messages {
			ids = append(ids, m.ID)
		}
		return ids
	}

	// 默认不传 scope 时返回全部可见消息（含 user_private）。
	allIDs := queryIDs("/api/messages")
	if len(allIDs) != 2 {
		t.Fatalf("默认查询应返回 2 条消息，实际 %v", allIDs)
	}
	// 显式按 scope=room 过滤时仅返回 room 消息。
	roomIDs := queryIDs("/api/messages?scope=room")
	if len(roomIDs) != 1 || roomIDs[0] != "msg-room-1" {
		t.Fatalf("scope=room 应仅返回 msg-room-1，实际 %v", roomIDs)
	}
	// 显式按 scope=user_private 过滤时仅返回私聊消息。
	dmIDs := queryIDs("/api/messages?scope=user_private")
	if len(dmIDs) != 1 || dmIDs[0] != "msg-dm-1" {
		t.Fatalf("scope=user_private 应仅返回 msg-dm-1，实际 %v", dmIDs)
	}
}
