package worker

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/attention"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/obs"
	"context"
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
			got := pool.describeBoundImages(context.Background(), &e, audience, "opp")
			if got == nil || got.EventID != e.ID || got.Description != "一尾蓝鱼" || got.Read != 1 || got.Total != 1 {
				t.Fatalf("缺图片证据：%+v", got)
			}
			wrong := audience
			wrong.Private = !wrong.Private
			if pool.describeBoundImages(t.Context(), &e, wrong, "opp") != nil {
				t.Fatal("受众范围错配")
			}
			wrong = audience
			wrong.ActorID = "3"
			if got := pool.describeBoundImages(context.Background(), &e, wrong, "opp"); got != nil {
				t.Fatalf("同场景其他人的附图进入回复：%+v", got)
			}
			wrong = audience
			wrong.ThreadID = "other"
			if got := pool.describeBoundImages(context.Background(), &e, wrong, "opp"); got != nil || calls != 1 {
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
