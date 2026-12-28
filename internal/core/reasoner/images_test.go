package reasoner

import (
	"strings"
	"testing"
)

func TestTurnImageIsolation(t *testing.T) {
	urls := FilterImageURLs([]string{"file:///x", "https://x", "https://x", "http://a", "https://b", "https://c", "https://d", "https://" + strings.Repeat("x", 2050)})
	if len(urls) != 4 || urls[0] != "https://x" || urls[3] != "https://c" {
		t.Fatal(urls)
	}
	v := &TurnImages{URLs: urls}
	m := []Message{{Role: "user"}, {Role: "assistant"}, {Role: "user"}, {Role: "tool"}}
	out := v.Attach(m)
	if len(m[2].ImageURLs) != 0 || len(out[2].ImageURLs) != 4 || len(out[0].ImageURLs) != 0 || v.Reject(&Error{Code: "timeout"}) || !v.Reject(&Error{Code: "http_422"}) || v.Reject(&Error{Code: "http_422"}) {
		t.Fatal(out)
	}
}
