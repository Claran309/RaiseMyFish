package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTokenlessPanelOnlyAcceptsLocalRequests(t *testing.T) {
	server := &Server{}
	handler := server.auth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		name, method, host, origin, fetchSite, remote string
		want                                          int
	}{
		{"回环读取", http.MethodGet, "127.0.0.1:18092", "", "", "127.0.0.1:41999", http.StatusNoContent},
		{"回环同源写入", http.MethodPost, "localhost:18092", "http://localhost:18092", "same-origin", "127.0.0.1:41999", http.StatusNoContent},
		{"回环命令行", http.MethodPost, "127.0.0.1:18092", "", "", "127.0.0.1:41999", http.StatusNoContent},
		{"回环但来源不同", http.MethodPost, "127.0.0.1:18092", "https://elsewhere.example", "cross-site", "127.0.0.1:41999", http.StatusUnauthorized},
		{"回环但端口不同", http.MethodPost, "localhost:18092", "http://localhost:8080", "same-site", "127.0.0.1:41999", http.StatusUnauthorized},
		{"跨站写入缺少来源", http.MethodPost, "127.0.0.1:18092", "", "cross-site", "127.0.0.1:41999", http.StatusUnauthorized},
		{"非回环 Host", http.MethodGet, "elsewhere.example", "", "", "127.0.0.1:41999", http.StatusUnauthorized},
		{"远程来源", http.MethodGet, "127.0.0.1:18092", "", "", "192.0.2.1:41999", http.StatusUnauthorized},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(test.method, "/operator", nil)
			req.Host, req.RemoteAddr = test.host, test.remote
			req.Header.Set("Origin", test.origin)
			req.Header.Set("Sec-Fetch-Site", test.fetchSite)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != test.want {
				t.Fatalf("状态码不符：取得 %d，期望 %d", res.Code, test.want)
			}
		})
	}
}
