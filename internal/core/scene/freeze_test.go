package scene

import (
	"testing"
	"time"
)

func TestFreezeAlias(t *testing.T) {
	now := time.Now()
	for _, s := range []string{"叫我吃药，明早八点", "喊我喝水，15:30", "三分钟后叫我浇花", "明天喊我起床", "他说叫我小风", "朋友说别叫我 A", "叫我起床", "叫我小风，开玩笑的"} {
		v := Apply(New(Thread{ID: "room-1", Kind: KindRoom}), ev("a", "u", "甲", "叫我 A", now), "fish")
		v = Apply(v, ev("b", "u", "甲", s, now.Add(time.Second)), "fish")
		if a, ok := selfCurrent(v, "u", now.Add(2*time.Second)); !ok || a != "A" {
			t.Error(s, a)
		}
	}
}
