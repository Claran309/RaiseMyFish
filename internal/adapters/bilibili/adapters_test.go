package bilibili

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/action"
	"go.uber.org/zap"
)

func TestConcurrentCloseAndSend(t *testing.T) {
	for _, ch := range []interface {
		action.Sender
		Close() error
	}{&Live{}, &DM{}, &Comment{}} {
		done := make(chan error, 1)
		go func() { done <- ch.Close() }()
		// 空动作只走本地拒绝，不触网。
		_, _ = ch.Send(t.Context(), action.Action{})
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		_, err := ch.Send(t.Context(), action.Action{})
		if e, ok := err.(*deliveryError); !ok || e.Code != "disabled" {
			t.Fatalf("%T 关闭后仍接受发送: %v", ch, err)
		}
	}
}

func TestLocalRejectionDefinitelyNotSent(t *testing.T) {
	for _, ch := range []action.Sender{&Live{}, &DM{}, &Comment{}} {
		var act action.Action
		if _, live := ch.(*Live); live {
			act.ThreadID, act.Text = "live:1", strings.Repeat("字", 41)
		}
		r, err := ch.Send(t.Context(), act)
		if err == nil || !action.DefinitelyNotSent(r, err) {
			t.Errorf("%T 本地输入拒绝被误判为未知: %v", ch, err)
		}
	}
	for _, code := range []string{"network", "unknown", "unconfirmed"} {
		if action.DefinitelyNotSent(action.Receipt{}, &deliveryError{Code: code}) {
			t.Errorf("不可假定 %s 未发", code)
		}
	}
}

func TestLiveAttemptTargetsNumericRoom(t *testing.T) {
	t.Setenv("FISH_TEST_BILI_COOKIE", "SESSDATA=x; bili_jct=y")
	if _, err := NewLive(LiveOptions{
		RoomID: "12345", SelfID: "67890", CookieEnv: "FISH_TEST_BILI_COOKIE",
		AwaitScript: "tools/bili-whale/danmaku-await.mjs", SendScript: "tools/bili-whale/danmaku.mjs",
	}, nil); err == nil {
		t.Fatal("nil logger 应被拒绝")
	}
	live, err := NewLive(LiveOptions{
		RoomID: "12345", SelfID: "67890", CookieEnv: "FISH_TEST_BILI_COOKIE",
		AwaitScript: "tools/bili-whale/danmaku-await.mjs", SendScript: "tools/bili-whale/danmaku.mjs",
	}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	act := action.Action{Proposal: action.Proposal{
		ID: "act-123", ThreadID: "live:12345", ActorID: "67890",
		AddresseeID: "22222", Text: "在", ReplyToEventID: "live:12345:1",
	}}
	a1, p1, err := live.attempt(act)
	if err != nil {
		t.Fatal(err)
	}
	a2, p2, _ := live.attempt(act)
	if a1.RoomID != "12345" || a1.ActorID != "67890" || a1.ReplyMID != "22222" ||
		p1.Nonce == "" || p1.Nonce != p2.Nonce || a1.ID != a2.ID {
		t.Fatalf("直播发送目标或 nonce 不稳定：%+v %+v", a1, p1)
	}
}

func TestCommentSendPlatformAck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/x/v2/reply/add" {
			t.Errorf("路径错误：%s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("表单错误：%v", err)
		}
		if r.Form.Get("oid") != "111" || r.Form.Get("parent") != "222" ||
			r.Form.Get("root") != "222" || r.Form.Get("message") != "收到" {
			t.Errorf("表单参数错误：%+v", r.Form)
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"rpid":333}}`))
	}))
	defer srv.Close()
	t.Setenv("FISH_TEST_BILI_COOKIE", "SESSDATA=x; bili_jct=y")
	c, err := NewComment(CommentOptions{
		SelfID: "999", CookieEnv: "FISH_TEST_BILI_COOKIE", APIRoot: srv.URL,
		Interval: time.Minute,
	}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{"comment_type": 1, "root": "", "parent": "222"})
	act := action.Action{Proposal: action.Proposal{
		ID: "act-1", ThreadID: "comment:111", ActorID: "999", ReplyToEventID: "comment:111:222",
		Text: "收到", Metadata: meta,
	}}
	receipt, err := c.Send(context.Background(), act)
	if err != nil || !receipt.Verified || receipt.PlatformMsgID != "333" {
		t.Fatalf("评论发送失败：%+v %v", receipt, err)
	}
}
