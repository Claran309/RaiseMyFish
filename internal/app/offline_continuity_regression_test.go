package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/bilibili"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/bili"
	collectordm "RaiseMyFish/internal/collector/dm"
	collectormsgfeed "RaiseMyFish/internal/collector/msgfeed"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"
)

type safeTestClock struct {
	mu  sync.RWMutex
	cur time.Time
}

func newSafeTestClock(t time.Time) *safeTestClock {
	return &safeTestClock{cur: t.UTC()}
}

func (c *safeTestClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cur
}

func (c *safeTestClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = c.cur.Add(d)
	return c.cur
}

func (c *safeTestClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = t.UTC()
}

type countingReasoner struct {
	mu    sync.Mutex
	calls int
	reply string
}

func (r *countingReasoner) Generate(_ context.Context, _ reasoner.Request) (reasoner.Response, error) {
	r.mu.Lock()
	r.calls++
	text := r.reply
	r.mu.Unlock()
	return reasoner.Response{Text: text, Model: "fake-counting"}, nil
}

func (r *countingReasoner) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

type recordingSender struct {
	mu      sync.Mutex
	sent    []action.Action
	failMap map[string]error
}

func (s *recordingSender) Send(_ context.Context, act action.Action) (action.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err, ok := s.failMap[act.ReplyToEventID]; ok {
		return action.Receipt{}, err
	}
	s.sent = append(s.sent, act)
	return action.Receipt{
		ActionID:      act.ID,
		PlatformMsgID: "fake-plat-" + act.ID,
		Verified:      true,
		Evidence:      "fake_platform_ack",
		ReceivedAt:    time.Now().UTC(),
	}, nil
}

func (s *recordingSender) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{Verified: false, Evidence: "not_supported"}, nil
}

func (s *recordingSender) CountByReplyTo(eventID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, a := range s.sent {
		if a.ReplyToEventID == eventID {
			n++
		}
	}
	return n
}

func (s *recordingSender) Total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func TestOfflineContinuityInmemScenarios(t *testing.T) {
	ctx := context.Background()
	const selfID = "1001"
	clk := newSafeTestClock(time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC))
	clock := clk.Now
	baseNow := clk.Now()

	backend := inmem.New()
	backend.DB.SetNow(clock)
	sender := &recordingSender{failMap: map[string]error{}}

	newInst := func() *App {
		t.Helper()
		a, err := NewDemo(ctx, DemoOptions{
			SelfID:             selfID,
			SelfName:           "肥鱼",
			Backend:            backend,
			Now:                clock,
			Script:             llm.RuleReplier(nil, "收到啦，这就来回你。"),
			AutoApproveDM:      true,
			AutoApproveComment: true,
			ActionSender:       sender,
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	// 1. 假 B 站私信与 msgfeed 服务：验证采集器 + 共享水位 + 平台已读 + 同账号出站核对闭环。
	var mu sync.Mutex
	dmSessions := []map[string]any{
		{
			"talker_id": 2001, "max_seqno": 10, "ack_seqno": 9, "unread_count": 1,
			"last_msg": map[string]any{
				"msg_key": 5001, "msg_seqno": 10, "msg_type": 1, "sender_uid": 2001,
				"content": `{"content":"首轮建基线历史私信"}`, "timestamp": baseNow.Add(-20 * time.Minute).Unix(),
			},
		},
	}
	dmMessages := map[string][]map[string]any{
		"2001": {
			{
				"msg_key": 5001, "msg_seqno": 10, "msg_type": 1, "sender_uid": 2001,
				"content": `{"content":"首轮建基线历史私信"}`, "timestamp": baseNow.Add(-20 * time.Minute).Unix(),
			},
		},
	}
	var msgfeedReplyItems []map[string]any
	var msgfeedLastView int64 = baseNow.Add(-20 * time.Minute).Unix()
	msgfeedReplyItems = []map[string]any{
		{
			"id": "10", "user": map[string]any{"mid": "3001", "nickname": "评论甲"},
			"item":       map[string]any{"type": "reply", "business_id": 1, "subject_id": "9001", "source_id": "7001", "root_id": "0", "source_content": "首轮历史评论"},
			"reply_time": baseNow.Add(-25 * time.Minute).Unix(),
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/x/web-interface/nav":
			_, _ = w.Write([]byte(`{"code":0,"data":{"isLogin":true,"mid":1001,"wbi_img":{"img_url":"https://i0.hdslb.com/bfs/wbi/7cd084941338484aae1ad9425b84077c.png","sub_url":"https://i0.hdslb.com/bfs/wbi/4932caff0ff746eab6f01bf08b70ac45.png"}}}`))
		case "/session_svr/v1/session_svr/get_sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"session_list": dmSessions, "has_more": 0}})
		case "/svr_sync/v1/svr_sync/fetch_session_msgs":
			peer := r.URL.Query().Get("talker_id")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"messages": dmMessages[peer], "has_more": 0}})
		case "/x/msgfeed/reply":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items":        msgfeedReplyItems,
					"cursor":       map[string]any{"is_end": true, "id": "10", "time": baseNow.Add(-25 * time.Minute).Unix()},
					"last_view_at": msgfeedLastView,
				},
			})
		case "/x/msgfeed/at":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"items":        []any{},
					"cursor":       map[string]any{"is_end": true, "id": "0", "time": 0},
					"last_view_at": msgfeedLastView,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	biliClient, err := bili.New(bili.Options{
		Cookie: "SESSDATA=s; bili_jct=c; buvid3=b; DedeUserID=" + selfID, SelfMID: selfID,
		APIRoot: srv.URL, VCRoot: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	dmCursorAdapter := &bilibili.DMCursorStoreAdapter{Store: backend.Continuity}
	dmFetcher := collectordm.NewBiliFetcher(biliClient, selfID, 50)
	dmFetcher.Cursors = dmCursorAdapter
	dmFetcher.Now = clock

	msgCursorAdapter := &bilibili.MsgfeedCursorStoreAdapter{Store: backend.Continuity}
	msgSource := &collectormsgfeed.BiliSource{Client: biliClient, SelfID: selfID, Cursors: msgCursorAdapter, Now: clock, Log: zap.NewNop()}

	ingestDMMessage := func(a *App, m collectordm.Message) event.Event {
		t.Helper()
		at := m.At
		timeTrust := event.DMTimeTrustMissing
		platformAt := ""
		if !at.IsZero() {
			at = at.UTC()
			timeTrust = event.DMTimeTrustPlatform
			platformAt = at.Format(time.RFC3339)
		}
		alreadyRead := "unknown"
		if m.ReadStatus == collectordm.ReadStatusRead {
			alreadyRead = "true"
		} else if m.ReadStatus == collectordm.ReadStatusUnread {
			alreadyRead = "false"
		}
		ev := event.AttachDMProvenance(event.Event{
			ID: "dm:" + selfID + ":" + m.PeerID + ":" + m.ID, DedupeKey: "dm:" + selfID + ":" + m.PeerID + ":" + m.ID,
			Source: "bilibili-dm", Channel: event.ChannelDM, ThreadID: "dm:" + selfID + ":" + m.PeerID,
			ActorID: m.PeerID, ActorName: "观众" + m.PeerID, AddresseeID: selfID + ":" + m.PeerID,
			Kind: event.KindMessage, Text: m.Text, Scope: event.ScopeUserPrivate,
			OccurredAt: at, ReceivedAt: clk.Now(),
		}, event.DMProvenance{
			RecvActor: selfID, PeerID: m.PeerID, MsgKey: m.ID, MsgSeqno: m.Seqno,
			AckSeqno: m.AckSeqno, CollectMode: m.CollectMode, CollectSource: m.SourceKind,
			TimeTrust: timeTrust, PlatformAt: platformAt, ReadStatus: m.ReadStatus, AlreadyRead: alreadyRead,
			PostBaseline: fmt.Sprintf("%v", m.PostBaseline), RemoteReplied: m.RemoteReplied,
			RemoteOutboundID: m.RemoteOutboundID, RemoteOutboundSeq: m.RemoteOutboundSeq,
			HasGap: fmt.Sprintf("%v", m.HasGap), CursorSnapshot: m.CursorSnapshot,
			OfflineResumed: fmt.Sprintf("%v", m.OfflineResumed),
		})
		if _, err := a.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, ev.ThreadID); err != nil {
			t.Fatal(err)
		}
		return ev
	}

	ingestCommentMessage := func(a *App, m collectormsgfeed.Message) event.Event {
		t.Helper()
		meta, _ := json.Marshal(map[string]any{
			"source": "bili-msgfeed", "recv_actor": selfID, "feed": m.Feed, "comment_type": m.BusinessID,
			"oid": m.OID, "parent": m.RPID, "root": m.Root, "notify_id": m.NotifyID,
			"collect_mode": m.CollectMode, "post_baseline": fmt.Sprintf("%v", m.PostBaseline),
			"read_status": m.ReadStatus, "has_gap": fmt.Sprintf("%v", m.HasGap),
			"remote_replied": m.RemoteReplied, "cursor_snapshot": m.CursorSnapshot,
		})
		ev := event.Event{
			ID: "comment:" + m.OID + ":" + m.RPID, DedupeKey: "comment:" + m.OID + ":" + m.RPID,
			Source: "bilibili-comment", Channel: event.ChannelComment, ThreadID: "comment:" + m.OID,
			ActorID: m.FromID, ActorName: m.FromName, AddresseeID: selfID, ReplyTo: m.RPID,
			Kind: event.KindMessage, Text: m.Text, Scope: event.ScopePublic, Salience: 0.9,
			Payload: meta, OccurredAt: m.At.UTC(), ReceivedAt: clk.Now(),
		}
		if _, err := a.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, ev.ThreadID); err != nil {
			t.Fatal(err)
		}
		return ev
	}

	// 阶段 A：首次建基线 —— 历史私信与历史评论不自动补发，水位落盘。
	a1 := newInst()
	b1, err := dmFetcher.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range b1.Messages {
		ingestDMMessage(a1, m)
	}
	if err := b1.Commit(); err != nil {
		t.Fatal(err)
	}
	b1.Close()

	mb1, err := msgSource.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mb1.Messages {
		ingestCommentMessage(a1, m)
	}
	if err := mb1.Commit(); err != nil {
		t.Fatal(err)
	}
	mb1.Close()

	if _, err := a1.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Total() != 0 {
		t.Fatalf("首次建基线不得自动补发任何消息，实际发送 %d", sender.Total())
	}
	_ = a1.Close(ctx)

	// 阶段 B：模拟进程停机 15 分钟（超过原 5 分钟 DMReplyWindow），停机期间发生：
	// - 2001 收到离线新私信 seq=11，且被手机只读（ack_seqno=11, unread_count=0，无同账号出站）-> 应自动接续回复！
	// - 2001 之前又来了一条 seq=12 且主人在手机已回 seq=13 -> 应跳过自动回复并记为 manual_replied！
	//   （为了独立观察，2002 放「手机已回」，2001 放「停机期间手机只读未回」！）
	// 先给 2002 建好水位 seq=20
	_ = backend.Continuity.SaveCursor(ctx, channel.CursorRecord{
		AccountID: selfID, Channel: event.ChannelDM, TargetKey: "2002",
		CursorSeq: "20", FrontierSeq: "20", Initialized: true, UpdatedAt: clk.Now(),
	})

	offlineMsgAt := clk.Now().Add(2 * time.Minute)
	clk.Advance(18 * time.Minute) // 距 offlineMsgAt 已过去 16 分钟（远超 5 分钟）
	mu.Lock()
	dmSessions = []map[string]any{
		{
			"talker_id": 2001, "max_seqno": 11, "ack_seqno": 11, "unread_count": 0, // 手机只读！
			"last_msg": map[string]any{
				"msg_key": 5002, "msg_seqno": 11, "msg_type": 1, "sender_uid": 2001,
				"content": `{"content":"停机16分钟前发的私信，手机只读未回"}`, "timestamp": offlineMsgAt.Unix(),
			},
		},
		{
			"talker_id": 2002, "max_seqno": 22, "ack_seqno": 22, "unread_count": 0, // 手机已回！
			"last_msg": map[string]any{
				"msg_key": 6002, "msg_seqno": 22, "msg_type": 1, "sender_uid": 1001,
				"content": `{"content":"我手机回你啦"}`, "timestamp": offlineMsgAt.Add(time.Minute).Unix(),
			},
		},
	}
	dmMessages["2001"] = append(dmMessages["2001"], map[string]any{
		"msg_key": 5002, "msg_seqno": 11, "msg_type": 1, "sender_uid": 2001,
		"content": `{"content":"停机16分钟前发的私信，手机只读未回"}`, "timestamp": offlineMsgAt.Unix(),
	})
	dmMessages["2002"] = []map[string]any{
		{
			"msg_key": 6001, "msg_seqno": 21, "msg_type": 1, "sender_uid": 2002,
			"content": `{"content":"手机已回的私信"}`, "timestamp": offlineMsgAt.Unix(),
		},
		{
			"msg_key": 6002, "msg_seqno": 22, "msg_type": 1, "sender_uid": 1001,
			"content": `{"content":"我手机回你啦"}`, "timestamp": offlineMsgAt.Add(time.Minute).Unix(),
		},
	}
	// 评论：一条停机期间未查看的新评论（rpid=7002），一条手机看过但 msgfeed 无法证明是否已回的评论（rpid=7003）
	msgfeedLastView = offlineMsgAt.Unix()
	msgfeedReplyItems = []map[string]any{
		{
			"id": "12", "user": map[string]any{"mid": "3002", "nickname": "评论乙"},
			"item":       map[string]any{"type": "reply", "business_id": 1, "subject_id": "9001", "source_id": "7002", "root_id": "0", "source_content": "@肥鱼 停机期间未查看的新评论？"},
			"reply_time": offlineMsgAt.Add(2 * time.Minute).Unix(), // > last_view_at -> unread
		},
		{
			"id": "11", "user": map[string]any{"mid": "3003", "nickname": "评论丙"},
			"item":       map[string]any{"type": "reply", "business_id": 1, "subject_id": "9001", "source_id": "7003", "root_id": "0", "source_content": "@肥鱼 手机看过但无法核对是否已回的评论？"},
			"reply_time": offlineMsgAt.Add(-1 * time.Minute).Unix(), // <= last_view_at -> read (msgfeed 无出站证据)
		},
	}
	mu.Unlock()

	// 重启新实例 a2 恢复离线接续！
	a2 := newInst()
	defer a2.Close(ctx)
	dmFetcher2 := collectordm.NewBiliFetcher(biliClient, selfID, 50)
	dmFetcher2.Cursors = dmCursorAdapter
	dmFetcher2.Now = clock
	b2, err := dmFetcher2.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, rs := range b2.ReadStates {
		_ = backend.Continuity.SaveReadState(ctx, channel.ReadStateRecord{
			AccountID: selfID, Channel: event.ChannelDM, TargetKey: rs.PeerID,
			AckSeq: rs.AckSeqno, UnreadCount: rs.UnreadCount, UpdatedAt: clk.Now(),
		})
	}
	for _, m := range b2.Messages {
		ingestDMMessage(a2, m)
	}
	a2.RecordPlatformOutbounds(ctx, selfID, b2.SelfOutbounds)
	if err := b2.Commit(); err != nil {
		t.Fatal(err)
	}
	b2.Close()

	msgSource2 := &collectormsgfeed.BiliSource{Client: biliClient, SelfID: selfID, Cursors: msgCursorAdapter, Now: clock, Log: zap.NewNop()}
	mb2, err := msgSource2.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mb2.Messages {
		ingestCommentMessage(a2, m)
	}
	// 另外构造一条具备可核对到对应 rpid 的明确未回复证据（remote_replied=false）的停机评论 7004 -> 允许自动接续回复！
	ingestCommentMessage(a2, collectormsgfeed.Message{
		Feed: "reply", BusinessID: 1, OID: "9001", RPID: "7004", FromID: "3004", FromName: "评论丁",
		Text: "@肥鱼 已核对对应 rpid 未回复的停机评论？", At: offlineMsgAt.Add(3 * time.Minute),
		NotifyID: "13", CollectMode: "poll", PostBaseline: true, ReadStatus: "unread",
		RemoteReplied: "false", CursorSnapshot: "reply:time=100->200",
	})
	if err := mb2.Commit(); err != nil {
		t.Fatal(err)
	}
	mb2.Close()

	if _, err := a2.Tick(ctx); err != nil {
		t.Fatal(err)
	}

	// 验收：
	// 1) 停机 16 分钟前 + 手机只读未回的私信 5002 -> 必须成功回复 1 次！
	if got := sender.CountByReplyTo("dm:1001:2001:5002"); got != 1 {
		t.Fatalf("停机期间手机只读未回的私信应自动接续回复 1 次，实际 %d", got)
	}
	// 2) 手机已回的私信 6001 -> 必须跳过（0 次），且账本为 manual_replied！
	if got := sender.CountByReplyTo("dm:1001:2002:6001"); got != 0 {
		t.Fatalf("手机已回私信不得自动回复，实际 %d", got)
	}
	recManual, err := backend.Continuity.GetInboundReply(ctx, "dm:1001:2002:6001")
	if err != nil || recManual.Status != channel.InboundManualReplied || recManual.RemoteOutboundID != "6002" {
		t.Fatalf("手机已回私信账本应为 manual_replied 并记录出站 6002：%+v %v", recManual, err)
	}
	// 3) 仅有 msgfeed 未查看信号且出站未知的评论 7002 -> 必须留在 needs_review，零发送！
	if got := sender.CountByReplyTo("comment:9001:7002"); got != 0 {
		t.Fatalf("评论仅凭 msgfeed 未查看信号且出站未知时禁止自动发出，实际 %d", got)
	}
	recUnreadNoProof, err := backend.Continuity.GetInboundReply(ctx, "comment:9001:7002")
	if err != nil || recUnreadNoProof.Status != channel.InboundNeedsReview || recUnreadNoProof.ReasonCode != "comment_remote_unverified" {
		t.Fatalf("评论出站未知应标为 needs_review(comment_remote_unverified)：%+v %v", recUnreadNoProof, err)
	}
	// 4) 具备对应 rpid 明确未回复证据（remote_replied=false）的评论 7004 -> 自动接续回复 1 次！
	if got := sender.CountByReplyTo("comment:9001:7004"); got != 1 {
		t.Fatalf("具备对应 rpid 未回复证据的停机评论应自动接续回复 1 次，实际 %d", got)
	}
	// 5) 手机看过且 msgfeed 无出站绑定证据的评论 7003 -> 留在 needs_review，禁止猜测自动发出！
	if got := sender.CountByReplyTo("comment:9001:7003"); got != 0 {
		t.Fatalf("评论无远端出站证据时禁止自动发出，实际 %d", got)
	}
	recUnverified, err := backend.Continuity.GetInboundReply(ctx, "comment:9001:7003")
	if err != nil || recUnverified.Status != channel.InboundNeedsReview || recUnverified.ReasonCode != "comment_remote_unverified" {
		t.Fatalf("评论无远端出站证据应标为 needs_review(comment_remote_unverified)：%+v %v", recUnverified, err)
	}

	// 阶段 C：模拟手动关闭通道 -> 积压消息 -> 重新开启不补发 -> 面板明确选择处理后发送！
	if _, err := a2.SetChannelMode(ctx, event.ChannelDM, channel.ModeOff, "owner", "手动关闭演练"); err != nil {
		t.Fatal(err)
	}
	closedAt := clk.Advance(time.Minute)
	closedEv := ingestDMMessage(a2, collectordm.Message{
		ID: "5099", PeerID: "2001", Text: "手动关闭期间发来的私信", At: closedAt,
		CollectMode: "poll", SourceKind: "session_msgs", PostBaseline: true,
		ReadStatus: collectordm.ReadStatusUnread, Seqno: "15", RemoteReplied: "false", OfflineResumed: true,
	})
	clk.Advance(time.Minute)
	if _, err := a2.SetChannelMode(ctx, event.ChannelDM, channel.ModeAutoReply, "owner", "重新开启演练"); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sender.CountByReplyTo(closedEv.ID); got != 0 {
		t.Fatalf("手动关闭重开不得自动补发关闭期间积压，实际 %d", got)
	}
	recClosed, err := backend.Continuity.GetInboundReply(ctx, closedEv.ID)
	if err != nil || recClosed.Status != channel.InboundNeedsReview {
		t.Fatalf("手动关闭期间积压应留在面板 needs_review：%+v %v", recClosed, err)
	}
	// 操作者在面板明确选择回复该积压消息 -> 应受控发送 1 次！
	if _, err := a2.ResolveInboundReply(ctx, closedEv.ID, channel.ResolveReply, "owner", "明确选择补回"); err != nil {
		t.Fatal(err)
	}
	if err := a2.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sender.CountByReplyTo(closedEv.ID); got != 1 {
		t.Fatalf("操作者明确选择回复积压消息后应发送 1 次，实际 %d", got)
	}

	// 阶段 D：投递结果 unknown -> 账本转 needs_review(delivery_unknown)，重启后绝不自动补发！
	unknownID := "dm:" + selfID + ":2001:5100"
	sender.mu.Lock()
	sender.failMap[unknownID] = &action.Error{Code: "network_timeout_unknown", Unknown: true}
	sender.mu.Unlock()
	tUnknown := clk.Advance(time.Minute)
	unknownEv := ingestDMMessage(a2, collectordm.Message{
		ID: "5100", PeerID: "2001", Text: "触发投递未知的私信", At: tUnknown,
		CollectMode: "poll", SourceKind: "session_msgs", PostBaseline: true,
		ReadStatus: collectordm.ReadStatusUnread, Seqno: "16", RemoteReplied: "false", OfflineResumed: true,
	})
	if _, err := a2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	recUnknown, err := backend.Continuity.GetInboundReply(ctx, unknownEv.ID)
	if err != nil || recUnknown.Status != channel.InboundNeedsReview || recUnknown.ReasonCode != "delivery_unknown" {
		t.Fatalf("投递结果 unknown 应转入 needs_review(delivery_unknown)：%+v %v", recUnknown, err)
	}
	// 即使清除故障并重启实例、重复采集同一条私信，也绝不自动重发！
	sender.mu.Lock()
	delete(sender.failMap, unknownID)
	sender.mu.Unlock()
	a3 := newInst()
	defer a3.Close(ctx)
	if _, err := a3.Ingest(ctx, unknownEv); err != nil {
		t.Fatal(err)
	}
	if _, err := a3.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sender.CountByReplyTo(unknownEv.ID); got != 0 {
		t.Fatalf("投递结果 unknown 重启重复采集绝不能自动重发，实际 %d", got)
	}

	// 阶段 E：两次重启 + 重复采集已回复评论，最多成功 1 次。
	if res, err := a3.Ingest(ctx, event.Event{
		ID: "comment:9001:7004", DedupeKey: "comment:9001:7004", Source: "bilibili-comment",
		Channel: event.ChannelComment, ThreadID: "comment:9001", ActorID: "3004", ActorName: "评论丁",
		Kind: event.KindMessage, Text: "@肥鱼 已核对对应 rpid 未回复的停机评论？", Scope: event.ScopePublic,
		OccurredAt: offlineMsgAt.Add(3 * time.Minute), ReceivedAt: clk.Now(),
	}); err != nil || res.Inserted {
		t.Fatalf("重复采集已回复评论应被事件 ID 幂等去重：inserted=%v err=%v", res.Inserted, err)
	}
	if _, err := a3.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sender.CountByReplyTo("comment:9001:7004"); got != 1 {
		t.Fatalf("重复采集与重启后评论应严格最多成功 1 次，实际 %d", got)
	}
}

// TestOfflineContinuityPostgresEndToEnd 在独立 PostgreSQL _test 数据库上验证：
// 1. 0007 迁移与三态表分离；
// 2. 两次进程重启 + 重复采集同一条私信/评论最多成功 1 次；
// 3. 多端共享同一 PG 处理账本并发抢占防重（两个 App 实例并发处理同一入站，严格最多发送 1 次）。
func TestOfflineContinuityPostgresEndToEnd(t *testing.T) {
	const dsnEnv = "FISH_CONTINUITY_TEST_DSN"
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		t.Skip("未设置独立 PostgreSQL 回归库 FISH_CONTINUITY_TEST_DSN")
	}
	cfgPG, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasSuffix(cfgPG.Database, "_test") ||
		(cfgPG.Host != "127.0.0.1" && cfgPG.Host != "localhost") || len(cfgPG.Fallbacks) != 0 {
		t.Fatal("离线接续回归仅允许连接本机单地址 _test 数据库")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := postgres.Open(ctx, dsn, 5*time.Second, postgres.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := postgres.Migrate(ctx, store.DB); err != nil {
		t.Fatal(err)
	}

	nonce := time.Now().UTC().UnixNano() % 1_000_000_000
	selfID := fmt.Sprintf("91%09d", nonce)
	peerID := fmt.Sprintf("92%09d", nonce)
	oid := fmt.Sprintf("93%09d", nonce)
	now := time.Now().UTC().Truncate(time.Second)

	sender := &recordingSender{failMap: map[string]error{}}
	openPGApp := func() *App {
		t.Helper()
		cfg := configv2.Default()
		cfg.Identity = configv2.Identity{SelfID: selfID, SelfName: "肥鱼"}
		cfg.Persona.Dir = findRepoPersonaDir(t)
		cfg.Action.DryRun = true
		cfg.Action.AutoApproveDM = true
		cfg.Action.AutoApproveComment = true
		cfg.Web.Enabled = false
		a, err := newWithStores(ctx, cfg, Stores{
			Events: store.Events, Scenes: store.Scenes, Self: store.Self, Memory: store.Memory,
			Actions: store.Actions, Attention: store.Attention, Contexts: store.Contexts,
			Injections: store.Injections, Operator: store.Operator, Audit: store.Audit,
			Usage: store.Usage, Social: store.Social, Jobs: store.Jobs, Viewer: store.Viewer,
			Perception: store.Perception, ChannelModes: store.ChannelModes, Continuity: store.Continuity,
		}, nil, store.Ping)
		if err != nil {
			t.Fatal(err)
		}
		a.Now = func() time.Time { return now }
		// 替换底层发送器为计数假发送器，保留完整 sendGuard 门禁
		guard := newDMSendGuard(sender, store.Events, store.Actions, selfID, a.Now)
		guard.channelModes = a.channelModes
		guard.continuity = store.Continuity
		d, err := action.NewDispatcher(store.Actions, guard, a.DispatcherPolicyForTest(), a.Now)
		if err != nil {
			t.Fatal(err)
		}
		a.Dispatcher = d
		return a
	}

	// 1. 写入独立采集水位与平台已读状态，验证跨重启可读且分离。
	if err := store.Continuity.SaveCursor(ctx, channel.CursorRecord{
		AccountID: selfID, Channel: event.ChannelDM, TargetKey: peerID,
		CursorSeq: "100", FrontierSeq: "100", Initialized: true, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	zero := 0
	if err := store.Continuity.SaveReadState(ctx, channel.ReadStateRecord{
		AccountID: selfID, Channel: event.ChannelDM, TargetKey: peerID,
		AckSeq: "101", UnreadCount: &zero, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 多端共享同一 PG 账本并发抢占：两个实例同时调用 ClaimInboundReply，只能有一个抢占成功！
	dmEventID := fmt.Sprintf("dm:%s:%s:mk101", selfID, peerID)
	evDM := event.AttachDMProvenance(event.Event{
		ID: dmEventID, DedupeKey: dmEventID, Source: "bilibili-dm", Channel: event.ChannelDM,
		ThreadID: "dm:" + selfID + ":" + peerID, ActorID: peerID, ActorName: "并发测试观众",
		AddresseeID: selfID + ":" + peerID, Kind: event.KindMessage,
		Text: "多端共享账本并发防重测试？", Scope: event.ScopeUserPrivate,
		OccurredAt: now.Add(-15 * time.Minute), ReceivedAt: now,
	}, event.DMProvenance{
		RecvActor: selfID, PeerID: peerID, MsgKey: "mk101", MsgSeqno: "101",
		AckSeqno: "101", CollectMode: event.DMCollectModePoll, CollectSource: event.DMCollectSourceSessionMsgs,
		TimeTrust: event.DMTimeTrustPlatform, PlatformAt: now.Add(-15 * time.Minute).Format(time.RFC3339),
		ReadStatus: event.DMReadStatusRead, AlreadyRead: "true", PostBaseline: "true",
		RemoteReplied: "false", CursorSnapshot: "peer=" + peerID + ",watermark=100->101", OfflineResumed: "true",
	})

	instA := openPGApp()
	defer instA.Close(ctx)
	instB := openPGApp()
	defer instB.Close(ctx)

	if _, err := instA.Ingest(ctx, evDM); err != nil {
		t.Fatal(err)
	}
	if err := instA.Room.Wait(ctx, evDM.ThreadID); err != nil {
		t.Fatal(err)
	}
	// 并发抢占同一条入站租约
	var wg sync.WaitGroup
	var winA, winB bool
	wg.Add(2)
	go func() {
		defer wg.Done()
		winA, _ = instA.claimInboundForWorker(ctx, dmEventID, now)
	}()
	go func() {
		defer wg.Done()
		winB, _ = instB.claimInboundForWorker(ctx, dmEventID, now)
	}()
	wg.Wait()
	if (winA && winB) || (!winA && !winB) {
		t.Fatalf("多端共享 PG 账本并发抢占必须且仅有一端成功：winA=%v winB=%v", winA, winB)
	}

	// 释放租约并验证两次重启 + 重复采集同一条消息不会重复入账或重复发送。
	winner := instA
	if winB {
		winner = instB
	}
	winner.releaseInboundForWorker(ctx, dmEventID, string(channel.InboundPendingReply), "", "", now)

	// 模拟已自动回复并确认回执
	if err := store.Continuity.MarkInboundReplied(ctx, dmEventID, "act-pg-1", now); err != nil {
		t.Fatal(err)
	}
	// 重启实例 instC 并重复采集同一条私信与一条评论
	instC := openPGApp()
	defer instC.Close(ctx)
	if res, err := instC.Ingest(ctx, evDM); err != nil || res.Inserted {
		t.Fatalf("重复采集同一条私信必须幂等去重：inserted=%v err=%v", res.Inserted, err)
	}
	gotRec, err := store.Continuity.GetInboundReply(ctx, dmEventID)
	if err != nil || gotRec.Status != channel.InboundRepliedAuto || gotRec.ActionID != "act-pg-1" {
		t.Fatalf("重启重复采集不得回退已回复状态：%+v %v", gotRec, err)
	}

	// 验证评论通知重复与手机已回/待核对在 PG 中持久化正常
	commentID := fmt.Sprintf("comment:%s:r201", oid)
	metaRead, _ := json.Marshal(map[string]any{
		"source": "bili-msgfeed", "recv_actor": selfID, "feed": "reply", "comment_type": 1,
		"oid": oid, "parent": "r201", "collect_mode": "poll", "post_baseline": "true",
		"read_status": "read", "remote_replied": "unknown", "cursor_snapshot": "reply:time=100,id=1->time=200,id=2",
	})
	evComment := event.Event{
		ID: commentID, DedupeKey: commentID, Source: "bilibili-comment", Channel: event.ChannelComment,
		ThreadID: "comment:" + oid, ActorID: peerID, ActorName: "评论观众", AddresseeID: selfID,
		ReplyTo: "r201", Kind: event.KindMessage, Text: "@肥鱼 评论待核对测试",
		Scope: event.ScopePublic, Payload: metaRead, OccurredAt: now.Add(-10 * time.Minute), ReceivedAt: now,
	}
	if _, err := instC.Ingest(ctx, evComment); err != nil {
		t.Fatal(err)
	}
	if err := instC.Room.Wait(ctx, evComment.ThreadID); err != nil {
		t.Fatal(err)
	}
	commentRec, err := store.Continuity.GetInboundReply(ctx, commentID)
	if err != nil || commentRec.Status != channel.InboundNeedsReview || commentRec.ReasonCode != "comment_remote_unverified" {
		t.Fatalf("PG 评论无出站证据应落盘为 needs_review：%+v %v", commentRec, err)
	}
	selections := make(chan error, 2)
	for _, actor := range []string{"手机", "网页"} {
		go func() {
			_, err := store.Continuity.ResolveInboundReply(ctx, commentID, channel.ResolveReply, actor, "明确选择回复", now)
			selections <- err
		}()
	}
	if firstErr, secondErr := <-selections, <-selections; (firstErr == nil) == (secondErr == nil) {
		t.Fatalf("PG 同一条待核对消息只能有一次选择成功：%v / %v", firstErr, secondErr)
	}

	// 验证两采集端共享 PostgreSQL 时交错写回：较晚完成的旧快照不能覆盖已提交连续水位或清除已知缺口。
	gapTarget := peerID + "-gap"
	newerCur := channel.CursorRecord{
		AccountID: selfID, Channel: event.ChannelDM, TargetKey: gapTarget,
		CursorSeq: "12", FrontierSeq: "15", PendingFromSeq: "14",
		GapReason: "dm_platform_no_backward_backfill", Initialized: true, UpdatedAt: now,
	}
	if err := store.Continuity.SaveCursor(ctx, newerCur); err != nil {
		t.Fatal(err)
	}
	staleCur := newerCur
	staleCur.CursorSeq, staleCur.FrontierSeq, staleCur.PendingFromSeq, staleCur.GapReason = "10", "10", "0", ""
	staleCur.UpdatedAt = now.Add(time.Second)
	if err := store.Continuity.SaveCursor(ctx, staleCur); err != nil {
		t.Fatal(err)
	}
	gotCur, foundCur, err := store.Continuity.LoadCursor(ctx, selfID, event.ChannelDM, gapTarget)
	if err != nil || !foundCur {
		t.Fatalf("读取 PG 水位失败：found=%v err=%v", foundCur, err)
	}
	if gotCur.CursorSeq != "12" || gotCur.FrontierSeq != "15" || gotCur.PendingFromSeq != "14" || gotCur.GapReason != "dm_platform_no_backward_backfill" {
		t.Fatalf("PG 迟到旧快照覆写了更靠前水位或清除了缺口：%+v", gotCur)
	}
	verifyDMGapProgress(t, ctx, store.Continuity, newerCur)
}

type blockingContinuityStore struct {
	channel.ContinuityStore
	entered chan struct{}
	resume  chan struct{}
	failErr error
}

func (s *blockingContinuityStore) UpsertInboundReply(ctx context.Context, rec channel.InboundReplyRecord) (channel.InboundReplyRecord, bool, error) {
	if s.entered != nil {
		select {
		case <-s.entered:
		default:
			close(s.entered)
		}
	}
	if s.resume != nil {
		select {
		case <-ctx.Done():
			return rec, false, ctx.Err()
		case <-s.resume:
		}
	}
	if s.failErr != nil {
		return rec, false, s.failErr
	}
	return s.ContinuityStore.UpsertInboundReply(ctx, rec)
}

func TestOfflineContinuityLedgerBlockedPreventsLLMAndSend(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clk := newSafeTestClock(time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC))
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	sender := &recordingSender{failMap: map[string]error{}}
	model := &countingReasoner{reply: "账本就绪后的回复"}

	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "1001", SelfName: "肥鱼", Backend: backend, Now: clk.Now,
		Reasoner: model, AutoApproveComment: true, ActionSender: sender,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())

	gate := &blockingContinuityStore{
		ContinuityStore: backend.Continuity,
		entered:         make(chan struct{}),
		resume:          make(chan struct{}),
	}
	a.Stores.Continuity = gate
	var unblock sync.Once
	defer unblock.Do(func() { close(gate.resume) })

	payload, _ := json.Marshal(event.CommentProvenance{
		Source: "bili-msgfeed", RecvActor: "1001", OID: "9001", Parent: "8801",
		Feed: "reply", CollectMode: "poll", PostBaseline: "true", ReadStatus: "unread",
		RemoteReplied: "false", CursorSnapshot: "100->120",
	})
	ev := event.Event{
		ID: "comment:9001:8801", DedupeKey: "comment:9001:8801",
		Source: "bilibili-comment", Channel: event.ChannelComment, ThreadID: "comment:9001",
		ActorID: "2001", AddresseeID: "1001", ReplyTo: "8801", Kind: event.KindMessage,
		Text: "肥鱼，账本阻塞时不能提前生成或发送？", Scope: event.ScopePublic, Salience: 1,
		Payload: payload, OccurredAt: clk.Now(), ReceivedAt: clk.Now(),
	}

	done := make(chan error, 1)
	go func() {
		_, err := a.Ingest(ctx, ev)
		done <- err
	}()
	select {
	case <-gate.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	if err := a.Room.Wait(ctx, ev.ThreadID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 0 || sender.CountByReplyTo(ev.ID) != 0 {
		t.Fatalf("UpsertInboundReply 阻塞期间假模型和假发送器必须均为 0 调用：llm=%d sent=%d", model.Calls(), sender.CountByReplyTo(ev.ID))
	}

	// 释放账本写入后，事件才进入场景并完成接续回复。
	unblock.Do(func() { close(gate.resume) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, ev.ThreadID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if model.Calls() == 0 || sender.CountByReplyTo(ev.ID) != 1 {
		t.Fatalf("账本写入释放后应正常接续生成并发送 1 次：llm=%d sent=%d", model.Calls(), sender.CountByReplyTo(ev.ID))
	}
}

func TestOfflineContinuityInterleavedCursorWritesInmem(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 16, 30, 0, 0, time.UTC)
	backend := inmem.New()
	rec := channel.CursorRecord{
		AccountID: "1001", Channel: event.ChannelDM, TargetKey: "2001",
		CursorSeq: "12", FrontierSeq: "15", PendingFromSeq: "14",
		GapReason: "dm_platform_no_backward_backfill", Initialized: true, UpdatedAt: now,
	}
	if err := backend.Continuity.SaveCursor(ctx, rec); err != nil {
		t.Fatal(err)
	}
	stale := rec
	stale.CursorSeq, stale.FrontierSeq, stale.PendingFromSeq, stale.GapReason = "10", "10", "0", ""
	stale.UpdatedAt = now.Add(time.Second)
	if err := backend.Continuity.SaveCursor(ctx, stale); err != nil {
		t.Fatal(err)
	}
	got, ok, err := backend.Continuity.LoadCursor(ctx, "1001", event.ChannelDM, "2001")
	if err != nil || !ok {
		t.Fatalf("读取内存水位失败：%v", err)
	}
	if got.CursorSeq != "12" || got.FrontierSeq != "15" || got.PendingFromSeq != "14" || got.GapReason != "dm_platform_no_backward_backfill" {
		t.Fatalf("内存存储迟到旧快照覆写了更靠前水位或清除了缺口：%+v", got)
	}
	verifyDMGapProgress(t, ctx, backend.Continuity, rec)
}

func verifyDMGapProgress(t *testing.T, ctx context.Context, store channel.ContinuityStore, prior channel.CursorRecord) {
	t.Helper()
	next := prior
	next.PendingFromSeq = "13"
	next.GapReason = "dm_message_pagination_incomplete"
	next.UpdatedAt = prior.UpdatedAt.Add(2 * time.Second)
	if err := store.SaveCursor(ctx, next); err != nil {
		t.Fatal(err)
	}
	prior.UpdatedAt = next.UpdatedAt.Add(time.Second)
	if err := store.SaveCursor(ctx, prior); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.LoadCursor(ctx, next.AccountID, next.Channel, next.TargetKey)
	if err != nil || !found || got.PendingFromSeq != next.PendingFromSeq || got.GapReason != next.GapReason {
		t.Fatalf("旧写入不能覆盖已保存的历史翻页进度：%+v %v", got, err)
	}
}

func (a *App) DispatcherPolicyForTest() action.Authorizer {
	return allowAllAuthorizer{}
}

type allowAllAuthorizer struct{}

func (allowAllAuthorizer) Authorize(context.Context, action.Action) (action.Decision, error) {
	return action.Decision{Allowed: true, Code: "test_auto", Reason: "测试自动放行"}, nil
}

func findRepoPersonaDir(t *testing.T) string {
	t.Helper()
	candidates := []string{"../../personas/dafeiyu", "../personas/dafeiyu", "personas/dafeiyu"}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			return p
		}
	}
	dir := t.TempDir()
	files := map[string]string{
		"meta.yaml":  "name: 测试鱼\nversion: v-test\nchannels: [live, comment, dm, qq_private, qq_group]\n",
		"soul.md":    "一条用于隔离集成测试的合成肥鱼。\n",
		"rules.md":   "不编造未验证事实；尊重隐私边界。\n",
		"samples.md": "收到啦，先记下来。\n",
		"context.md": "## live\n简短自然。\n## comment\n礼貌回应。\n## dm\n一对一耐心。\n## qq_private\n自然私聊。\n## qq_group\n自然群聊。\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("写入合成人格文件 %s 失败：%v", name, err)
		}
	}
	return dir
}
