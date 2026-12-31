package dm

import (
	"strings"
	"testing"
)

func TestRichShares(t *testing.T) {
	for _, typ := range []string{"7", "11", "12", "13", "14"} {
		s, imgs := describeMedia(typ, `{"title":"标题","desc":"摘要","url":"https://example.test/link","cover":"https://example.test/p","pic":"file:///bad"}`)
		if !strings.Contains(s, "标题") || !strings.Contains(s, "摘要") || !strings.Contains(s, "https://example.test/link") || len(imgs) != 1 || imgs[0] != "https://example.test/p" {
			t.Errorf("%s %s %v", typ, s, imgs)
		}
	}
	for typ, w := range map[string]string{"3": "语音", "5": "撤回", "14": "表情", "18": "系统"} {
		if s, _ := describeMedia(typ, "{"); !strings.Contains(s, w) {
			t.Error(typ, s)
		}
	}
}

func TestRevisionArrayCover(t *testing.T) {
	_, imgs := describeMedia("7", `{"cover":["https://example.test/a","file:///bad","https://example.test/a","https://example.test/b"],"url":"https://example.test/link","other":["https://example.test/c"]}`)
	if strings.Join(imgs, ",") != "https://example.test/a,https://example.test/b" {
		t.Fatal(imgs)
	}
}
