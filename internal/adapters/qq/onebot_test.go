package qq

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"RaiseMyFish/internal/core/action"
)

func TestMapEventPrivateAndGroup(t *testing.T) {
	c, err := New(Options{Endpoint: "http://127.0.0.1:1", SelfID: "10001", WebhookAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	private, keep, err := c.mapEvent(oneBotEvent{
		PostType: "message", MessageType: "private", SelfID: json.Number("10001"),
		UserID: json.Number("20002"), MessageID: json.Number("30003"), RawMessage: "你好",
		Time: 1760000000, Sender: struct {
			Nickname string `json:"nickname"`
			Card     string `json:"card"`
		}{Nickname: "甲"},
	})
	if err != nil || !keep || private.Channel != "qq" || !private.Private() ||
		private.Scope != "user_private" || private.ThreadID != "qq:10001:private:20002" {
		t.Fatalf("私聊映射错误：%+v %v", private, err)
	}
	group, keep, err := c.mapEvent(oneBotEvent{
		PostType: "message", MessageType: "group", SelfID: json.Number("10001"),
		UserID: json.Number("20002"), GroupID: json.Number("40004"), MessageID: json.Number("50005"),
		RawMessage: "在吗", Time: 1760000000,
	})
	if err != nil || !keep || group.ThreadID != "qq:group:40004" || group.Scope != "room" {
		t.Fatalf("群聊映射错误：%+v %v", group, err)
	}
}

func TestGroupTarget(t *testing.T) {
	for _, thread := range []string{"qq:group:g", "qq:bot:group:g"} {
		a := action.Action{Proposal: action.Proposal{Channel: "qq", ThreadID: thread, AddresseeID: "peer"}}
		k, id := qqTarget(a)
		if k != "group" || id != "g" || a.EventScope() != "room" {
			t.Fatal(thread, k, id, a.EventScope())
		}
	}
}

func TestSendOneBot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/send_group_msg" {
			t.Errorf("路径错误：%s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("缺少 token")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("body 不是 JSON：%v", err)
		}
		if body["group_id"] != "40004" || body["message"] != "在" {
			t.Errorf("body 错误：%+v", body)
		}
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"message_id":987654321}}`))
	}))
	defer srv.Close()
	t.Setenv("FISH_TEST_QQ_TOKEN", "token")
	c, err := New(Options{Endpoint: srv.URL, TokenEnv: "FISH_TEST_QQ_TOKEN", SelfID: "10001", WebhookAddr: "127.0.0.1:0"}) //nolint:gosec // 环境变量名不是凭据值
	if err != nil {
		t.Fatal(err)
	}
	act := action.Action{Proposal: action.Proposal{
		ID: "act-1", ThreadID: "qq:10001:group:40004", ActorID: "fish", Text: "在",
		Metadata: json.RawMessage(`{"message_type":"group","group_id":"40004"}`),
	}}
	receipt, err := c.Send(context.Background(), act)
	if err != nil || !receipt.Verified || receipt.PlatformMsgID != "987654321" {
		t.Fatalf("发送失败：%+v %v", receipt, err)
	}
	verify, err := c.Verify(context.Background(), act)
	if err != nil || verify.Verified {
		t.Fatal("Verify 必须返回未验证")
	}
}
