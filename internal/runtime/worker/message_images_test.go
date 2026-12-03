package worker

import (
	"context"
	"slices"
	"testing"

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
			audience := event.Audience{ActorID: "2", Channel: tc.channel, ThreadID: tc.thread, Private: tc.channel == event.ChannelDM}
			got := pool.describeBoundImages(context.Background(), &e, audience, "opp")
			if got == nil || got.EventID != e.ID || got.Description != "一尾蓝鱼" || got.Read != 1 || got.Total != 1 {
				t.Fatalf("缺图片证据：%+v", got)
			}
			wrong := audience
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
