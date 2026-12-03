package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

type replyImagesStub struct{}

func (replyImagesStub) DescribeMessageImages(_ context.Context, urls []string) (string, int) {
	if len(urls) == 1 && strings.HasSuffix(urls[0], "/private.png") {
		return "私信图片是一把红色雨伞", 1
	}
	if len(urls) == 1 && strings.HasSuffix(urls[0], "/public.png") {
		return "评论图片是一只蓝色小鱼", 1
	}
	return "", 0
}

func TestReplyModelSeesBoundDMAndCommentImages(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	prompts := make(chan string, 8)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", Now: func() time.Time { return now }, MessageImages: replyImagesStub{},
		AutoApproveComment: true, AutoApproveDM: true,
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			prompts <- req.System + "\n" + req.User
			return reasoner.Response{Text: "我看到啦。", Model: "fake"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	dm := event.MarkDMInboundEligible(event.Event{
		ID: "dm-image", Channel: event.ChannelDM, ThreadID: "dm:fish:2", Scope: event.ScopeUserPrivate,
		ActorID: "2", AddresseeID: "fish", Kind: event.KindMessage, Text: "[图片]",
		OccurredAt: now, ReceivedAt: now, Payload: []byte(`{"images":"[\"https://i0.hdslb.com/private.png\"]"}`),
	}, "fish", "2", "101")
	comment := event.Event{
		ID: "comment:10:11", Channel: event.ChannelComment, ThreadID: "comment:10", Scope: event.ScopePublic,
		ActorID: "2", AddresseeID: "fish", Kind: event.KindMessage, Text: "[图片]", ReplyTo: "11",
		OccurredAt: now, ReceivedAt: now, Payload: []byte(`{"pics":["https://i0.hdslb.com/public.png"]}`),
	}
	for _, tc := range []struct {
		e            event.Event
		want, absent string
	}{
		{dm, "一把红色雨伞", "一只蓝色小鱼"},
		{comment, "一只蓝色小鱼", "一把红色雨伞"},
	} {
		if _, err := a.Ingest(ctx, tc.e); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, tc.e.ThreadID); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		calls := len(prompts)
		if calls == 0 {
			t.Fatalf("%s 没有触发模型调用", tc.e.Channel)
		}
		for range calls {
			prompt := <-prompts
			if !strings.Contains(prompt, tc.want) || strings.Contains(prompt, tc.absent) || strings.Contains(prompt, "hdslb.com") {
				t.Fatalf("%s 模型输入缺少对应的视觉证据、混入其他图片或暴露了链接", tc.e.Channel)
			}
		}
	}
}
