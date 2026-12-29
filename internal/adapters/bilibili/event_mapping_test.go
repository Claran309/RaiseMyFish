package bilibili

import (
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	oldevent "RaiseMyFish/internal/event"
)

func TestAdaptersMapMentionAndSalience(t *testing.T) {
	now := time.Now().UTC()
	live := mapLiveEvent(oldevent.Event{
		ID: "live-1", Session: "1", FromID: "2", FromName: "甲",
		Text: "@鱼 你好", At: now, CollectedAt: now,
	}, "fish", "鱼")
	if live.AddresseeID != "fish" || live.Salience < 1 || !hasTag(live.Tags, "direct") {
		t.Fatalf("直播直呼映射错误：%+v", live)
	}
	reply := mapLiveEvent(oldevent.Event{
		ID: "live-2", Session: "1", FromID: "2", FromName: "甲",
		Text: "你好", Meta: []byte(`{"reply_to_name":"鱼"}`),
		At: now, CollectedAt: now,
	}, "fish", "鱼")
	if reply.AddresseeID != "fish" || reply.Salience < 1 {
		t.Fatalf("回复鱼的消息应映射为直接指向：%+v", reply)
	}
	for _, item := range []struct {
		meta string
		text string
		want string
	}{
		{`{"reply_to_id":"123","reply_to_name":"旧昵称"}`, "你好", "123"},
		{`{"reply_to_id":"456","reply_to_name":"鱼"}`, "你好", ""},
		{`{"reply_to_name":"老王"}`, "鱼在吗", ""},
	} {
		got := mapLiveEvent(oldevent.Event{Text: item.text, Meta: []byte(item.meta)}, "123", "鱼")
		if got.AddresseeID != item.want {
			t.Fatalf("平台目标必须优先于正文昵称（meta=%s text=%s）：收到 %q，期望 %q", item.meta, item.text, got.AddresseeID, item.want)
		}
	}
	gift := mapLiveEvent(oldevent.Event{
		ID: "live-3", Session: "1", FromID: "3", FromName: "乙",
		Text: "送出礼物", Meta: []byte(`{"kind":"gift"}`), At: now, CollectedAt: now,
	}, "fish", "鱼")
	if gift.Salience < 0.85 || !hasTag(gift.Tags, "gift") {
		t.Fatalf("礼物事件显著度/tag 错误：%+v", gift)
	}
	comment := mapCommentEvent(oldevent.Event{
		ID: "comment-1", Session: "99", FromID: "2", FromName: "甲",
		Text: "鱼你好", At: now, CollectedAt: now,
	}, "fish", "鱼")
	if comment.AddresseeID != "fish" || comment.Salience < 0.9 {
		t.Fatalf("评论直呼映射错误：%+v", comment)
	}
	commentReply := mapCommentEvent(oldevent.Event{
		ID: "comment-2", Session: "99", FromID: "2", FromName: "甲",
		Text: "谢谢提醒", Meta: []byte(`{"feed":"reply","recv_actor":"fish","comment_type":1,"oid":"99","root":"10","parent":"10"}`),
		At: now, CollectedAt: now,
	}, "fish", "鱼")
	if commentReply.AddresseeID != "fish" || !hasTag(commentReply.Tags, "direct") {
		t.Fatalf("评论楼层回复自身应映射为直接指向：%+v", commentReply)
	}
	dm, keep := mapDMEvent(oldevent.Event{
		ID: "dm:100:42:9001", Session: "100:42", FromID: "42", FromName: "甲",
		Text: "随便聊聊", CollectMode: "poll",
		Meta: []byte(`{"recv_actor":"100","peer_id":"42","msg_key":"9001","collect_mode":"poll","collect_source":"session_msgs","time_trust":"platform","already_read":"false","post_baseline":"true"}`),
		At:   now, CollectedAt: now,
	})
	if !keep || dm.AddresseeID != "100" || dm.Salience < 1 || dm.Scope != event.ScopeUserPrivate || !hasTag(dm.Tags, event.TagDMReplyEligible) {
		t.Fatalf("基线后合法 DM 映射错误：%+v", dm)
	}
	backfillDM, keep := mapDMEvent(oldevent.Event{
		ID: "dm:100:42:9000", Session: "100:42", FromID: "42", FromName: "甲",
		Text: "历史补拉", CollectMode: "backfill",
		Meta: []byte(`{"recv_actor":"100","peer_id":"42","msg_key":"9000","collect_mode":"backfill","collect_source":"session_msgs","time_trust":"platform","already_read":"false","post_baseline":"false"}`),
		At:   now, CollectedAt: now,
	})
	if !keep || backfillDM.Salience != 0 || !hasTag(backfillDM.Tags, event.TagDMHistoryOnly) {
		t.Fatalf("backfill 历史 DM 必须只记历史且不具回复资格：%+v", backfillDM)
	}
}

func hasTag(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func TestCommentContextAndInteraction(t *testing.T) {
	e := mapCommentEvent(oldevent.Event{ID: "comment:9:4", Session: "9", ReplyTo: "4", Text: "同意", Meta: []byte(`{"oid":"9","comment_type":1,"parent":"4","root":"2","topic_title":"主题甲","root_text":"原文","parent_text":"前情"}`)}, "1", "鱼")
	if !strings.Contains(e.Text, "主题甲") || !strings.Contains(e.Text, "原文") || !strings.Contains(e.Text, "前情") || e.ReplyTo != "4" || e.DedupeKey != "comment:9:4" {
		t.Fatal(e.Text)
	}
	for _, k := range []string{"gift", "guard", "super_chat"} {
		meta := []byte(`{"kind":"` + k + `","price":30}`)
		v := mapLiveEvent(oldevent.Event{ID: "live:9:x", Meta: meta}, "1", "鱼")
		if !hasTag(v.Tags, k) || v.Salience < 0.85 || string(v.Payload) != string(meta) {
			t.Fatal(k)
		}
	}
}
