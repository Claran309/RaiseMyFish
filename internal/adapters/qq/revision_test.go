package qq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
)

func TestRevisionOuterMention(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `[{"message":"魔鱼在吗"}]`) }))
	defer srv.Close()
	c, _ := New(Options{SelfID: "1", SelfName: "魔鱼", Endpoint: srv.URL})
	for _, code := range []string{`[CQ:json,data={"title":"魔鱼在吗"}]`, "[CQ:forward,id=x]"} {
		for _, outer := range []string{"", "魔鱼在吗", "[CQ:at,qq=1]"} {
			e, ok, err := c.mapEvent(richInput(outer + code))
			want := outer != ""
			if !ok || err != nil || !strings.Contains(e.Text, "在吗") || (e.AddresseeID == "1") != want || slices.Contains(e.Tags, "direct") != want || event.IsDirectMention(e, "1", "魔鱼") != want {
				t.Errorf("%q %q %+v", outer, code, e)
			}
		}
	}
}

type revisionSink struct {
	quoteSink
	fail string
}

type scopedHistory struct {
	quoteSink
	rows   map[string]event.Event
	thread string
}

func (s *scopedHistory) LookupQQReply(_ context.Context, e event.Event) (event.Event, error) {
	if e.ThreadID != s.thread {
		return event.Event{}, errors.New("越过当前线程查找旧键")
	}
	row, ok := s.rows[e.ReplyTo]
	if !ok || row.ThreadID != e.ThreadID || row.Scope != e.Scope {
		return event.Event{}, event.ErrNotFound
	}
	return row, nil
}

func TestLegacyCollisionBothOrders(t *testing.T) {
	c := Channel{selfID: "42"}
	for _, first := range []string{"private", "group"} {
		t.Run(first, func(t *testing.T) {
			s := &scopedHistory{rows: make(map[string]event.Event)}
			incoming := func(kind string, id int, text string) event.Event {
				p := richInput(text)
				p.MessageType, p.MessageID = kind, id
				e, ok, err := c.mapEvent(p)
				if err != nil || !ok {
					t.Fatal(err)
				}
				s.thread = e.ThreadID
				if err := c.resolveReply(t.Context(), s, &e); err != nil {
					t.Fatal(err)
				}
				return e
			}
			old := incoming(first, -7, first+"正文")
			old.ID, old.DedupeKey = "qq:42:-7", "qq:42:-7"
			s.rows[old.ID] = old
			if first == "private" {
				q := incoming("group", 8, "[CQ:reply,id=-7]问")
				if q.ReplyTo == old.ID || strings.Contains(string(q.Payload), "private正文") {
					t.Fatal("群引用指向旧私聊")
				}
			}
			for range 2 {
				for _, kind := range []string{"group", "private"} {
					e := incoming(kind, -7, kind+"正文")
					if (kind == first) != (e.ID == old.ID) || e.ID != e.DedupeKey {
						t.Fatalf("键冲突 %s %s", kind, e.ID)
					}
					if _, ok := s.rows[e.ID]; !ok {
						s.rows[e.ID] = e
					}
					q := incoming(kind, 8, "[CQ:reply,id=-7]问")
					if q.ReplyTo != e.ID || !strings.Contains(string(q.Payload), kind+"正文") || platformID(q.ReplyTo, "42", q.Private()) != "-7" {
						t.Fatal(kind, q.ReplyTo, string(q.Payload))
					}
				}
			}
			if len(s.rows) != 2 {
				t.Fatal("重投重复入库")
			}
		})
	}
}

func (s *revisionSink) LookupQQReply(ctx context.Context, e event.Event) (event.Event, error) {
	if e.ReplyTo == s.fail {
		return event.Event{}, errors.New("读取失败")
	}
	return s.quoteSink.LookupQQReply(ctx, e)
}

func TestRevisionLegacy(t *testing.T) {
	c, _ := New(Options{Endpoint: "http://127.0.0.1:1", SelfID: "42", WebhookAddr: "127.0.0.1:0"})
	sink := new(revisionSink)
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
	post := func(kind string, id int, text string, status int) event.Event {
		sink.got = event.Event{}
		raw := fmt.Sprintf(`{"post_type":"message","message_type":"%s","user_id":2,"group_id":3,"message_id":%d,"raw_message":"%s"}`, kind, id, text)
		req := httptest.NewRequest(http.MethodPost, "/onebot/event", strings.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:2"
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Errorf("状态 %d", rec.Code)
		}
		return sink.got
	}
	const old = "qq:42:-7"
	legacy := event.Event{ID: old, DedupeKey: old, ThreadID: "qq:42:private:2", Scope: event.ScopeUserPrivate, ActorID: "2", Kind: event.KindMessage, Channel: event.ChannelQQ, Text: "旧正文"}
	sink.original = legacy
	if e := post("private", -7, "重投", 200); e.ID != old || e.DedupeKey != old || e.ReplyTo != "" {
		t.Error("旧键重投", e.ID)
	}
	if e := post("private", 8, "[CQ:reply,id=-7]问", 200); e.ReplyTo != old || !strings.Contains(string(e.Payload), "旧正文") {
		t.Error("旧键引用", e.ReplyTo)
	}
	sink.original = post("group", -7, "群消息", 200)
	if e := post("private", -7, "私聊", 200); e.ID == sink.original.ID || e.DedupeKey == sink.original.DedupeKey {
		t.Error("群私冲突")
	}
	for _, change := range []func(*event.Event){func(e *event.Event) { e.ActorID = "3" }, func(e *event.Event) { e.ThreadID = "qq:43:private:2" }, func(e *event.Event) { e.Scope = event.ScopeRoom }} {
		sink.original = legacy
		change(&sink.original)
		if e := post("private", -7, "私聊", 200); e.ID != "qq:42:private:-7" {
			t.Error("错配旧键", e.ID)
		}
	}
	sink.fail = old
	for _, id := range []int{-7, 8} {
		if e := post("private", id, "[CQ:reply,id=-7]问", 503); e.ID != "" {
			t.Error("读取失败仍入库")
		}
	}
}

func TestRevisionImageAndEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("发出了空消息")
		fmt.Fprint(w, `{"data":{"message_id":1}}`)
	}))
	defer srv.Close()
	c, _ := New(Options{SelfID: "1", Endpoint: srv.URL})
	p := richInput("")
	p.Message = json.RawMessage(`[{"type":"image","data":{"url":"https://multimedia.nt.qq.com.cn.example.test/p?a=1&amp;b=2"}}]`)
	e, _, _ := c.mapEvent(p)
	var m struct{ Images []string }
	if json.Unmarshal(e.Payload, &m) != nil || len(m.Images) != 1 || !strings.Contains(m.Images[0], "&amp;") {
		t.Error(m)
	}
	if _, err := c.Send(t.Context(), action.Action{Proposal: action.Proposal{ThreadID: "qq:group:3", Text: "```\n [face:123] \n```"}}); err == nil {
		t.Error("应拒发")
	}
}

func TestRevisionQuotedURL(t *testing.T) {
	c := Channel{selfID: "1", selfName: "鱼"}
	e, _, _ := c.mapEvent(richInput(`[CQ:json,data={"title":"鱼在吗"&#44;"jumpUrl":"https://example.test/鱼"}]`))
	if !strings.Contains(e.Text, "https://example.test/鱼") || event.IsDirectMention(e, "1", "鱼") {
		t.Fatal(e.Text)
	}
}
