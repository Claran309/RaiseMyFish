package memory

import (
	"RaiseMyFish/internal/core/event"
	"strings"
	"testing"
)

func TestFreezeQuote(t *testing.T) {
	for _, s := range []string{"", "你在做什么", "我喜欢喝茶", "他说大家都喜欢喝茶"} {
		e := event.Event{Channel: event.ChannelQQ, ActorID: "a", Kind: event.KindMessage, Text: s}
		want := ExtractEvent(e, nil)
		e.Text = "【引用回复】" + s
		got := ExtractEvent(e, nil)
		if len(want) != len(got) || len(got) > 0 && strings.Contains(got[0].Content, "【引用回复】") {
			t.Errorf("%s %v", s, got)
		}
	}
}
