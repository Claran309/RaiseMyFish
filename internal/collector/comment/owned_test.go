package comment

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/bili"
	"RaiseMyFish/internal/core/channel"
	coreevent "RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/event"
	"go.uber.org/zap"
)

func TestOwnedSourceDiscoversOlderAssetsAndResumesAfterRestart(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	at := now.Unix()
	var newComments atomic.Bool
	var wrongAccount atomic.Bool
	var otherAssetRequests atomic.Int64
	row := func(id, root int, ctime int64, text string) map[string]any {
		return map[string]any{
			"rpid": id, "mid": 8, "root": root, "parent": root, "ctime": ctime,
			"content": map[string]any{"message": text},
		}
	}
	encode := func(w http.ResponseWriter, data any) {
		t.Helper()
		if err := json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data}); err != nil {
			t.Error(err)
		}
	}
	oldRoot := row(201, 0, at-600, "旧楼层")
	oldRoot["rcount"] = 1
	oldChild := row(299, 201, at-500, "旧楼中楼")
	freshVideo := row(301, 0, at+60, "旧视频的新留言")
	freshDynamic := row(302, 0, at+61, "旧动态的新留言")
	freshChild := row(303, 201, at+62, "旧楼的新回复")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/x/web-interface/nav":
			mid := 42
			if wrongAccount.Load() {
				mid = 99
			}
			encode(w, map[string]any{"isLogin": true, "mid": mid, "wbi_img": map[string]string{
				"img_url": "https://i0.hdslb.com/bfs/wbi/7cd084941338484aae1ad9425b84077c.png",
				"sub_url": "https://i0.hdslb.com/bfs/wbi/4932caff0ff746eab6f01bf08b70ac45.png",
			}})
		case "/x/space/wbi/arc/search":
			aid := 1002
			if q.Get("pn") == "2" {
				aid = 1001
			}
			encode(w, map[string]any{"page": map[string]int{"count": 51},
				"list": map[string]any{"vlist": []map[string]int{{"aid": aid}}}})
		case "/x/polymer/web-dynamic/v1/feed/space":
			if q.Get("offset") == "" {
				encode(w, map[string]any{"has_more": true, "offset": "next", "items": []any{
					map[string]any{"id_str": "900", "basic": map[string]any{"comment_type": 1, "comment_id_str": "999"}},
				}})
			} else {
				encode(w, map[string]any{"items": []any{
					map[string]any{"id_str": "501", "basic": map[string]any{"comment_type": 17}},
				}})
			}
		case "/x/v2/reply":
			var rows []map[string]any
			switch q.Get("oid") {
			case "1001":
				rows = append(rows, oldRoot)
				if newComments.Load() {
					rows = append([]map[string]any{freshVideo}, rows...)
				}
			case "501":
				if newComments.Load() {
					rows = append(rows, freshDynamic)
				}
			case "999":
				otherAssetRequests.Add(1)
			}
			encode(w, map[string]any{"page": map[string]int{"count": len(rows)}, "replies": rows})
		case "/x/v2/reply/reply":
			var root map[string]any
			var rows []map[string]any
			switch q.Get("root") {
			case "301":
				root = freshVideo
			case "302":
				root = freshDynamic
			case "201":
				root = oldRoot
				rows = append(rows, oldChild)
				if newComments.Load() {
					rows = append(rows, freshChild)
				}
			}
			encode(w, map[string]any{"root": root,
				"page": map[string]int{"num": 1, "size": 20, "count": len(rows)}, "replies": rows})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	const cookie = "SESSDATA=test"
	client, err := bili.New(bili.Options{APIRoot: server.URL, Cookie: cookie, SelfMID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	cursors := inmem.New().Continuity
	open := func() *OwnedSource {
		source := NewOwnedSource(client, cookie, "42", server.URL, time.Second, cursors, zap.NewNop())
		source.now = func() time.Time { return now }
		return source
	}
	var received []string
	rejectVideo := false
	ingest := func(_ context.Context, e event.Event) error {
		if rejectVideo && e.ID == "comment:1001:301" {
			return errors.New("模拟入站失败")
		}
		var meta coreevent.CommentProvenance
		if err := json.Unmarshal(e.Meta, &meta); err != nil || meta.RecvActor != "42" ||
			meta.Parent != e.ReplyTo || meta.RemoteReplied != "false" || meta.PostBaseline != "true" {
			t.Fatalf("评论需要准确身份、回复目标与出站证据：%+v %v", meta, err)
		}
		if e.ID == "comment:1001:303" {
			var info map[string]any
			if json.Unmarshal(e.Meta, &info) != nil || info["parent_rpid"] != "201" || info["root_text"] != "旧楼层" || info["parent_text"] != "旧楼层" {
				t.Fatal("缺少楼中楼上下文")
			}
		}
		received = append(received, e.ID)
		return nil
	}
	first := open()
	if err := first.Poll(ctx, ingest); err != nil || len(received) != 0 || len(first.targets) != 3 {
		t.Fatalf("首轮需发现完整目录并只建立基线：%+v，%v，%v", first.targets, received, err)
	}
	newComments.Store(true)
	now = now.Add(time.Hour)
	restarted := open()
	rejectVideo = true
	if err := restarted.Poll(ctx, ingest); err == nil {
		t.Fatal("入站失败应报告，且游标应保留")
	}
	rejectVideo = false
	if err := restarted.Poll(ctx, ingest); err != nil {
		t.Fatal(err)
	}
	slices.Sort(received)
	want := []string{"comment:1001:301", "comment:1001:303", "comment:501:302"}
	if !slices.Equal(received, want) || otherAssetRequests.Load() != 0 {
		t.Fatalf("重启后应接续旧视频、旧动态及旧楼中楼，且不扫描无关作品：%v", received)
	}
	wrongAccount.Store(true)
	if err := open().Poll(ctx, ingest); err == nil {
		t.Fatal("凭据身份不匹配时应停止采集")
	}
	wrongAccount.Store(false)

	// 模拟已运行过一轮自有作品采集的安装，再从旧通知的最后完整轮询补切换空档。
	legacyPoll := time.Unix(at-120, 0).UTC()
	legacyNotify := legacyPoll.Add(-time.Minute)
	ownedStart := time.Unix(at+62, 0).UTC()
	cursors = inmem.New().Continuity
	for _, feed := range []string{"reply", "at"} {
		if err := cursors.SaveCursor(ctx, channel.CursorRecord{
			AccountID: "42", Channel: coreevent.ChannelComment, TargetKey: feed, Initialized: true,
			CursorTime: &legacyNotify, UpdatedAt: legacyPoll,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{ownedBaselineKey, "asset:1:1001", "asset:17:501", "asset:1:1001:root:201"} {
		if err := cursors.SaveCursor(ctx, channel.CursorRecord{
			AccountID: "42", Channel: coreevent.ChannelComment, TargetKey: key, Initialized: true,
			CursorTime: &ownedStart, UpdatedAt: ownedStart,
		}); err != nil {
			t.Fatal(err)
		}
	}
	received = nil
	if err := open().Poll(ctx, ingest); err != nil {
		t.Fatal(err)
	}
	if err := open().Poll(ctx, ingest); err != nil {
		t.Fatal(err)
	}
	slices.Sort(received)
	if !slices.Equal(received, want) {
		t.Fatalf("迁移应只补旧采集和新基线之间的评论，重启不能重补：%v", received)
	}
	if state, ok, err := cursors.LoadCursor(ctx, "42", coreevent.ChannelComment, "asset:1:1001"); err != nil ||
		!ok || state.CursorTime == nil || !state.CursorTime.Equal(ownedStart) {
		t.Fatalf("迁移不能回退现役作品水位：%+v %v", state, err)
	}
}

func TestOwnedSourceKeepsGapUntilOlderPagesAreRead(t *testing.T) {
	ctx := t.Context()
	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	const count = ownedPageBudget*pageSize + 1
	var deepPage atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		data := map[string]any{}
		if r.URL.Path == "/x/v2/reply/reply" {
			data["root"] = map[string]any{"rpid": q.Get("root"), "mid": 8}
			data["page"] = map[string]int{"num": 1, "size": 20, "count": 0}
		} else {
			pn, err := strconv.Atoi(q.Get("pn"))
			if err != nil {
				t.Error(err)
			}
			if pn > ownedPageBudget {
				deepPage.Store(true)
			}
			var replies []map[string]any
			for i := (pn - 1) * pageSize; i < min(pn*pageSize, count); i++ {
				id := count - i
				replies = append(replies, map[string]any{
					"rpid": id, "mid": 8, "ctime": base.Unix() + int64(id),
					"content": map[string]any{"message": "合成评论"},
				})
			}
			data["page"], data["replies"] = map[string]int{"count": count}, replies
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(server.Close)
	const cookie = "SESSDATA=test"
	client, err := bili.New(bili.Options{APIRoot: server.URL, Cookie: cookie, SelfMID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	cursors := inmem.New().Continuity
	source := NewOwnedSource(client, cookie, "42", server.URL, time.Second, cursors, zap.NewNop())
	source.baseline = base
	target := Target{OID: "1001", Type: TypeVideo}
	var got []string
	ingest := func(_ context.Context, e event.Event) error {
		got = append(got, e.ReplyTo)
		return nil
	}
	if err := source.pollStream(ctx, target, "", ingest); err != nil {
		t.Fatal(err)
	}
	key := "asset:1:1001"
	cur, ok, err := cursors.LoadCursor(ctx, "42", coreevent.ChannelComment, key)
	if err != nil || !ok || cur.GapReason != "asset_comment_page_limit" || !cur.CursorTime.Equal(base) || len(got) != 0 {
		t.Fatalf("未读到旧水位前不得推进或回复：%+v %d %v", cur, len(got), err)
	}
	if err := source.pollStream(ctx, target, "", ingest); err != nil {
		t.Fatal(err)
	}
	cur, ok, err = cursors.LoadCursor(ctx, "42", coreevent.ChannelComment, key)
	if err != nil || !ok || !deepPage.Load() || cur.GapReason != "" || cur.CursorSeq != strconv.Itoa(ownedReplyChecks) ||
		len(got) != ownedReplyChecks || got[0] != "1" {
		t.Fatalf("补齐后按时间推进已确认的一段：%+v %v %v", cur, got, err)
	}
}
