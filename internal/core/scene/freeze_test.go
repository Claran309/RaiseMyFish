package scene

import (
	"testing"
	"time"
)

func TestFreezeAlias(t *testing.T) {
	now := time.Now()
	for _, s := range []string{
		"叫我吃药，明早八点", "喊我喝水，15:30", "三分钟后叫我浇花", "明天喊我起床",
		"他说叫我小风", "朋友说别叫我 A", "叫我起床", "叫我小风，开玩笑的",
		"叫我明早八点吃药", "喊我明天八点浇花", "叫我15:30喝水", "叫我喝水，10秒后", "叫我喝水，过会儿", "叫我喝水，一会儿", "叫我喝水，待会儿",
	} {
		v := Apply(New(Thread{ID: "room-1", Kind: KindRoom}), ev("a", "u", "甲", "叫我 A", now), "fish")
		v = Apply(v, ev("b", "u", "甲", s, now.Add(time.Second)), "fish")
		if a, ok := selfCurrent(v, "u", now.Add(2*time.Second)); !ok || a != "A" {
			t.Error(s, a)
		}
	}
	for _, s := range []string{"请你以后叫我小风", "记住以后就叫我小风", "【@我】请你以后叫我小风"} {
		v := Apply(New(Thread{ID: "room-1", Kind: KindRoom}), ev("a", "u", "甲", "叫我 A", now), "fish")
		v = Apply(v, ev("b", "u", "甲", s, now.Add(time.Second)), "fish")
		if a, ok := selfCurrent(v, "u", now.Add(2*time.Second)); !ok || a != "小风" {
			t.Errorf("合法更名失败 %q: got %q ok=%v", s, a, ok)
		}
	}
	for _, s := range []string{"请你别叫我A", "你以后别叫我A", "【@我】请你不要再叫我 A"} {
		v := Apply(New(Thread{ID: "room-1", Kind: KindRoom}), ev("a", "u", "甲", "叫我 A", now), "fish")
		v = Apply(v, ev("b", "u", "甲", s, now.Add(time.Second)), "fish")
		if a, ok := selfCurrent(v, "u", now.Add(2*time.Second)); ok {
			t.Errorf("合法撤销失败 %q: still %q", s, a)
		}
	}
}
