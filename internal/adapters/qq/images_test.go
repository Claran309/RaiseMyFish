package qq

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCQImages(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{"[CQ:image,file=x,url=https://example.test/i?a=1&amp;b=2]", []string{"https://example.test/i?a=1&b=2"}},
		{"[CQ:image,url=file:///a][CQ:image,url=data:abc]", nil},
		{"[CQ:image,url=http://a][CQ:image,url=https://b][CQ:image,url=http://c][CQ:image,url=http://d][CQ:image,url=http://e]", []string{"http://a", "https://b", "http://c", "http://d"}},
	} {
		c := Channel{selfID: "1"}
		e, ok, err := c.mapEvent(oneBotEvent{PostType: "message", MessageType: "private", UserID: "2", MessageID: "3", RawMessage: tc.raw})
		var m struct{ Images []string }
		if err != nil || !ok || json.Unmarshal(e.Payload, &m) != nil || !slices.Equal(m.Images, tc.want) || e.Text != strings.Repeat("【图片】", strings.Count(tc.raw, "[CQ:image")) {
			t.Errorf("%v %q %v", err, e.Text, m.Images)
		}
	}
}
