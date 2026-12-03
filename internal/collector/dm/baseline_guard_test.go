package dm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/bili"
	"RaiseMyFish/internal/event"
	"go.uber.org/zap"
)

type stubDMAPI struct {
	mu       sync.Mutex
	sessions []map[string]any
	messages map[string][]map[string]any
	failMsg  map[string]int
}

func (s *stubDMAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/x/web-interface/nav":
			_, _ = w.Write([]byte(`{"code":0,"data":{"isLogin":true,"mid":1001,"wbi_img":{"img_url":"https://i0.hdslb.com/bfs/wbi/7cd084941338484aae1ad9425b84077c.png","sub_url":"https://i0.hdslb.com/bfs/wbi/4932caff0ff746eab6f01bf08b70ac45.png"}}}`))
		case "/session_svr/v1/session_svr/get_sessions":
			s.mu.Lock()
			list := append([]map[string]any(nil), s.sessions...)
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"session_list": list, "has_more": 0},
			})
		case "/svr_sync/v1/svr_sync/fetch_session_msgs":
			peer := r.URL.Query().Get("talker_id")
			s.mu.Lock()
			code := s.failMsg[peer]
			msgs := append([]map[string]any(nil), s.messages[peer]...)
			s.mu.Unlock()
			if code > 0 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"code":-404}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"messages": msgs, "has_more": 0},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestBiliFetcherBaselineLostCursorSwitchReadAndFallbackSeparation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 14, 0, 0, 0, time.UTC)
	api := &stubDMAPI{
		sessions: []map[string]any{
			{
				"talker_id":    2001,
				"max_seqno":    10,
				"ack_seqno":    9,
				"unread_count": 1,
				"last_msg": map[string]any{
					"msg_key": 5001, "msg_seqno": 10, "msg_type": 1, "sender_uid": 2001,
					"content": `{"content":"首轮1分钟前的历史消息"}`, "timestamp": now.Add(-time.Minute).Unix(),
				},
			},
		},
		messages: map[string][]map[string]any{
			"2001": {
				{
					"msg_key": 5001, "msg_seqno": 10, "msg_type": 1, "sender_uid": 2001,
					"content": `{"content":"首轮1分钟前的历史消息"}`, "timestamp": now.Add(-time.Minute).Unix(),
				},
			},
		},
		failMsg: map[string]int{},
	}
	srv := api.server(t)
	defer srv.Close()

	client, err := bili.New(bili.Options{
		Cookie:  "SESSDATA=s; bili_jct=c; buvid3=b; DedeUserID=1001",
		SelfMID: "1001", APIRoot: srv.URL, VCRoot: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	cursorPath := filepath.Join(t.TempDir(), "dm-cursors.json")
	store, err := NewFileCursorStore(cursorPath)
	if err != nil {
		t.Fatal(err)
	}
	curNow := now
	fetcher := NewBiliFetcher(client, "1001", 20)
	fetcher.Cursors = store
	fetcher.Now = func() time.Time { return curNow }

	// 1. 首次同步：即使消息只有 1 分钟前且未读，也只能建立基线/写历史，PostBaseline 必须为 false。
	b1, err := fetcher.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(b1.Messages) != 1 || b1.Messages[0].PostBaseline || b1.Messages[0].CollectMode != "backfill" {
		t.Fatalf("首次同步必须只记历史并建基线：%+v", b1.Messages)
	}
	if b1.Commit == nil {
		t.Fatal("首次同步必须产出 Commit 以落盘基线")
	}
	if err := b1.Commit(); err != nil {
		t.Fatal(err)
	}
	b1.Close()

	// 2. 基线建立后：同一会话来一条未读新消息（seqno=11）、一条已知已读（unread_count=0）、一条缺时间戳、一条摘要降级。
	curNow = now.Add(30 * time.Second)
	api.mu.Lock()
	api.sessions = []map[string]any{
		{
			"talker_id": 2001, "max_seqno": 11, "ack_seqno": 10, "unread_count": 1,
			"last_msg": map[string]any{
				"msg_key": 5002, "msg_seqno": 11, "msg_type": 1, "sender_uid": 2001,
				"content": `{"content":"基线后的新私信"}`, "timestamp": now.Add(20 * time.Second).Unix(),
			},
		},
		{
			"talker_id": 2002, "max_seqno": 5, "unread_count": 0,
			"last_msg": map[string]any{
				"msg_key": 6001, "msg_seqno": 5, "msg_type": 1, "sender_uid": 2002,
				"content": `{"content":"已读的新会话消息"}`, "timestamp": now.Add(25 * time.Second).Unix(),
			},
		},
		{
			"talker_id": 2003, "max_seqno": 3, "unread_count": 1,
			"last_msg": map[string]any{
				"msg_key": 7001, "msg_seqno": 3, "msg_type": 1, "sender_uid": 2003,
				"content": `{"content":"缺时间戳的新消息"}`, "timestamp": 0,
			},
		},
		{
			"talker_id": 2004, "max_seqno": 8, "unread_count": 1,
			"last_msg": map[string]any{
				"msg_key": 8001, "msg_seqno": 8, "msg_type": 1, "sender_uid": 2004,
				"content": `{"content":"详情404降级摘要"}`, "timestamp": now.Add(25 * time.Second).Unix(),
			},
		},
		{
			"talker_id": 2005, "max_seqno": 1, "ack_seqno": 0, "unread_count": 1,
			"last_msg": map[string]any{
				"msg_key": 9001, "msg_seqno": 1, "msg_type": 1, "sender_uid": 2005,
				"content": `{"content":"基线后的全新陌生人私信"}`, "timestamp": now.Add(26 * time.Second).Unix(),
			},
		},
		{
			"talker_id": 2006, "max_seqno": 1, "unread_count": 1,
			"last_msg": map[string]any{
				"msg_key": 9101, "msg_seqno": 1, "msg_type": 1, "sender_uid": 2006,
				"content": `{"content":"早于基线才翻出来的老会话"}`, "timestamp": now.Add(-10 * time.Second).Unix(),
			},
		},
	}
	api.messages["2001"] = append(api.messages["2001"], map[string]any{
		"msg_key": 5002, "msg_seqno": 11, "msg_type": 1, "sender_uid": 2001,
		"content": `{"content":"基线后的新私信"}`, "timestamp": now.Add(20 * time.Second).Unix(),
	})
	api.messages["2002"] = []map[string]any{{
		"msg_key": 6001, "msg_seqno": 5, "msg_type": 1, "sender_uid": 2002,
		"content": `{"content":"已读的新会话消息"}`, "timestamp": now.Add(25 * time.Second).Unix(),
	}}
	api.messages["2003"] = []map[string]any{{
		"msg_key": 7001, "msg_seqno": 3, "msg_type": 1, "sender_uid": 2003,
		"content": `{"content":"缺时间戳的新消息"}`, "timestamp": 0,
	}}
	api.failMsg["2004"] = http.StatusNotFound
	api.messages["2005"] = []map[string]any{{
		"msg_key": 9001, "msg_seqno": 1, "msg_type": 1, "sender_uid": 2005,
		"content": `{"content":"基线后的全新陌生人私信"}`, "timestamp": now.Add(26 * time.Second).Unix(),
	}}
	api.messages["2006"] = []map[string]any{{
		"msg_key": 9101, "msg_seqno": 1, "msg_type": 1, "sender_uid": 2006,
		"content": `{"content":"早于基线才翻出来的老会话"}`, "timestamp": now.Add(-10 * time.Second).Unix(),
	}}
	api.mu.Unlock()

	b2, err := fetcher.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Message{}
	for _, m := range b2.Messages {
		byID[m.ID] = m
	}
	if m := byID["5002"]; !m.PostBaseline || m.CollectMode != "poll" || m.SourceKind != "session_msgs" || m.AlreadyRead {
		t.Fatalf("老会话基线后新私信应具备回复资格：%+v", m)
	}
	if m := byID["6001"]; !m.PostBaseline || !m.AlreadyRead || !m.OfflineResumed || m.RemoteReplied != "false" {
		t.Fatalf("基线后的已读新会话在核对完整且未发现后续出站时应接续：%+v", m)
	}
	if m := byID["7001"]; m.PostBaseline || !m.At.IsZero() {
		t.Fatalf("缺时间戳私信必须保持零时间且禁止 PostBaseline：%+v", m)
	}
	if m := byID["8001"]; m.PostBaseline || m.CollectMode != "session_summary" || m.SourceKind != "session_summary" {
		t.Fatalf("详情失败降级会话摘要必须标为 session_summary 且禁止 PostBaseline：%+v", m)
	}
	if m := byID["9001"]; !m.PostBaseline || m.CollectMode != "poll" {
		t.Fatalf("基线后严格晚于 baselineAt 的全新未读会话应允许回复：%+v", m)
	}
	if m := byID["9101"]; m.PostBaseline || m.CollectMode != "backfill" {
		t.Fatalf("早于基线的新翻出老会话必须只记历史：%+v", m)
	}
	if b2.Commit != nil {
		if err := b2.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	b2.Close()

	// 3. 游标文件丢失/损坏后重启：必须回到首次建基线模式，绝不能把既有消息当成基线后新入站。
	if err := os.WriteFile(cursorPath, []byte("{corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	restarted := NewBiliFetcher(client, "1001", 20)
	restarted.Cursors = store
	restarted.Now = func() time.Time { return curNow.Add(10 * time.Second) }
	b3, err := restarted.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range b3.Messages {
		if m.PostBaseline {
			t.Fatalf("游标损坏重启后绝不能产出 PostBaseline 消息：%+v", m)
		}
	}
	b3.Close()

	// 4. 换号（切换到未建基线账号 2000）：首轮必须只建基线，绝不复用 1001 的基线。
	clientB, err := bili.New(bili.Options{
		Cookie:  "SESSDATA=s2; bili_jct=c2; buvid3=b2; DedeUserID=2000",
		SelfMID: "2000", APIRoot: srv.URL, VCRoot: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	switched := NewBiliFetcher(clientB, "2000", 20)
	switched.Cursors = store
	switched.Now = func() time.Time { return curNow.Add(20 * time.Second) }
	b4, err := switched.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range b4.Messages {
		if m.PostBaseline {
			t.Fatalf("换号首轮绝不能产出 PostBaseline 消息：%+v", m)
		}
	}
	b4.Close()
}

func TestCollectorToEventPreservesMissingTimeAndProvenanceMeta(t *testing.T) {
	now := time.Date(2026, 11, 29, 14, 10, 0, 0, time.UTC)
	c, err := New(&fakeFetcher{}, Options{
		Interval: 10 * time.Second,
		Now:      func() time.Time { return now },
		Log:      zap.NewNop(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ev, _, ok := c.toEvent(Message{
		ID: "9901", PeerID: "3001", Text: "缺时间戳消息",
		At: time.Time{}, CollectMode: "poll", SourceKind: "session_msgs", PostBaseline: true,
	}, now, "1001")
	if !ok {
		t.Fatal("缺时间戳历史私信应正常转为历史事件")
	}
	if !ev.At.IsZero() {
		t.Fatalf("缺时间戳私信严禁用采集时刻替代：At=%v", ev.At)
	}
	var meta map[string]string
	if err := json.Unmarshal(ev.Meta, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["time_trust"] != "missing" || meta["post_baseline"] != "false" || meta[event.MetaRecvActor] != "1001" {
		t.Fatalf("缺时间戳元数据不正确：%v", meta)
	}
}

// TestBiliFetcherUnreadCountWithoutAckSeqnoRemainsUnknown 验证 Codex 独立复验场景：
// 平台仅返回 unread_count=1 且缺少 ack_seqno、会话详情存在两条近期增量消息时，
// 无法将未读计数绑定到单条消息，两条均须标记 read_status=unknown 且禁止 PostBaseline 自动回复。
func TestBiliFetcherUnreadCountWithoutAckSeqnoRemainsUnknown(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 14, 30, 0, 0, time.UTC)
	api := &stubDMAPI{
		sessions: []map[string]any{
			{
				"talker_id": 3001, "max_seqno": 10, "ack_seqno": 10, "unread_count": 0,
				"last_msg": map[string]any{
					"msg_key": 10010, "msg_seqno": 10, "msg_type": 1, "sender_uid": 3001,
					"content": `{"content":"基线消息"}`, "timestamp": now.Add(-2 * time.Minute).Unix(),
				},
			},
		},
		messages: map[string][]map[string]any{
			"3001": {{
				"msg_key": 10010, "msg_seqno": 10, "msg_type": 1, "sender_uid": 3001,
				"content": `{"content":"基线消息"}`, "timestamp": now.Add(-2 * time.Minute).Unix(),
			}},
		},
		failMsg: map[string]int{},
	}
	srv := api.server(t)
	defer srv.Close()

	client, err := bili.New(bili.Options{
		Cookie: "SESSDATA=s; bili_jct=c; buvid3=b; DedeUserID=1001", SelfMID: "1001",
		APIRoot: srv.URL, VCRoot: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewFileCursorStore(filepath.Join(t.TempDir(), "dm-cursors.json"))
	if err != nil {
		t.Fatal(err)
	}
	curNow := now
	fetcher := NewBiliFetcher(client, "1001", 20)
	fetcher.Cursors = store
	fetcher.Now = func() time.Time { return curNow }

	// 第一轮建立基线。
	b1, err := fetcher.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := b1.Commit(); err != nil {
		t.Fatal(err)
	}
	b1.Close()

	// 第二轮：会话仅有 unread_count=1、缺 ack_seqno，详情有 2 条新消息（seqno=11, 12）。
	curNow = now.Add(30 * time.Second)
	api.mu.Lock()
	api.sessions = []map[string]any{{
		"talker_id": 3001, "max_seqno": 12, "unread_count": 1,
		"last_msg": map[string]any{
			"msg_key": 10012, "msg_seqno": 12, "msg_type": 1, "sender_uid": 3001,
			"content": `{"content":"第二条增量"}`, "timestamp": now.Add(25 * time.Second).Unix(),
		},
	}}
	api.messages["3001"] = append(api.messages["3001"],
		map[string]any{
			"msg_key": 10011, "msg_seqno": 11, "msg_type": 1, "sender_uid": 3001,
			"content": `{"content":"第一条增量"}`, "timestamp": now.Add(20 * time.Second).Unix(),
		},
		map[string]any{
			"msg_key": 10012, "msg_seqno": 12, "msg_type": 1, "sender_uid": 3001,
			"content": `{"content":"第二条增量"}`, "timestamp": now.Add(25 * time.Second).Unix(),
		},
	)
	api.mu.Unlock()

	b2, err := fetcher.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer b2.Close()
	if len(b2.Messages) != 2 {
		t.Fatalf("期望保留 2 条历史消息，实际 %d", len(b2.Messages))
	}
	c, err := New(&fakeFetcher{}, Options{
		Interval: 10 * time.Second, Now: func() time.Time { return curNow }, Log: zap.NewNop(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range b2.Messages {
		if m.ReadStatus != ReadStatusUnknown || m.PostBaseline || m.CollectMode != "backfill" {
			t.Fatalf("缺 ack_seqno 且仅会话级未读计数时必须标为 unknown 且禁止自动回复：%+v", m)
		}
		ev, _, ok := c.toEvent(m, curNow, "1001")
		if !ok {
			t.Fatalf("未知已读消息应保留历史事件：%+v", m)
		}
		var meta map[string]string
		if err := json.Unmarshal(ev.Meta, &meta); err != nil {
			t.Fatal(err)
		}
		if meta["read_status"] != ReadStatusUnknown || meta["already_read"] != "unknown" || meta["post_baseline"] != "false" {
			t.Fatalf("未知已读事件元数据必须保留 unknown 且禁止 post_baseline：%v", meta)
		}
	}
	if b2.Commit != nil {
		if err := b2.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	// 第三轮：平台返回明确水位 ack_seqno=12 与新消息 seqno=13（unread_count=1），可确认单条未读。
	curNow = now.Add(60 * time.Second)
	api.mu.Lock()
	api.sessions = []map[string]any{{
		"talker_id": 3001, "max_seqno": 13, "ack_seqno": 12, "unread_count": 1,
		"last_msg": map[string]any{
			"msg_key": 10013, "msg_seqno": 13, "msg_type": 1, "sender_uid": 3001,
			"content": `{"content":"带水位的明确未读新消息"}`, "timestamp": now.Add(55 * time.Second).Unix(),
		},
	}}
	api.messages["3001"] = append(api.messages["3001"], map[string]any{
		"msg_key": 10013, "msg_seqno": 13, "msg_type": 1, "sender_uid": 3001,
		"content": `{"content":"带水位的明确未读新消息"}`, "timestamp": now.Add(55 * time.Second).Unix(),
	})
	api.mu.Unlock()

	b3, err := fetcher.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer b3.Close()
	if len(b3.Messages) != 1 || b3.Messages[0].ID != "10013" || b3.Messages[0].ReadStatus != ReadStatusUnread || !b3.Messages[0].PostBaseline || b3.Messages[0].CollectMode != "poll" {
		t.Fatalf("具备明确 ack_seqno 的新消息应标为可确认未读并允许回复：%+v", b3.Messages)
	}
	ev3, _, ok := c.toEvent(b3.Messages[0], curNow, "1001")
	if !ok {
		t.Fatal("明确未读新消息转换事件失败")
	}
	var meta3 map[string]string
	if err := json.Unmarshal(ev3.Meta, &meta3); err != nil {
		t.Fatal(err)
	}
	if meta3["read_status"] != ReadStatusUnread || meta3["already_read"] != "false" || meta3["post_baseline"] != "true" {
		t.Fatalf("明确未读事件元数据不正确：%v", meta3)
	}
}
