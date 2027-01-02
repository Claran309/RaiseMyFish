package qq

import (
	"RaiseMyFish/internal/core/action"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestFreezeQQ(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		var b struct{ Message string }
		if json.NewDecoder(r.Body).Decode(&b) != nil || b.Message != "前  x() 后 `y`" {
			t.Errorf("正文 %q", b.Message)
		}
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"message_id":7}}`))
	}))
	defer srv.Close()
	c, err := New(Options{Endpoint: srv.URL, SelfID: "1", AllowThread: func(s string) bool { return s == "qq:group:2" || s == "qq:1:private:3" }})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		self, group any
		kind        string
		ok          bool
	}{{1, 2, "group", true}, {nil, 2, "group", false}, {9, 2, "group", false}, {1, 4, "group", false}, {1, nil, "private", true}, {1, 2, "private", false}} {
		p := oneBotEvent{PostType: "message", MessageType: v.kind, SelfID: v.self, GroupID: v.group, UserID: 3, MessageID: 5, RawMessage: "hello", Time: 1}
		if !v.ok {
			p.RawMessage = "[CQ:reply,id=6][CQ:forward,id=f]"
		}
		if _, ok, _ := c.mapIncoming(t.Context(), p); ok != v.ok {
			t.Errorf("入站 %+v", v)
		}
		if v.kind == "group" {
			p.PostType = "notice"
			p.NoticeType = "group_increase"
			if _, ok, _ := c.mapIncoming(t.Context(), p); ok != v.ok {
				t.Errorf("通知 %+v", v)
			}
		}
	}
	for _, a := range []action.Proposal{{ThreadID: "qq:group:4", Text: "x"}, {ThreadID: "qq:1:private:5", Text: "x"}, {ThreadID: "qq:group:2", Text: "``````"}} {
		if _, err := c.Send(t.Context(), action.Action{Proposal: a}); err == nil {
			t.Error("未拒绝")
		}
	}
	if n.Load() != 0 {
		t.Fatal(n.Load())
	}
	if _, err := c.Send(t.Context(), action.Action{Proposal: action.Proposal{ThreadID: "qq:group:2", Text: "前```  x()``` 后 `y`"}}); err != nil || n.Load() != 1 {
		t.Fatal(err, n.Load())
	}
}
