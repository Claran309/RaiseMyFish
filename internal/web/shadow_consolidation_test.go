package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"RaiseMyFish/internal/core/cognition"
)

func TestConsolidationRoutes(t *testing.T) {
	s := &Server{mux: http.NewServeMux(), deps: Deps{Token: "fixture"}}
	s.mux.HandleFunc("GET /", s.handlePage(pageOverview))
	s.MountShadow(nil)
	var fail bool
	s.MountConsolidation(func(context.Context) (cognition.ConsolidationStats, error) {
		if fail {
			return cognition.ConsolidationStats{}, errors.New("account-canary")
		}
		return cognition.ConsolidationStats{Success: 2}, nil
	})
	const path = "/api/shadow/consolidation"
	for _, tc := range []struct {
		path, method, auth, want string
		code                     int
	}{
		{path, "GET", "", "", 401}, {path, "POST", "Bearer fixture", "", 405}, {path, "GET", "Bearer fixture", `"success":2`, 200}, {"/", "GET", "Bearer fixture", path, 200}, {path, "GET", "Bearer fixture", "unavailable", 503},
	} {
		fail = tc.code == 503
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) || strings.Contains(w.Body.String(), "account-canary") {
			t.Fatalf("响应错误 %d", w.Code)
		}
	}
}
