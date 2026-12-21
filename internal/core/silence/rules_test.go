package silence

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestRules(t *testing.T) {
	for _, p := range []string{"", "  ", "确实！", "嗯嗯", "哈哈哈", "嗯嗯，确实哈哈。"} {
		v := Parse(`{"action":"SPEAK","utility_score":1,"proposition":"` + p + `"}`)
		if v.Action != "SILENT" || v.Reason != "low_utility" {
			t.Fatal(v)
		}
	}
	if Backoff(100) != 30*time.Minute {
		t.Fatal("冷却未封顶")
	}
	var h Echo
	now := time.Now()
	h.Remember("一起去海边看今天的日落吧", now)
	if !h.Duplicate("一起去海边看今天的日落吧！", now) || !h.Duplicate("一起去海边看今天的日落呀", now) {
		t.Fatal("重复漏过")
	}
	for range 5 {
		h.Remember("潮汐", now)
	}
	if !h.Duplicate("一起去海边看今天的日落吧", now) || h.Duplicate("一起去海边看今天的日落吧", now.Add(10*time.Minute)) {
		t.Fatal("哈希时窗")
	}
	for c, w := range map[event.Channel]time.Duration{event.ChannelQQ: 20 * time.Second, event.ChannelLive: 5 * time.Second} {
		e := event.Event{Channel: c, Text: "今晚看什么？"}
		if Yield(e, false) != w || Yield(e, true) != 0 {
			t.Fatal(c)
		}
	}
	var b Budget
	for i := range 5 {
		at := now.Add(time.Duration(i) * Gap)
		if b.Check(at, int64(i+1)) != "" {
			t.Fatal(i, b)
		}
		b = b.Spend(at, int64(i+1), int64(i+1))
	}
	if b.Check(now.Add(5*Gap), 6) != "" {
		t.Fatal("应补满第六次")
	}
	b = b.Spend(now.Add(5*Gap), 6, 6)
	if b.Check(now.Add(6*Gap), 7) != "budget" {
		t.Fatal("超额")
	}
}
