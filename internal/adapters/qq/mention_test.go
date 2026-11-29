package qq

import (
	"testing"

	"RaiseMyFish/internal/core/event"
)

func TestQQAtSegmentMapsAddressee(t *testing.T) {
	channel := &Channel{selfID: "fish", selfName: "鱼"}
	next, keep, err := channel.mapEvent(oneBotEvent{
		PostType: "message", MessageType: "group", SelfID: "fish", UserID: "42",
		GroupID: "100", MessageID: "m1", RawMessage: "[CQ:at,qq=fish] 你好",
		Sender: struct {
			Nickname string `json:"nickname"`
			Card     string `json:"card"`
		}{Nickname: "甲"},
	})
	if err != nil || !keep {
		t.Fatalf("QQ 映射失败：%v keep=%v", err, keep)
	}
	if next.AddresseeID != "fish" || next.Salience < 1 || next.Scope != event.ScopeRoom {
		t.Fatalf("QQ @ 映射错误：%+v", next)
	}
}
