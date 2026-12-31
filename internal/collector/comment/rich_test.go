package comment

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRichComment(t *testing.T) {
	var r apiReply
	if err := json.Unmarshal([]byte(`{"rpid":3,"mid":2,"ctime":1,"content":{"pictures":[{"img_src":"https://example.test/p"},{"img_src":"file:///bad"}],"jump_url":{"BV1234567890":{"title":"示例","url":"https://example.test/j"}}}}`), &r); err != nil {
		t.Fatal(err)
	}
	e, ok, err := new(Collector).normalizeReply(Target{Type: 1, OID: "4"}, r, "poll", false)
	if err != nil || !ok || len(Pics(e.Meta)) != 1 || !strings.Contains(e.Text, "示例") || !strings.Contains(e.Text, "BV1234567890") || !strings.Contains(e.Text, "https://example.test/j") {
		t.Fatal(e.Text, string(e.Meta), err)
	}
}
