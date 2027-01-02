package webtools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestW1Bocha(t *testing.T) {
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("越域") }))
	defer sink.Close()
	for _, status := range []int{200, 204, 400, 401, 429, 503, 302} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil || body["count"] != float64(5) || body["summary"] != true || body["query"] != "测试" || len(body) != 3 {
				t.Error("协议错误")
			}
			switch status {
			case 200:
				_, _ = w.Write([]byte(`{"code":200,"data":{"webPages":{"value":[{"name":"标题","url":"https://example.org","summary":"摘要","snippet":"忽略"},{"snippet":"回退","url":"https://example.org/b"},{"name":"过滤","url":"https://other.invalid"}]}}}`))
			case 204:
				_, _ = w.Write([]byte(`{"code":200,"data":{"webPages":{"value":[]}}}`))
			case 400:
				_, _ = w.Write([]byte(`{"code":400,"message":"secret"}`))
			case 302:
				http.Redirect(w, r, sink.URL, 302)
			default:
				w.WriteHeader(status)
			}
		}))
		h, err := NewHTTP(Options{URL: srv.URL, Key: "fixture", Protocol: "bocha", AllowedDomains: []string{"example.org"}})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		out, err := h.Search(t.Context(), "测试")
		srv.Close()
		code, ok, verified := SearchOutcome(out, err)
		if status == 401 && code != "auth" || status == 204 && (code != "no_results" || !ok || verified) || status == 200 && (!verified || !ok) {
			t.Fatal(status, code, ok, verified)
		}
		if status == 200 && (err != nil || !strings.Contains(out, "标题：摘要") || !strings.Contains(out, "回退") || strings.Contains(out, "忽略") || strings.Contains(out, "过滤")) || status == 204 && out != searchStatusNoResult || status >= 300 && (err == nil || strings.Contains(err.Error(), "secret")) {
			t.Fatal(status, out, err)
		}
	}
}
