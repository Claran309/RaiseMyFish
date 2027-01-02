package bilibili

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/bili"
	"RaiseMyFish/internal/collector/dm"
	"RaiseMyFish/internal/collector/msgfeed"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	oldevent "RaiseMyFish/internal/event"
	"context"
	"encoding/json"
	"fmt"
	"go.uber.org/zap"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRichDMThroughClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/x/web-interface/nav":
			fmt.Fprint(w, `{"code":0,"data":{"wbi_img":{"img_url":"https://img.example/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png","sub_url":"https://img.example/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.png"}}}`)
		case "/session_svr/v1/session_svr/get_sessions":
			fmt.Fprint(w, `{"code":0,"data":{"session_list":[{"talker_id":2,"last_msg":{"msg_key":4,"sender_uid":2,"msg_type":5,"content":"123"}}]}}`)
		default:
			fmt.Fprint(w, `{"code":0,"data":{"messages":[{"msg_key":900719925474099312345,"sender_uid":2,"msg_type":7,"content":"{\"title\":\"样例\",\"cover\":\"https://img.example/a\"}"},{"msg_key":4,"sender_uid":2,"msg_type":5,"content":"123"},{"msg_key":5,"sender_uid":2,"msg_type":2,"content":"{\"url\":\"https://img.example/b\"}"}]}}`)
		}
	}))
	defer srv.Close()
	client, err := bili.New(bili.Options{Client: inboundHTTP(time.Second), Cookie: "SESSDATA=test", SelfMID: "1", APIRoot: srv.URL, VCRoot: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := dm.NewBiliFetcher(client, "1", 10).Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	if len(batch.Messages) != 3 || len(batch.Messages[2].Images) != 1 || batch.Messages[2].Text != "[图片]" {
		t.Fatal(batch.Messages)
	}
	card, recall := batch.Messages[0], batch.Messages[1]
	if card.ID != "900719925474099312345" || card.Text != "[视频分享] 样例" || len(card.Images) != 1 || recall.Text != "[消息已撤回]" || recall.PostBaseline {
		t.Fatal(batch.Messages)
	}
}

func TestRichDMSystemTipDoesNotTriggerReplyOrPolluteOutbound(t *testing.T) {
	now := time.Now().UTC().Unix()
	round := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/x/web-interface/nav":
			fmt.Fprint(w, `{"code":0,"data":{"wbi_img":{"img_url":"https://img.example/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png","sub_url":"https://img.example/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.png"}}}`)
		case "/session_svr/v1/session_svr/get_sessions":
			if round == 1 {
				fmt.Fprintf(w, `{"code":0,"data":{"session_list":[{"talker_id":2,"max_seqno":9,"ack_seqno":9,"unread_count":0,"last_msg":{"msg_key":9,"msg_seqno":9,"sender_uid":2,"msg_type":1,"content":"{\"content\":\"历史基线\"}","timestamp":%d}}]}}`, now-60)
				return
			}
			fmt.Fprintf(w, `{"code":0,"data":{"session_list":[{"talker_id":2,"max_seqno":12,"ack_seqno":9,"unread_count":1,"last_msg":{"msg_key":10,"msg_seqno":10,"sender_uid":2,"msg_type":1,"content":"{\"content\":\"在吗\"}","timestamp":%d}}]}}`, now)
		default:
			if round == 1 {
				fmt.Fprintf(w, `{"code":0,"data":{"messages":[{"msg_key":9,"msg_seqno":9,"sender_uid":2,"msg_type":1,"content":"{\"content\":\"历史基线\"}","timestamp":%d}]}}`, now-60)
				return
			}
			fmt.Fprintf(w, `{"code":0,"data":{"messages":[
				{"msg_key":12,"msg_seqno":12,"sender_uid":1,"msg_type":18,"content":"{\"text\":\"系统提示-自己\"}","timestamp":%d},
				{"msg_key":11,"msg_seqno":11,"sender_uid":0,"msg_type":18,"content":"{\"text\":\"系统提示-零号\"}","timestamp":%d},
				{"msg_key":10,"msg_seqno":10,"sender_uid":2,"msg_type":1,"content":"{\"content\":\"在吗\"}","timestamp":%d}
			]}}`, now+2, now+1, now)
		}
	}))
	defer srv.Close()
	client, err := bili.New(bili.Options{Client: inboundHTTP(time.Second), Cookie: "SESSDATA=test", SelfMID: "1", APIRoot: srv.URL, VCRoot: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	fetcher := dm.NewBiliFetcher(client, "1", 10)
	baseBatch, err := fetcher.Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if baseBatch.Commit != nil {
		if err := baseBatch.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	baseBatch.Close()

	round = 2
	batch, err := fetcher.Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	if len(batch.SelfOutbounds) != 0 {
		t.Fatalf("系统提示不应污染 selfOutbounds：%#v", batch.SelfOutbounds)
	}
	if len(batch.Messages) != 1 {
		t.Fatalf("只应保留对端真实私信，实际 %d 条：%#v", len(batch.Messages), batch.Messages)
	}
	msg := batch.Messages[0]
	if msg.ID != "10" || msg.Text != "在吗" || !msg.PostBaseline || msg.RemoteReplied != "false" || msg.RemoteOutboundID != "" {
		t.Fatalf("对端真实私信状态异常：%#v", msg)
	}
}

func TestDMVerifyInboundReplyRichMedia(t *testing.T) {
	ts := time.Unix(1700000100, 0).UTC()
	var withLaterReply bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/x/web-interface/nav":
			fmt.Fprint(w, `{"code":0,"data":{"isLogin":true,"mid":1,"wbi_img":{"img_url":"https://img.example/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png","sub_url":"https://img.example/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.png"}}}`)
		case "/svr_sync/v1/svr_sync/fetch_session_msgs":
			if withLaterReply {
				fmt.Fprintf(w, `{"code":0,"data":{"messages":[
					{"msg_key":78,"msg_seqno":11,"sender_uid":1,"msg_type":1,"content":"{\"content\":\"收到啦\"}","timestamp":%d},
					{"msg_key":77,"msg_seqno":10,"sender_uid":2,"msg_type":7,"content":"{\"title\":\"样例视频\",\"cover\":\"https://img.example/a\"}","timestamp":%d}
				]}}`, ts.Unix()+5, ts.Unix())
				return
			}
			fmt.Fprintf(w, `{"code":0,"data":{"messages":[
				{"msg_key":79,"msg_seqno":12,"sender_uid":2,"msg_type":5,"content":"77","timestamp":%d},
				{"msg_key":77,"msg_seqno":10,"sender_uid":2,"msg_type":7,"content":"{\"title\":\"样例视频\",\"cover\":\"https://img.example/a\"}","timestamp":%d}
			]}}`, ts.Unix()+10, ts.Unix())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, err := bili.New(bili.Options{Client: inboundHTTP(time.Second), Cookie: "SESSDATA=test", SelfMID: "1", APIRoot: srv.URL, VCRoot: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	adapter := &DM{client: client, selfID: "1", log: zap.NewNop()}
	cardPayload, _ := json.Marshal(map[string]any{
		"msg_seqno":      "10",
		"collect_source": event.DMCollectSourceSessionMsgs,
		"time_trust":     event.DMTimeTrustPlatform,
	})
	cardEvent := event.Event{
		ID:          "dm:1:2:77",
		Channel:     event.ChannelDM,
		ThreadID:    "1:2",
		Kind:        event.KindMessage,
		ActorID:     "2",
		AddresseeID: "1",
		Text:        "[视频分享] 样例视频",
		Payload:     cardPayload,
		OccurredAt:  ts,
	}
	replied, outKey := adapter.VerifyInboundReply(t.Context(), cardEvent)
	if replied != "false" || outKey != "" {
		t.Fatalf("未回复卡片应核验为 false，实际 replied=%q key=%q", replied, outKey)
	}
	recallPayload, _ := json.Marshal(map[string]any{
		"msg_seqno":      "12",
		"collect_source": event.DMCollectSourceSessionMsgs,
		"time_trust":     event.DMTimeTrustPlatform,
	})
	recallEvent := cardEvent
	recallEvent.ID = "dm:1:2:79"
	recallEvent.Text = "[消息已撤回]"
	recallEvent.Payload = recallPayload
	recallEvent.OccurredAt = ts.Add(10 * time.Second)
	if r, k := adapter.VerifyInboundReply(t.Context(), recallEvent); r != "unknown" || k != "" {
		t.Fatalf("撤回类历史消息核验应保持 unknown，实际 replied=%q key=%q", r, k)
	}
	withLaterReply = true
	replied, outKey = adapter.VerifyInboundReply(t.Context(), cardEvent)
	if replied != "true" || outKey != "78" {
		t.Fatalf("已回复卡片应核验为 true/78，实际 replied=%q key=%q", replied, outKey)
	}
}

type commentSink struct{ events []event.Event }

func (s *commentSink) Ingest(_ context.Context, e event.Event) (event.AppendResult, error) {
	s.events = append(s.events, e)
	return event.AppendResult{}, nil
}

func TestDualComments(t *testing.T) {
	for _, gap := range []bool{false, true} {
		t.Run(fmt.Sprintf("gap=%t", gap), func(t *testing.T) { testDualComments(t, gap) })
	}
}

func testDualComments(t *testing.T, gap bool) {
	baseline := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	ctx := t.Context()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/x/web-interface/nav":
			fmt.Fprint(w, `{"code":0,"data":{"isLogin":true,"mid":1,"wbi_img":{"img_url":"https://img.example/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png","sub_url":"https://img.example/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.png"}}}`)
		case "/x/msgfeed/reply", "/x/msgfeed/at":
			fmt.Fprintf(w, `{"code":0,"data":{"last_view_at":100,"cursor":{"is_end":%t},"items":[{"id":55,"user":{"mid":2},"reply_time":%d,"item":{"type":"reply","subject_id":9,"source_id":4,"root_id":3,"business_id":1,"source_content":"同意","title":"主题甲","target_reply_content":"前情"}}]}}`, !gap, baseline.Unix()+1)
		case "/x/space/wbi/arc/search":
			fmt.Fprint(w, `{"code":0,"data":{"page":{"count":1},"list":{"vlist":[{"aid":9}]}}}`)
		case "/x/polymer/web-dynamic/v1/feed/space":
			fmt.Fprint(w, `{"code":0,"data":{"items":[]}}`)
		case "/x/v2/reply":
			fmt.Fprintf(w, `{"code":0,"data":{"page":{"count":2},"replies":[{"rpid":5,"mid":2,"ctime":%d,"content":{"message":"仅列表"}},{"rpid":4,"mid":2,"ctime":%d,"content":{"message":"同意"}}]}}`, baseline.Unix()+2, baseline.Unix()+1)
		default:
			fmt.Fprint(w, `{"code":0,"data":{"replies":[]}}`)
		}
	}))
	defer srv.Close()
	t.Setenv("TEST_BILI_COMMENT", "SESSDATA=test; bili_jct=test")
	store := inmem.New().Continuity
	// 旧版已启用作品采集，通知游标仍为空或本轮出现分页缺口。
	for _, key := range []string{"assets:baseline", "asset:1:9"} {
		if err := store.SaveCursor(ctx, channel.CursorRecord{AccountID: "1", Channel: event.ChannelComment, TargetKey: key, Initialized: true, CursorTime: &baseline, UpdatedAt: baseline}); err != nil {
			t.Fatal(err)
		}
	}
	if gap {
		if err := (&MsgfeedCursorStoreAdapter{Store: store}).Save("1", msgfeed.Cursor{Initialized: true, ReplyTime: 100, AtTime: 100}); err != nil {
			t.Fatal(err)
		}
	}
	ch, err := NewComment(CommentOptions{SelfID: "1", CookieEnv: "TEST_BILI_COMMENT", APIRoot: srv.URL, Continuity: store, OwnedAssets: true, IdentityID: "fish"}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	sink := &commentSink{}
	seen := map[string]bool{}
	for range 2 {
		if err := ch.pollComments(ctx, sink, seen); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.events) != 2 || sink.events[0].ID != "comment:9:4" || !strings.Contains(sink.events[0].Text, "前情") || sink.events[1].Text != "仅列表" {
		t.Fatal(sink.events)
	}
	if gap {
		cur, err := (&MsgfeedCursorStoreAdapter{Store: store}).Load("1")
		if err != nil || cur.ReplyGapReason == "" {
			t.Fatalf("未触发分页缺口 %v", err)
		}
	}
	var meta map[string]any
	if json.Unmarshal(sink.events[0].Payload, &meta) != nil || meta["parent"] != "4" || meta["topic_title"] != "主题甲" || meta["post_baseline"] != "true" || meta["has_gap"] == "true" {
		t.Fatal(meta)
	}
}

func TestFreezeCommentMedia(t *testing.T) {
	for _, feed := range []string{"at", "reply"} {
		for _, tc := range []struct {
			text, pics string
			want       int
		}{{"", "[\"https://example.test/a\"]", 1}, {"图文", `[{"img_src":"https://example.test/a"}]`, 1}, {"无图", "[]", 0}, {"父帖图", `["http://example.test/b"]`, 0}} {
			t.Run(feed+tc.text, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/x/web-interface/nav":
						fmt.Fprint(w, `{"code":0,"data":{"isLogin":true,"mid":1}}`)
					case "/x/msgfeed/" + feed:
						fmt.Fprintf(w, `{"code":0,"data":{"last_view_at":100,"cursor":{"is_end":true},"items":[{"id":55,"user":{"mid":2},"at_time":110,"reply_time":110,"item":{"type":"reply","subject_id":9,"source_id":4,"root_id":3,"business_id":1,"source_content":%q,"pictures":%s,"cover":"https://example.test/parent"}}]}}`, tc.text, tc.pics)
					default:
						fmt.Fprint(w, `{"code":0,"data":{"cursor":{"is_end":true},"items":[]}}`)
					}
				}))
				defer srv.Close()
				t.Setenv("TEST_MEDIA", "SESSDATA=test; bili_jct=test")
				store := inmem.New().Continuity
				if err := (&MsgfeedCursorStoreAdapter{Store: store}).Save("1", msgfeed.Cursor{Initialized: true, ReplyTime: 100, AtTime: 100}); err != nil {
					t.Fatal(err)
				}
				ch, err := NewComment(CommentOptions{SelfID: "1", CookieEnv: "TEST_MEDIA", APIRoot: srv.URL, Continuity: store, IdentityID: "fish"}, zap.NewNop())
				if err != nil {
					t.Fatal(err)
				}
				sink := &commentSink{}
				if err := ch.collector.Poll(t.Context(), func(ctx context.Context, old oldevent.Event) error {
					_, err := sink.Ingest(ctx, mapCommentEvent(old, "1", ""))
					return err
				}); err != nil || len(sink.events) != 1 {
					t.Fatal(err, len(sink.events))
				}
				var meta struct {
					Pics []string
					Feed string
				}
				if json.Unmarshal(sink.events[0].Payload, &meta) != nil || meta.Feed != feed || len(meta.Pics) != tc.want || tc.want == 1 && meta.Pics[0] != "https://example.test/a" {
					t.Error(meta)
				}
			})
		}
	}
}
