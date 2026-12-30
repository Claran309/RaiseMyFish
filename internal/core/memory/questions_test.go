package memory

import (
	"RaiseMyFish/internal/core/event"
	"testing"
)

func TestS4Questions(t *testing.T) {
	for _, s := range []string{"【@我】 我喜欢吃啥？", "我喜欢吃什么", "我住在哪个", "我养了小猫吗", "我喜欢哪种", "我是不是喜欢茶?", "我喜欢吃啥"} {
		if len(ExtractEvent(event.Event{ActorID: "peer", Kind: event.KindMessage, Text: s}, nil)) != 0 {
			t.Error(s)
		}
	}
}
