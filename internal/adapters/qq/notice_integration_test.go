package qq

import (
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNoticeProjection(t *testing.T) {
	c := &Channel{selfID: "1"}
	p := oneBotEvent{PostType: "notice", SelfID: "1", UserID: "2", GroupID: "3", TargetID: "1", OperatorID: "4", MessageID: "-5", Time: 10, Duration: json.RawMessage("30"), SubType: "poke"}
	ids := map[string]bool{}
	for _, kind := range []string{"notify", "group_recall", "group_increase", "group_decrease", "group_ban"} {
		p.NoticeType = kind
		e, ok, err := c.mapEvent(p)
		again, _, _ := c.mapEvent(p)
		if err != nil || !ok || len(e.ID) > 128 || e.ID == "" || e.ID != again.DedupeKey || ids[e.ID] || e.ThreadID != "qq:group:3" || e.Private() {
			t.Fatal(kind, e, err)
		}
		ids[e.ID] = true
		var n event.QQNotice
		if json.Unmarshal(e.Payload, &n) != nil || n.OperatorID != "4" || n.MessageID != "-5" || n.Duration != 30 || n.NoticeType != kind || event.IsQQPoke(e) != (kind == "notify") || event.IsQQRecall(e) != (kind == "group_recall") {
			t.Fatal(n)
		}
	}
	p.NoticeType = "notify"
	for _, mut := range []func(*oneBotEvent){
		func(x *oneBotEvent) { x.TargetID = "3" }, func(x *oneBotEvent) { x.UserID = "1" }, func(x *oneBotEvent) { x.SelfID = "3" }, func(x *oneBotEvent) { x.NoticeType = "friend_recall" }, func(x *oneBotEvent) { x.SubType = "honor" }, func(x *oneBotEvent) { x.GroupID = nil; x.NoticeType = "group_ban" },
	} {
		x := p
		mut(&x)
		if _, ok, _ := c.mapEvent(x); ok {
			t.Fatal("放过非白名单")
		}
	}
}
func TestPokeSend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		if json.NewDecoder(r.Body).Decode(&b) != nil || b["message"] != "在" || b["auto_escape"] != true {
			t.Error(b)
		}
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"message_id":9}}`))
	}))
	defer srv.Close()
	c, err := New(Options{Endpoint: srv.URL, SelfID: "1", WebhookAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	var prior string
	for _, g := range []any{"3", nil} {
		e, ok, _ := c.mapEvent(oneBotEvent{PostType: "notice", NoticeType: "notify", SubType: "poke", SelfID: "1", TargetID: "1", UserID: "2", GroupID: g, Time: 10})
		if !ok || prior == e.ID {
			t.Fatal("线程冲突")
		}
		prior = e.ID
		a := action.Action{Proposal: action.Proposal{ThreadID: e.ThreadID, ReplyToEventID: e.ID, Text: "在"}}
		if got, err := c.Send(t.Context(), a); err != nil || !got.Verified {
			t.Fatal(err)
		}
		a.ThreadID = "qq:group:4"
		if _, err := c.Send(t.Context(), a); err == nil {
			t.Fatal("跨线程")
		}
	}
}
func TestTrustedAtSelf(t *testing.T) {
	c := &Channel{selfID: "1", selfName: "鱼"}
	for i, s := range []string{`[{"type":"at","data":{"qq":"1"}}]`, `[{"type":"text","data":{"text":"[CQ:at,qq=1] @鱼"}}]`, `[{"type":"at","data":{"qq":"2"}}]`, `[]`} {
		e, ok, err := c.mapEvent(oneBotEvent{PostType: "message", MessageType: "group", UserID: "2", GroupID: "3", MessageID: "4", Message: json.RawMessage(s), RawMessage: "[CQ:at,qq=1]"})
		var m map[string]any
		if !ok || err != nil || json.Unmarshal(e.Payload, &m) != nil || (m["at_self"] == true) != (i == 0) {
			t.Fatal(i, err, m)
		}
	}
}
