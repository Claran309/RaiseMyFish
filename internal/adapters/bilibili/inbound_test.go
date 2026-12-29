package bilibili

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/bili"
	"RaiseMyFish/internal/collector/dm"
	"RaiseMyFish/internal/core/event"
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

type commentSink struct{ events []event.Event }

func (s *commentSink) Ingest(_ context.Context, e event.Event) (event.AppendResult, error) {
	s.events = append(s.events, e)
	return event.AppendResult{}, nil
}

func TestDualComments(t *testing.T) {
	ctx := t.Context()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/x/web-interface/nav":
			fmt.Fprint(w, `{"code":0,"data":{"isLogin":true,"mid":1,"wbi_img":{"img_url":"https://img.example/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png","sub_url":"https://img.example/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.png"}}}`)
		case "/x/msgfeed/reply", "/x/msgfeed/at":
			fmt.Fprint(w, `{"code":0,"data":{"last_view_at":100,"cursor":{"is_end":true},"items":[{"id":55,"user":{"mid":2},"reply_time":101,"item":{"type":"reply","subject_id":9,"source_id":4,"root_id":3,"business_id":1,"source_content":"同意","title":"主题甲","target_reply_content":"前情"}}]}}`)
		case "/x/space/wbi/arc/search":
			fmt.Fprint(w, `{"code":0,"data":{"page":{"count":1},"list":{"vlist":[{"aid":9}]}}}`)
		case "/x/polymer/web-dynamic/v1/feed/space":
			fmt.Fprint(w, `{"code":0,"data":{"items":[]}}`)
		case "/x/v2/reply":
			fmt.Fprintf(w, `{"code":0,"data":{"page":{"count":2},"replies":[{"rpid":5,"mid":2,"ctime":%d,"content":{"message":"仅列表"}},{"rpid":4,"mid":2,"ctime":%d,"content":{"message":"同意"}}]}}`, time.Now().Unix()+2, time.Now().Unix()+1)
		default:
			fmt.Fprint(w, `{"code":0,"data":{"replies":[]}}`)
		}
	}))
	defer srv.Close()
	t.Setenv("TEST_BILI_COMMENT", "SESSDATA=test; bili_jct=test")
	ch, err := NewComment(CommentOptions{SelfID: "1", CookieEnv: "TEST_BILI_COMMENT", APIRoot: srv.URL, Continuity: inmem.New().Continuity, OwnedAssets: true, IdentityID: "fish"}, zap.NewNop())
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
	var meta map[string]any
	if json.Unmarshal(sink.events[0].Payload, &meta) != nil || meta["parent"] != "4" || meta["topic_title"] != "主题甲" {
		t.Fatal(meta)
	}
}
