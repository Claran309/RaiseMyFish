package qq

import (
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type quoteSink struct{ original, got event.Event }

func (s *quoteSink) Ingest(_ context.Context, e event.Event) (event.AppendResult, error) {
	s.got = e
	return event.AppendResult{}, nil
}
func (s *quoteSink) LookupQQReply(_ context.Context, e event.Event) (event.Event, error) {
	if s.original.ID == e.ReplyTo {
		return s.original, nil
	}
	return event.Event{}, event.ErrNotFound
}
func TestS4RReply(t *testing.T) {
	var hits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var args struct {
			ID int `json:"message_id"`
		}
		if r.URL.Path != "/get_msg" || json.NewDecoder(r.Body).Decode(&args) != nil {
			t.Error("请求错误")
		}
		switch args.ID {
		case -8:
			_, _ = w.Write([]byte(`{"status":"ok","data":{"message_id":-8,"message_type":"group","group_id":3,"sender":{"user_id":42},"message":[{"type":"text","data":{"text":"远端正文"}},{"type":"image","data":{"url":"https://example.test/b"}}]}}`))
		case 9:
			_, _ = w.Write([]byte(`{"status":"ok","data":{"message_id":9,"message_type":"group","group_id":4,"sender":{"user_id":42},"raw_message":"跨群"}}`))
		default:
			w.WriteHeader(500)
		}
	}))
	defer api.Close()
	c, err := New(Options{Endpoint: api.URL, SelfID: "42", WebhookAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	sink := &quoteSink{original: event.Event{ID: "qq:42:7", Channel: event.ChannelQQ, Kind: event.KindMessage, Scope: event.ScopeRoom, ThreadID: "qq:group:3", ActorID: "6", ActorName: "甲", Text: "本地正文", Payload: []byte(`{"images":["https://example.test/a","file:///bad"]}`)}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- c.Start(ctx, sink) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	var srv *http.Server
	for srv == nil {
		c.mu.RLock()
		srv = c.server
		c.mu.RUnlock()
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	for _, tc := range []struct {
		body, id, name, text, url, addr string
		hits                            int32
	}{
		{`"raw_message":"[CQ:reply,id=7]看看"`, "qq:42:7", "甲", "本地正文", "example.test/a", "", 0},
		{`"message":[{"type":"reply","data":{"id":"-8"}},{"type":"text","data":{"text":"看看"}}]`, "qq:42:group:-8", "", "远端正文", "example.test/b", "42", 1},
		{`"raw_message":"[CQ:reply,id=9]看看"`, "qq:42:group:9", "", "", "", "", 2},
		{`"raw_message":"[CQ:reply,id=10]看看"`, "qq:42:group:10", "", "", "", "", 3},
		{`"raw_message":"[CQ:reply,id=7:8]看看"`, "", "", "", "", "", 3},
	} {
		sink.got = event.Event{}
		req := httptest.NewRequest("POST", "/onebot/event", strings.NewReader(`{"post_type":"message","message_type":"group","group_id":3,"user_id":5,"message_id":11,`+tc.body+"}"))
		req.RemoteAddr = "127.0.0.1:10001"
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, req)
		e := sink.got
		data := string(e.Payload)
		if rec.Code != 200 || hits.Load() != tc.hits || e.ReplyTo != tc.id || e.AddresseeID != tc.addr || !strings.Contains(e.Text, "【引用回复】") || !strings.Contains(data, tc.text) || !strings.Contains(data, tc.name) || !strings.Contains(data, tc.url) || strings.Contains(data, "跨群") || strings.Contains(data, "file:") {
			t.Error(tc.id, rec.Code, e.ReplyTo, e.Text, data, hits.Load())
		}
	}
}

func TestS4RFences(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"```go\n  x()\n```", "  x()"},
		{"```\nfoo\n```", "foo"},
		{"前\n```json\n{}\n```\n中\n```bash\n  pwd\n```\n后", "前\n{}\n中\n  pwd\n后"},
		{"```python\n  foo()", "  foo()"},
		{"普通 ``` 行\n  原样", "普通 ``` 行\n  原样"},
	} {
		in, want := tc.in, tc.want
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var v struct{ Message string }
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil || v.Message != want {
				t.Errorf("%q want %q %v", v.Message, want, err)
			}
			_, _ = w.Write([]byte(`{"data":{"message_id":1}}`))
		}))
		c, err := New(Options{Endpoint: api.URL, SelfID: "42"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Send(t.Context(), action.Action{Proposal: action.Proposal{ThreadID: "qq:group:3", Text: in}})
		api.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}
