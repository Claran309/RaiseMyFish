package qq

import (
	"RaiseMyFish/internal/core/action"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func richInput(raw string) oneBotEvent {
	return oneBotEvent{PostType: "message", MessageType: "group", GroupID: "3", UserID: json.Number("2"), MessageID: -7, RawMessage: raw}
}
func TestRichDialect(t *testing.T) {
	c := Channel{selfID: "1"}
	p := richInput("a&amp;b &#91;x&#93; &amp;#91; https://multimedia.nt.qq.com.cn/a?x=1&amp;y=2")
	p.Message = json.RawMessage(`""`)
	p.Sender.Card = " 甲 "
	p.Sender.Nickname = "乙"
	g, ok, err := c.mapEvent(p)
	if err != nil || !ok || g.ActorName != "甲" || g.Text != "a&amp;b [x] &#91; https://multimedia.nt.qq.com.cn/a?x=1&y=2" {
		t.Error(g.Text, g.ActorName, err)
	}
	p.UserID = "2"
	p.MessageType = "private"
	d, ok, _ := c.mapEvent(p)
	if !ok || d.DedupeKey == g.DedupeKey || d.ID == g.ID {
		t.Error("群私冲突")
	}
	p.MessageID = 0
	if _, ok, _ := c.mapEvent(p); ok {
		t.Error("零消息号")
	}
	p = richInput("")
	p.Message = json.RawMessage(`[{"type":"at","data":{"qq":1}},{"type":"image","data":{"url":"https://multimedia.nt.qq.com.cn/a?x=1&amp;y=2"}}]`)
	e, _, _ := c.mapEvent(p)
	var m struct{ Images []string }
	if e.AddresseeID != "1" || json.Unmarshal(e.Payload, &m) != nil || len(m.Images) != 1 || m.Images[0] != "https://multimedia.nt.qq.com.cn/a?x=1&y=2" {
		t.Error(string(e.Payload))
	}
}
func TestRichCards(t *testing.T) {
	c := Channel{selfID: "1"}
	for _, raw := range []string{`"[CQ:json,data={\"prompt\":\"卡\"&#44;\"meta\":{\"detail_1\":{\"title\":\"标题\"&#44;\"desc\":\"摘要\"&#44;\"qqdocurl\":\"https://example.test/x\"}}}]"`, `[{"type":"json","data":{"data":"{\"title\":\"标题\",\"desc\":\"摘要\",\"jumpUrl\":\"https://example.test/x\"}"}}]`} {
		p := richInput("")
		p.Message = json.RawMessage(raw)
		e, _, _ := c.mapEvent(p)
		for _, v := range []string{"标题", "摘要", "https://example.test/x"} {
			if !strings.Contains(e.Text, v) {
				t.Error(e.Text)
				break
			}
		}
	}
}
func TestRichForward(t *testing.T) {
	for _, body := range []string{`[{"sender":{"nickname":"甲"},"content":"你好[CQ:image,url=https://example.test/p]"}]`, `{"data":{"messages":[{"sender":{"nickname":"甲"},"content":"你好[CQ:image,url=https://example.test/p]"}]}}`, `{"data":{"messages":[{"sender":{"nickname":"甲"},"message":[{"type":"text","data":{"text":"你好"}},{"type":"image","data":{"url":"https://example.test/p"}}]}]}}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var v struct{ ID string }
			if r.URL.Path != "/get_forward_msg" || json.NewDecoder(r.Body).Decode(&v) != nil || v.ID != "abc" {
				t.Error("请求错误")
			}
			fmt.Fprint(w, body)
		}))
		c, _ := New(Options{SelfID: "1", Endpoint: srv.URL})
		p := richInput("")
		p.Message = json.RawMessage(`[{"type":"forward","data":{"id":"abc"}}]`)
		e, _, _ := c.mapEvent(p)
		srv.Close()
		if !strings.Contains(e.Text, "甲") || !strings.Contains(e.Text, "你好") || !strings.Contains(string(e.Payload), "example.test/p") {
			t.Error(e.Text, string(e.Payload))
		}
	}
}
func TestRichLimits(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var v struct{ ID string }
		_ = json.NewDecoder(r.Body).Decode(&v)
		switch v.ID {
		case "redirect":
			http.Redirect(w, r, "/trap", http.StatusTemporaryRedirect)
		case "slow":
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		case "large":
			fmt.Fprint(w, `[{"message":"bad"}]`+strings.Repeat(" ", 256<<10))
		case "deep":
			fmt.Fprint(w, `[{"message":"[CQ:forward,id=next]"}]`)
		case "next":
			fmt.Fprint(w, `[{"message":"[CQ:forward,id=trap]"}]`)
		case "many", "long":
			s := "节点"
			if v.ID == "long" {
				s += strings.Repeat("字", 900)
			}
			fmt.Fprint(w, "["+strings.Repeat(`{"message":"`+s+`"},`, 15)+`{"message":"尾"}]`)
		default:
			t.Error("非法请求", v.ID)
		}
	}))
	defer srv.Close()
	c, _ := New(Options{SelfID: "1", Endpoint: srv.URL})
	run := func(id string) string { e, _, _ := c.mapEvent(richInput("[CQ:forward,id=" + id + "]")); return e.Text }
	for _, id := range []string{"redirect", "large", "../trap", "slow"} {
		start := time.Now()
		if run(id) != "【合并转发消息】" || time.Since(start) > 4*time.Second {
			t.Error(id)
		}
	}
	if calls.Load() != 3 {
		t.Error(calls.Load())
	}
	before := calls.Load()
	run("deep")
	if calls.Load()-before != 2 {
		t.Error("深度")
	}
	if s := run("many"); strings.Count(s, "节点") != 12 {
		t.Error(s)
	}
	if s := run("long"); len([]rune(s)) > 3000 || strings.Contains(s, strings.Repeat("字", 513)) || !strings.Contains(s, "节点") {
		t.Error("字数")
	}
}
func TestRichSend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v struct{ Message string }
		if json.NewDecoder(r.Body).Decode(&v) != nil || v.Message != "内容" {
			t.Error(v.Message)
		}
		fmt.Fprint(w, `{"data":{"message_id":1}}`)
	}))
	defer srv.Close()
	c, _ := New(Options{SelfID: "1", Endpoint: srv.URL})
	if _, err := c.Send(t.Context(), action.Action{Proposal: action.Proposal{ThreadID: "qq:group:3", Text: "```\n内容[ CQ:face,id=66][CQ:face, id=66][face:123]\n```"}}); err != nil {
		t.Fatal(err)
	}
}

func TestRichPrivateReply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{"message_id":-8,"message_type":"private","group_id":0,"sender":{"user_id":"2"},"message":[{"type":"text","data":{"text":"&#91;甲&#93; &amp;#91; &amp;"}}]}}`)
	}))
	defer srv.Close()
	c, _ := New(Options{SelfID: "1", Endpoint: srv.URL})
	p := richInput("[CQ:reply,id=-8]问")
	p.MessageType = "private"
	e, _, _ := c.mapEvent(p)
	orig, _ := c.getReply(t.Context(), e)
	if orig.Text != "[甲] &#91; &amp;" || orig.ActorID != "2" || platformID(e.ReplyTo, "1", true) != "-8" {
		t.Fatal(orig.Text, e.ReplyTo)
	}
}
