package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestFreezePlugins(t *testing.T) {
	s := &Server{mux: http.NewServeMux()}
	calls := 0
	s.MountPlugins(func() any { return []string{"dice"} }, func(id, op string) error {
		calls++
		if id != "dice" {
			return errors.New("sensitive")
		}
		return nil
	})
	for _, tc := range []struct {
		method, path, token, header string
		want                        int
	}{
		{"POST", "/dice/disable", "", "", 401},
		{"GET", "", "fixture", "", 401},
		{"POST", "/dice/enable", "fixture", "wrong", 401},
		{"POST", "/dice/edit", "fixture", "fixture", 400},
		{"POST", "/unknown/reload", "fixture", "fixture", 409},
		{"GET", "", "fixture", "fixture", 200},
		{"POST", "/dice/disable", "fixture", "fixture", 200},
		{"POST", "/dice/enable", "fixture", "fixture", 200},
		{"POST", "/dice/reload", "fixture", "fixture", 200},
	} {
		s.deps.Token = tc.token
		req := httptest.NewRequest(tc.method, "http://127.0.0.1/api/plugins"+tc.path, nil)
		req.RemoteAddr = "127.0.0.1:9000"
		req.Header.Set("X-Operator-Token", tc.header)
		res := httptest.NewRecorder()
		s.Handler().ServeHTTP(res, req)
		if res.Code != tc.want || strings.Contains(res.Body.String(), "sensitive") {
			t.Fatal(tc, res.Code)
		}
	}
	if calls != 4 {
		t.Fatal(calls)
	}
	page, err := os.ReadFile("static/pages_ops.js")
	if err != nil || !strings.Contains(string(page), "/api/plugins") || !strings.Contains(string(page), "插件控制（仅本次运行）") {
		t.Fatal("插件面板缺失", err)
	}
}
