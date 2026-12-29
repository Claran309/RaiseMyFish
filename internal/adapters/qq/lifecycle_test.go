package qq

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
)

type unusedSink struct{ event.Ingestor }

func TestConcurrentStartClose(t *testing.T) {
	for i := 0; i < 12; i++ {
		c, err := New(Options{Endpoint: "http://localhost", WebhookAddr: "127.0.0.1:0", SelfID: "42"})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		var wg sync.WaitGroup
		for j := 0; j < 4; j++ {
			wg.Go(func() { _ = c.Start(ctx, unusedSink{}) })
			wg.Go(func() {
				if err := c.Close(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if ctx.Err() != nil || c.Health().Running {
			t.Error("关闭后仍在运行")
		}
		cancel()
		if err := c.Start(ctx, unusedSink{}); err == nil {
			t.Fatal("关闭后不应重新启动")
		}
	}
}

func TestOutboundReply(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body struct {
			Message []struct {
				Type string
				Data map[string]string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Message) != 2 || body.Message[0].Type != "reply" || body.Message[0].Data["id"] != "17" || body.Message[1].Type != "text" || body.Message[1].Data["text"] != "[CQ:at,qq=all]" {
			t.Errorf("消息段异常 %v %+v", err, body)
		}
		_, _ = w.Write([]byte(`{"data":{"message_id":1}}`))
	}))
	defer srv.Close()
	c, err := New(Options{Endpoint: srv.URL, SelfID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	act := action.Action{Proposal: action.Proposal{Text: "[CQ:at,qq=all]"}}
	for _, thread := range []string{"qq:group:3", "qq:42:private:4"} {
		act.ThreadID = thread
		for _, id := range []string{"qq:42:17", "17", "qq:42:", "qq:41:17", "17][CQ:at,qq=all]", " 17", "1.7", "0"} {
			act.ReplyToEventID = id
			_, err := c.Send(t.Context(), act)
			if (err == nil) != (id == "qq:42:17" || id == "17") {
				t.Errorf("引用 %q: %v", id, err)
			}
		}
	}
	if hits.Load() != 4 {
		t.Errorf("发送次数 %d", hits.Load())
	}
}

func TestOneBotReceiptEvidence(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"status":"failed","data":{"message_id":1}}`, ""},
		{`{"status":"async","retcode":0,"data":{"message_id":1}}`, ""},
		{`{"data":{"message_id":0}}`, ""},
		{`{"data":{"message_id":1.5}}`, ""},
		{`{"data":{"message_id":"bad"}}`, ""},
		{`{"data":{"message_id":9007199254740993}}`, "9007199254740993"},
		{`{"status":"ok","retcode":0,"data":{"message_id":"-42"}}`, "-42"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(tc.raw))
		}))
		c, err := New(Options{Endpoint: srv.URL, SelfID: "42"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Send(t.Context(), action.Action{Proposal: action.Proposal{ThreadID: "qq:group:3", Text: "测试"}})
		srv.Close()
		if got.Verified != (tc.want != "") || got.PlatformMsgID != tc.want || (tc.want == "") != (err != nil) {
			t.Errorf("回执 %s 得到 %q verified=%v err=%v", tc.raw, got.PlatformMsgID, got.Verified, err)
		}
	}
}
