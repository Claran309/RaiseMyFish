package bili

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCommentReplyEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, rows, author, status, outbound string
		count                                int
	}{
		{name: "完整且未回", author: "8", status: "false"},
		{name: "手机已回", author: "8", count: 1, rows: `{"rpid":201,"root":101,"parent":101,"mid":42}`, status: "true", outbound: "201"},
		{name: "只回复了别人", author: "8", count: 1, rows: `{"rpid":201,"root":101,"parent":999,"mid":42}`, status: "false"},
		{name: "缺页", author: "8", count: 2, rows: `{"rpid":201,"root":101,"parent":101,"mid":17}`, status: "unknown"},
		{name: "作者不符", author: "9", status: "unknown"},
		{name: "本账号出站归属不明", author: "8", count: 1, rows: `{"rpid":201,"root":101,"parent":0,"mid":42}`, status: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/x/v2/reply/reply" ||
					r.URL.Query().Get("root") != "101" || r.URL.Query().Get("oid") != "12" {
					t.Errorf("查错了评论楼层：%s", r.URL)
				}
				fmt.Fprintf(w, `{"code":0,"data":{"root":{"rpid":101,"member":{"mid":%s}},"replies":[%s],"page":{"num":1,"size":20,"count":%d}}}`, tc.author, tc.rows, tc.count)
			}))
			defer server.Close()
			client, err := New(Options{APIRoot: server.URL, Cookie: testCookie, SelfMID: "42"})
			if err != nil {
				t.Fatal(err)
			}
			status, id := client.CheckCommentReply(context.Background(), "42", MsgfeedItem{
				SubjectID: "12", BusinessID: 1, SourceID: "101", UserMID: "8",
			})
			if status != tc.status || id != tc.outbound {
				t.Fatalf("回复状态 = %q、%q，预期 %q、%q", status, id, tc.status, tc.outbound)
			}
		})
	}
}
