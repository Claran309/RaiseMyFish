package web

import (
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/runtime/shadowcog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestShadowRoutes(t *testing.T) {
	for _, active := range []bool{false, true} {
		s := &Server{mux: http.NewServeMux(), deps: Deps{Token: "fixture"}}
		s.mux.HandleFunc("GET /", s.handlePage(pageOverview))
		var worker *shadowcog.Consumer
		if active {
			worker = shadowcog.New(nil, config.Default().ShadowMemory, nil, nil)
		}
		s.MountShadow(worker)
		request := func(method, path, auth string, want int) string {
			req := httptest.NewRequest(method, path, strings.NewReader(`{"reason":"public-canary room-canary user_private-canary system-canary","source_seq":3}`))
			req.Header.Set("Authorization", auth)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			if w.Code != want || strings.Contains(w.Body.String(), "private-canary") {
				t.Fatalf("%s: %d", path, w.Code)
			}
			return w.Body.String()
		}
		const token = "Bearer fixture"
		for _, path := range []string{"status", "compare"} {
			request("GET", "/api/shadow/"+path, "", 401)
		}
		const retry = "/api/shadow/dead-jobs/retry"
		request("POST", retry, "", 401)
		request("GET", retry, token, 405)
		request("POST", retry, token, 400)
		if !strings.Contains(request("GET", "/", token, 200), "shadow-progress") {
			t.Fatal("缺影子区块")
		}
		if !strings.Contains(request("GET", "/api/shadow/compare", token, 200), `"p95_ms":null`) {
			t.Fatal("空窗")
		}
		if strings.Contains(request("GET", "/api/shadow/status", token, 200), `"enabled":true`) != active {
			t.Fatal("开关")
		}
	}
}
