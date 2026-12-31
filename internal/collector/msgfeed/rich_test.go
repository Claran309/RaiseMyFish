package msgfeed

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRichNotification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items := strings.Replace(itemJSON("1", 1, 1, "2", "3", "0", "4", ""), `"source_content":""`, `"source_content":"","pictures":[{"img_src":"https://example.test/p"}],"card":{"title":"示例","bvid":"BV1234567890"}`, 1)
		writeFeedPage(w, feedPage{items: "[" + items + "]", isEnd: true})
	}))
	defer srv.Close()
	page, err := newSource(t, srv, nil).Client.MsgfeedReplies(t.Context(), "", 0)
	if err != nil || len(page.Items) != 1 {
		t.Fatal(err)
	}
	m, _ := toMessage("reply", page.Items[0], 0, false, false, "")
	e, ok := new(Collector).toEvent(m, "8")
	var meta struct{ Pics []string }
	if !ok || json.Unmarshal(e.Meta, &meta) != nil || len(meta.Pics) != 1 || !strings.Contains(e.Text, "示例") || !strings.Contains(e.Text, "BV1234567890") {
		t.Fatal(e.Text, string(e.Meta))
	}
}
