package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/app"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	webv2 "RaiseMyFish/internal/web"
)

func TestContinuityAPIAndMessagesPageAssertions(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	a, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID: "1001", SelfName: "肥鱼", Backend: backend,
		Now: func() time.Time { return now }, OperatorToken: "secret-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	// 写入三条不同状态的合成事件与处理账本记录：待回复、人工已处理、待核对（手动关闭积压）。
	events := []event.Event{
		{
			ID: "dm:1001:2001:m1", DedupeKey: "dm:1001:2001:m1", Source: "bilibili-dm",
			Channel: event.ChannelDM, ThreadID: "dm:1001:2001", ActorID: "2001", ActorName: "观众甲",
			Kind: event.KindMessage, Text: "停机期间发的私信", Scope: event.ScopeUserPrivate,
			OccurredAt: now.Add(-10 * time.Minute), ReceivedAt: now,
		},
		{
			ID: "dm:1001:2002:m2", DedupeKey: "dm:1001:2002:m2", Source: "bilibili-dm",
			Channel: event.ChannelDM, ThreadID: "dm:1001:2002", ActorID: "2002", ActorName: "观众乙",
			Kind: event.KindMessage, Text: "手机已回的私信", Scope: event.ScopeUserPrivate,
			OccurredAt: now.Add(-8 * time.Minute), ReceivedAt: now,
		},
		{
			ID: "comment:9001:r3", DedupeKey: "comment:9001:r3", Source: "bilibili-comment",
			Channel: event.ChannelComment, ThreadID: "comment:9001", ActorID: "2003", ActorName: "观众丙",
			Kind: event.KindMessage, Text: "手动关闭期间的评论积压", Scope: event.ScopePublic,
			OccurredAt: now.Add(-5 * time.Minute), ReceivedAt: now,
		},
	}
	for _, e := range events {
		if _, err := backend.EventLog.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	_, _, _ = backend.Continuity.UpsertInboundReply(ctx, channel.InboundReplyRecord{
		EventID: "dm:1001:2001:m1", AccountID: "1001", Channel: event.ChannelDM,
		ThreadID: "dm:1001:2001", TargetKey: "2001", PlatformMsgID: "m1", PlatformSeq: "11",
		ReadStatus: event.DMReadStatusRead, Status: channel.InboundPendingReply,
		ReasonCode: "phone_read_only_eligible", ReasonDetail: "手机已读但确认无同账号后续回复",
		CursorSnapshot: "peer=2001,watermark=10->11", UpdatedAt: now,
	})
	_, _, _ = backend.Continuity.UpsertInboundReply(ctx, channel.InboundReplyRecord{
		EventID: "dm:1001:2002:m2", AccountID: "1001", Channel: event.ChannelDM,
		ThreadID: "dm:1001:2002", TargetKey: "2002", PlatformMsgID: "m2", PlatformSeq: "21",
		ReadStatus: event.DMReadStatusRead, Status: channel.InboundManualReplied,
		ReasonCode: "phone_manual_replied", ReasonDetail: "检测到手机端已回",
		RemoteOutboundID: "out-99", RemoteOutboundSeq: "22", CursorSnapshot: "peer=2002,watermark=20->22", UpdatedAt: now,
	})
	_, _, _ = backend.Continuity.UpsertInboundReply(ctx, channel.InboundReplyRecord{
		EventID: "comment:9001:r3", AccountID: "1001", Channel: event.ChannelComment,
		ThreadID: "comment:9001", TargetKey: "9001", PlatformMsgID: "r3", PlatformSeq: "n3",
		ReadStatus: event.DMReadStatusUnread, Status: channel.InboundNeedsReview,
		ReasonCode: "channel_manually_closed", ReasonDetail: "手动关闭期间积压",
		CursorSnapshot: "reply:time=100,id=1->time=200,id=2", UpdatedAt: now,
	})
	_ = backend.Continuity.SaveCursor(ctx, channel.CursorRecord{
		AccountID: "1001", Channel: event.ChannelDM, TargetKey: "2001",
		CursorSeq: "11", FrontierSeq: "15", PendingFromSeq: "14",
		GapReason: "dm_platform_no_backward_backfill", Initialized: true, UpdatedAt: now,
	})
	zero := 0
	_ = backend.Continuity.SaveReadState(ctx, channel.ReadStateRecord{
		AccountID: "1001", Channel: event.ChannelDM, TargetKey: "2001",
		AckSeq: "11", UnreadCount: &zero, UpdatedAt: now,
	})

	srv, err := webv2.New(webv2.Deps{
		Token:             "secret-token",
		Operator:          a.Operator,
		Events:            backend.EventLog,
		Scenes:            backend.Scenes,
		Contexts:          backend.Contexts,
		Actions:           backend.Actions,
		Attention:         backend.Attention,
		Approvals:         backend.Operator,
		Audit:             backend.Audit,
		Metrics:           a.Metrics,
		Continuity:        backend.Continuity,
		ContinuityControl: a,
		Now:               func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1) GET /api/continuity 返回待回复、人工已处理、待核对三类汇总及可追溯原因与水位。
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/continuity", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/continuity 状态码异常：%d", resp.StatusCode)
	}
	var body struct {
		Enabled    bool                       `json:"enabled"`
		Summary    map[string]int             `json:"summary"`
		Items      []webv2.ContinuityItemView `json:"items"`
		Cursors    []channel.CursorRecord     `json:"cursors"`
		ReadStates []channel.ReadStateRecord  `json:"read_states"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if !body.Enabled || body.Summary["pending_reply"] != 1 || body.Summary["manual_replied"] != 1 || body.Summary["needs_review"] != 1 {
		t.Fatalf("汇总计数不符：%+v", body.Summary)
	}
	if len(body.Cursors) != 1 || body.Cursors[0].GapReason != "dm_platform_no_backward_backfill" || len(body.ReadStates) != 1 {
		t.Fatalf("采集水位（含缺口原因）与已读状态应独立返回：cursors=%+v read_states=%d", body.Cursors, len(body.ReadStates))
	}

	// 2) POST /api/continuity/{id}/resolve 允许操作者对手动关闭积压明确选择回复。
	resolvePayload := bytes.NewBufferString(`{"decision":"reply","reason":"人工确认需要补回"}`)
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/continuity/comment:9001:r3/resolve", resolvePayload)
	req2.Header.Set("Authorization", "Bearer secret-token")
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/continuity/resolve 状态码异常：%d", resp2.StatusCode)
	}
	_ = a.WaitIdle(ctx)
	got, err := backend.Continuity.GetInboundReply(ctx, "comment:9001:r3")
	if err != nil || !got.ManualOverride || got.Status != channel.InboundPendingReply ||
		(got.ReasonCode != "manual_selected_reply" && got.ReasonCode != "waiting_approval") {
		t.Fatalf("明确选择回复后账本状态不符：%+v %v", got, err)
	}

	// 3) GET /api/messages 附带 continuity 追溯信息。
	req3, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/messages?channel=dm", nil)
	req3.Header.Set("Authorization", "Bearer secret-token")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	var msgBody struct {
		Messages []struct {
			ID         string `json:"id"`
			Continuity *struct {
				Status         string `json:"status"`
				ReasonCode     string `json:"reason_code"`
				CursorSnapshot string `json:"cursor_snapshot"`
			} `json:"continuity"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(resp3.Body).Decode(&msgBody); err != nil {
		t.Fatal(err)
	}
	foundReadOnly, foundManual := false, false
	for _, m := range msgBody.Messages {
		if m.ID == "dm:1001:2001:m1" && m.Continuity != nil &&
			m.Continuity.ReasonCode == "phone_read_only_eligible" &&
			m.Continuity.CursorSnapshot == "peer=2001,watermark=10->11" {
			foundReadOnly = true
		}
		if m.ID == "dm:1001:2002:m2" && m.Continuity != nil &&
			m.Continuity.ReasonCode == "phone_manual_replied" &&
			m.Continuity.Status == "manual_replied" {
			foundManual = true
		}
	}
	if !foundReadOnly || !foundManual {
		t.Fatalf("/api/messages 缺少预期的离线接续追溯字段：%+v", msgBody.Messages)
	}

	// 4) /messages 页面包含「离线接续」「待回复」「人工已处理」「待核对」「选择回复」「标为人工已处理」断言。
	reqPage, _ := http.NewRequest(http.MethodGet, ts.URL+"/messages", nil)
	reqPage.Header.Set("Authorization", "Bearer secret-token")
	respPage, err := http.DefaultClient.Do(reqPage)
	if err != nil {
		t.Fatal(err)
	}
	defer respPage.Body.Close()
	if respPage.StatusCode != http.StatusOK {
		t.Fatalf("GET /messages 状态码异常：%d", respPage.StatusCode)
	}
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(respPage.Body)
	pageText := buf.String()
	for _, needle := range []string{"私信与评论离线接续账本", "待回复", "人工已处理", "待核对", "选择回复", "标为人工已处理", "未补齐采集水位缺口", "/api/continuity"} {
		if !strings.Contains(pageText, needle) {
			t.Fatalf("/messages 页面缺少离线接续界面元素 %q", needle)
		}
	}
}
