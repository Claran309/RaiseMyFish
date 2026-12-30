package memory

import (
	"testing"

	"RaiseMyFish/internal/core/event"
)

func TestA2OwnerAndRoom(t *testing.T) {
	e := event.Event{Kind: event.KindMessage, ActorID: "owner", ThreadID: "room-a", Channel: event.ChannelQQ, Text: "我喜欢猫"}
	if len(ExtractEvent(e, nil, e.ActorID)) != 0 {
		t.Error("自身消息不应被提炼")
	}
	if len(ExtractEvent(e, []string{"owner"})) != 1 {
		t.Error("主人偏好丢失")
	}
	if got := ExtractEvent(e, nil); len(got) != 1 || got[0].ThreadID != "room-a" {
		t.Error("未保留房间")
	}
	e.Text = "我最近更喜欢猫？？？"
	if len(ExtractEvent(e, nil)) != 0 {
		t.Error("疑问句不能写入偏好")
	}
	for _, suffix := range []string{"……", "！！！", "..."} {
		e.Text = "我最近更喜欢猫" + suffix
		if len(ExtractEvent(e, nil)) != 1 {
			t.Errorf("丢失偏好 %s", suffix)
		}
	}
}
