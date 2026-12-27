package silence

import (
	"context"
	"strings"
	"testing"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

func TestM47PrivateSilenceBudgetAndTruncationGuard(t *testing.T) {
	for _, ch := range []struct {
		name     string
		channel  event.Channel
		threadID string
	}{
		{"bili_dm", event.ChannelDM, "dm:fish:u1"},
		{"qq_private", event.ChannelQQ, "qq:fish:private:u1"},
	} {
		for _, finish := range []string{"length", "max_tokens", "", "stop"} {
			t.Run(ch.name+"_finish_"+finish, func(t *testing.T) {
				g, d, _, _, _ := fixture(t)
				g.opts.Active = true
				d.Event.Channel = ch.channel
				d.Event.ThreadID = ch.threadID
				d.Event.Scope = event.ScopeUserPrivate
				d.Event.Domain = event.Conversation
				d.Event.Kind = event.KindMessage
				d.Event.Text = "今天有点累，陪我聊一会儿吧"

				var sawMax int
				g.opts.Strong = &funcModel{fn: func(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
					sawMax = r.MaxTokens
					comp := r.MaxTokens
					return reasoner.Response{
						Text:         strings.Repeat("陪你慢慢聊今天的事呀，", 5),
						FinishReason: finish,
						Usage:        reasoner.Usage{CompletionTokens: &comp},
					}, nil
				}}

				out, err := g.Evaluate(t.Context(), d)
				if err != nil {
					t.Fatal(err)
				}
				if sawMax < 1024 {
					t.Fatalf("%s 私聊 silence 预算应 >= 1024，实际 %d", ch.name, sawMax)
				}
				if finish == "stop" {
					if out.Action != "speak" {
						t.Fatalf("%s 正常停止应发声: %+v", ch.name, out)
					}
					return
				}
				if out.Action == "speak" || out.Reason != "private_reply_truncated" {
					t.Fatalf("%s 截断(%q)应阻断并记录 private_reply_truncated，实际 %+v", ch.name, finish, out)
				}
			})
		}
	}
}
