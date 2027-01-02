package worker

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/attention"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/obs"
	"context"
	"encoding/json"
	"go.uber.org/zap"
	"slices"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

type testImageReader func([]string) (string, int)

func (f testImageReader) DescribeMessageImages(_ context.Context, urls []string) (string, int) {
	return f(urls)
}

func TestReplyImageEvidenceUsesOnlyBoundMessageAndAudience(t *testing.T) {
	for _, tc := range []struct {
		name    string
		channel event.Channel
		scope   event.Scope
		thread  string
		payload string
	}{
		{"群聊", event.ChannelQQ, event.ScopeRoom, "qq:group:g", `{"images":["https://i0.hdslb.com/a.png","file:///bad"]}`},
		{"私聊", event.ChannelQQ, event.ScopeUserPrivate, "qq:self:private:2", `{"images":["https://i0.hdslb.com/a.png"]}`},
		{"私信", event.ChannelDM, event.ScopeUserPrivate, "dm:1:2", `{"images":"[\"https://i0.hdslb.com/a.png\"]"}`},
		{"评论", event.ChannelComment, event.ScopePublic, "comment:1", `{"pics":["https://i0.hdslb.com/a.png"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			pool := &Pool{deps: Deps{MessageImages: testImageReader(func(urls []string) (string, int) {
				calls++
				if !slices.Equal(urls, []string{"https://i0.hdslb.com/a.png"}) {
					t.Fatalf("图片未取自绑定消息：%v", urls)
				}
				return "一尾蓝鱼", 1
			})}}
			e := event.Event{ID: "incoming", ActorID: "2", ThreadID: tc.thread, Channel: tc.channel,
				Scope: tc.scope, Kind: event.KindMessage, Payload: []byte(tc.payload)}
			audience := event.Audience{ActorID: "2", Channel: tc.channel, ThreadID: tc.thread, Private: tc.scope == event.ScopeUserPrivate}
			got := pool.describeBoundImages(context.Background(), e.ID, boundImageURLs(&e, audience), "opp")
			if got == nil || got.EventID != e.ID || got.Description != "一尾蓝鱼" || got.Read != 1 || got.Total != 1 {
				t.Fatalf("缺图片证据：%+v", got)
			}
			wrong := audience
			wrong.Private = !wrong.Private
			if pool.describeBoundImages(t.Context(), e.ID, boundImageURLs(&e, wrong), "opp") != nil {
				t.Fatal("受众范围错配")
			}
			wrong = audience
			wrong.ActorID = "3"
			if got := pool.describeBoundImages(context.Background(), e.ID, boundImageURLs(&e, wrong), "opp"); got != nil {
				t.Fatalf("同场景其他人的附图进入回复：%+v", got)
			}
			wrong = audience
			wrong.ThreadID = "other"
			if got := pool.describeBoundImages(context.Background(), e.ID, boundImageURLs(&e, wrong), "opp"); got != nil || calls != 1 {
				t.Fatalf("跨场景读取了图片：%+v，调用 %d 次", got, calls)
			}
		})
	}
}

type visionFixture struct{ calls []reasoner.Request }

func (f *visionFixture) Generate(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
	f.calls = append(f.calls, r)
	if len(r.ImageURLs) > 0 {
		return reasoner.Response{}, &reasoner.Error{Code: "http_400"}
	}
	return reasoner.Response{Text: "看不到图"}, nil
}
func (f *visionFixture) Section() c.Section { return c.SectionTrigger }
func (f *visionFixture) Provide(context.Context, c.Request) (c.SectionData, error) {
	return c.SectionData{Section: c.SectionTrigger, Text: "看看图"}, nil
}

func TestQQNativeTurnRetry(t *testing.T) {
	f := &visionFixture{}
	compiler, err := c.NewCompiler([]c.Provider{f}, nil, 4000, nil)
	if err != nil {
		t.Fatal(err)
	}
	db := inmem.New()
	p := Pool{deps: Deps{Now: time.Now, SelfID: "self", Metrics: obs.NewMetrics(16), Logger: zap.NewNop(), Attention: db.Attention, Contexts: db.Contexts, Compiler: compiler, Reasoner: f, MaxDeepRunes: 500, MaxReplyTokens: 300, MessageImages: MessageImageOptions{NativeVisionEnabled: true, Fallback: testImageReader(func([]string) (string, int) { t.Fatal("不应调用独立视觉"); return "", 0 })}}}
	src := event.Event{ID: "source", Kind: event.KindMessage, Channel: event.ChannelQQ, ActorID: "a", ThreadID: "qq:group:g", Scope: event.ScopeRoom, Payload: []byte(`{"images":["https://example.test/img"]}`)}
	j := job{opportunity: attention.Opportunity{ID: "opp", Channel: src.Channel, ThreadID: src.ThreadID, AddresseeID: src.ActorID, EventIDs: []string{src.ID}}}
	j.scene.ThreadID = src.ThreadID
	j.scene.Channel = src.Channel
	draft, ok := p.runTurn(t.Context(), j, time.Now(), &src)
	if !ok || draft.text != "看不到图" || len(f.calls) != 2 || len(f.calls[0].ImageURLs) != 1 || len(f.calls[1].ImageURLs) != 0 {
		t.Fatal(ok, draft, len(f.calls))
	}
}

func TestMessageImagesMerged(t *testing.T) {
	for _, n := range []int{2, 8} {
		f := &visionFixture{}
		compiler, err := c.NewCompiler([]c.Provider{f}, nil, 4000, nil)
		if err != nil {
			t.Fatal(err)
		}
		db := inmem.New()
		p := Pool{deps: Deps{Now: time.Now, SelfID: "self", Metrics: obs.NewMetrics(16), Logger: zap.NewNop(), Events: db.EventLog, Attention: db.Attention, Contexts: db.Contexts, Compiler: compiler, Reasoner: f, MaxDeepRunes: 500, MaxReplyTokens: 300, MessageImages: MessageImageOptions{NativeVisionEnabled: true}}}
		j := job{opportunity: attention.Opportunity{ID: "opp", Channel: event.ChannelQQ, ThreadID: "qq:group:g", AddresseeID: "a"}}
		j.scene.ThreadID, j.scene.Channel = j.opportunity.ThreadID, event.ChannelQQ
		now := time.Now()
		var src event.Event
		var want []string
		for i, id := range "xyabcdefgh"[:n+2] {
			actor, thread := "a", j.scene.ThreadID
			switch i {
			case 0:
				actor = "other"
			case 1:
				thread = "qq:group:other"
			}
			url := "https://example.test/" + string(id)
			urls := []string{url}
			if i >= 2 {
				want = append(want, url)
				if n > 2 {
					urls = append(urls, want[0])
				}
			}
			payload, err := json.Marshal(map[string][]string{"images": urls})
			if err != nil {
				t.Fatal(err)
			}
			a, err := db.EventLog.Append(t.Context(), event.Event{ID: string(id), Kind: event.KindMessage, Channel: event.ChannelQQ, ActorID: actor, ThreadID: thread, Scope: event.ScopeRoom, OccurredAt: now, Text: "图片", Payload: payload})
			if err != nil {
				t.Fatal(err)
			}
			src = a.Event
			j.opportunity.EventIDs = append(j.opportunity.EventIDs, src.ID)
		}
		_, ok := p.runTurn(t.Context(), j, now, &src)
		if !ok || len(f.calls) == 0 {
			t.Fatal("未生成")
		}
		got := f.calls[0].ImageURLs
		if n > 4 {
			if len(got) > 0 {
				t.Fatal("平铺附图会覆盖分组")
			}
			for _, msg := range f.calls[0].Messages {
				got = append(got, reasoner.FilterImageURLs(msg.ImageURLs)...)
			}
		}
		if !slices.Equal(got, want[:min(n, 6)]) {
			t.Error(got)
		}
	}
}

func TestS4RGroupVision(t *testing.T) {
	for _, tc := range []struct {
		actor, thread string
		age           time.Duration
		quoted, want  bool
	}{
		{"a", "qq:group:g", 60, false, true}, {"a", "qq:group:g", 117, false, false}, {"a", "qq:group:g", 7, false, false}, {"a", "qq:group:g", 6, false, true}, {"a", "qq:group:g", 59, false, true}, {"other", "qq:group:g", 120, true, true}, {"a", "qq:group:g", 61, false, false}, {"other", "qq:group:g", 1, false, false}, {"a", "qq:group:x", 1, false, false},
	} {
		f := &visionFixture{}
		compiler, err := c.NewCompiler([]c.Provider{f}, nil, 4000, nil)
		if err != nil {
			t.Fatal(err)
		}
		db := inmem.New()
		p := Pool{deps: Deps{Now: time.Now, SelfID: "self", Metrics: obs.NewMetrics(16), Logger: zap.NewNop(), Events: db.EventLog, Attention: db.Attention, Contexts: db.Contexts, Compiler: compiler, Reasoner: f, MaxDeepRunes: 500, MaxReplyTokens: 300, MessageImages: MessageImageOptions{NativeVisionEnabled: true}}}
		now := time.Now()
		at := now.Add(-tc.age * time.Second)
		prev := event.Event{ID: "qq:self:1", Kind: event.KindMessage, Channel: event.ChannelQQ, ActorID: tc.actor, ThreadID: tc.thread, Scope: event.ScopeRoom, Text: "【图片】", OccurredAt: at, ReceivedAt: at, Payload: []byte(`{"images":["https://example.test/img"]}`)}
		if tc.quoted {
			prev.Text = "【合并转发】正文"
		}
		if _, err := db.EventLog.Append(t.Context(), prev); err != nil {
			t.Fatal(err)
		}
		if tc.age == 7 {
			interjection := prev
			interjection.ID = "other"
			interjection.Text = "插话"
			interjection.Payload = nil
			if _, err := db.EventLog.Append(t.Context(), interjection); err != nil {
				t.Fatal(err)
			}
		}
		src := event.Event{ID: "qq:self:2", Kind: event.KindMessage, Channel: event.ChannelQQ, ActorID: "a", ThreadID: "qq:group:g", Scope: event.ScopeRoom, AddresseeID: "self", OccurredAt: now, ReceivedAt: now, Text: "【@我】看看"}
		if tc.quoted {
			src.ReplyTo = prev.ID
			src.Payload = []byte(`{"reply_images":["https://example.test/img","file:///bad"]}`)
		}
		res, err := db.EventLog.Append(t.Context(), src)
		if err != nil {
			t.Fatal(err)
		}
		j := job{opportunity: attention.Opportunity{ID: "opp", Channel: src.Channel, ThreadID: src.ThreadID, AddresseeID: src.ActorID, EventIDs: []string{src.ID}}}
		j.scene.ThreadID, j.scene.Channel = src.ThreadID, src.Channel
		if _, ok := p.runTurn(t.Context(), j, now, &res.Event); !ok || len(f.calls) == 0 || len(f.calls[0].ImageURLs) != map[bool]int{true: 1}[tc.want] {
			t.Error(tc, len(f.calls))
		}
	}
}
