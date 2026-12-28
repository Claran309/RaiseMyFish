package attention

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
)

func TestA2Attention(t *testing.T) {
	now := time.Now()
	r := Request{Now: now, SelfID: "bot", OwnerIDs: []string{"owner"}, Scene: scene.Scene{Channel: event.ChannelQQ, ThreadID: "qq:group:g"}}
	q := scene.OpenQuestion{ActorID: "owner", Text: "大家好？"}
	if s, _ := scoreQuestion(r, q); s == 1 {
		t.Error("普通群聊主人问句满分")
	}
	q.AddresseeID = "bot"
	if s, _ := scoreQuestion(r, q); s != 1 {
		t.Error("点名降权")
	}
	r.Scene.Recent = []scene.RecentEvent{{Ref: event.Ref{ID: "self", ActorID: "bot", Kind: event.KindMessage, At: now}, Salience: 1}}
	if len(Evaluate(r).Opportunities) > 0 {
		t.Error("回声")
	}
	r.Scene.Recent = nil
	for _, ch := range []event.Channel{event.ChannelQQ, event.ChannelLive, event.ChannelComment} {
		r.Scene.Channel = ch
		r.Scene.Mentions = []scene.Mention{{EventID: "old", Status: scene.MentionOpen, ActorID: "peer", AddresseeID: "bot", At: now.Add(-time.Hour), Text: "你好"}}
		if len(Evaluate(r).Opportunities) > 0 {
			t.Error(ch)
		}
	}
}
