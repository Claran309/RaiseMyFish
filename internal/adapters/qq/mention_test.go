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

	// 前缀冲突反例：[CQ:at,qq=fish2] 绝不可误判为 @fish
	otherPrefix, keep, err := channel.mapEvent(oneBotEvent{
		PostType: "message", MessageType: "group", SelfID: "fish", UserID: "42",
		GroupID: "100", MessageID: "m2", RawMessage: "[CQ:at,qq=fish2] 你好",
		Sender: struct {
			Nickname string `json:"nickname"`
			Card     string `json:"card"`
		}{Nickname: "甲"},
	})
	if err != nil || !keep {
		t.Fatalf("QQ 前缀反例映射失败：%v keep=%v", err, keep)
	}
	if otherPrefix.AddresseeID == "fish" {
		t.Fatalf("QQ [CQ:at,qq=fish2] 不得误判为 @fish：%+v", otherPrefix)
	}

	// @他人但正文提及昵称反例：[CQ:at,qq=9999] 鱼在吗 绝不可误判为 @fish
	atOther, keep, err := channel.mapEvent(oneBotEvent{
		PostType: "message", MessageType: "group", SelfID: "fish", UserID: "42",
		GroupID: "100", MessageID: "m3", RawMessage: "[CQ:at,qq=9999] 鱼在吗",
		Sender: struct {
			Nickname string `json:"nickname"`
			Card     string `json:"card"`
		}{Nickname: "甲"},
	})
	if err != nil || !keep {
		t.Fatalf("QQ @他人反例映射失败：%v keep=%v", err, keep)
	}
	if atOther.AddresseeID == "fish" {
		t.Fatalf("QQ 显式 @他人 不得因正文提及昵称误判为 @fish：%+v", atOther)
	}
}
