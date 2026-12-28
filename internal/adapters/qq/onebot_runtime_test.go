package qq

import (
	"encoding/json"
	"strings"
	"testing"

	"RaiseMyFish/internal/core/event"
)

func TestA2OneBot(t *testing.T) {
	c := Channel{selfID: "42"}
	p := oneBotEvent{PostType: "message", MessageType: "group", GroupID: "g", MessageID: "m", RawMessage: "[CQ:at,qq=42][CQ:image,url=secret][CQ:forward,id=x][CQ:face,id=x][CQ:reply,id=x]你好"}
	for _, v := range []any{"42", json.Number("42"), 42} {
		p.UserID = v
		if _, ok, err := c.mapEvent(p); ok || err != nil {
			t.Error("回声", v)
		}
	}
	p.UserID = "peer"
	e, ok, err := c.mapEvent(p)
	if err != nil || !ok || strings.Contains(e.Text, "CQ:") || strings.Contains(e.Text, "secret") || e.AddresseeID != "42" || !strings.Contains(e.Text, "图片") {
		t.Error("清洗或点名失败")
	}
	for k, w := range map[string]string{"rate_limit": "rate_limit", "input": "input", "disabled": "dead", "network": "network", "unconfirmed": "unconfirmed"} {
		x, ok := any(&deliveryError{Code: k}).(interface{ ErrKind() string })
		if !ok || x.ErrKind() != w {
			t.Error(k)
		}
	}
}

func TestA2OtherMention(t *testing.T) {
	c := Channel{selfID: "42", selfName: "小鱼"}
	p := oneBotEvent{PostType: "message", MessageType: "group", GroupID: "g", MessageID: "m", UserID: "peer", RawMessage: "[CQ:at,qq=420] 小鱼在吗？"}
	e, ok, err := c.mapEvent(p)
	if err != nil || !ok || event.IsDirectMention(e, c.selfID, c.selfName) {
		t.Fatal("清洗后错误抢答他人点名", err)
	}
}
