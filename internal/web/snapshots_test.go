package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
)

func TestSnapshotPrivacy(t *testing.T) {
	db := inmem.New()
	s := &Server{deps: Deps{Contexts: db.Contexts, Token: "owner"}, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /api/snapshots", s.handleSnapshots)
	for i, id := range []string{"live:room", "dm:peer", "qq:private:peer", "qq:bot:private:peer", "unknown", "live:mixed"} {
		snap := cc.Snapshot{ID: id, ThreadID: id, CreatedAt: time.Unix(int64(i), 0)}
		if i > 0 {
			snap.Triggers = []cc.Trigger{{Text: "hidden"}}
		}
		if id == "live:mixed" {
			snap.RecentTurns = []cc.RecentTurn{{Scope: event.ScopeUserPrivate}}
		}
		if err := db.Contexts.SaveSnapshot(t.Context(), snap); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		query, token string
		status       int
		want         string
	}{
		{"limit=1", "owner", 200, "live:room"},
		{"", "owner", 200, "live:room"},
		{"thread_id=dm:peer", "owner", 200, "[]"},
		{"thread_id=qq:bot:private:peer", "owner", 200, "[]"},
		{"include_private=1", "owner", 200, "live:room"},
		{"include_private=true", "", 401, ""},
		{"include_private=true", "wrong", 401, ""},
		{"include_private=true&thread_id=dm:peer", "owner", 200, "hidden"},
		{"include_private=true", "unconfigured", 403, ""},
	} {
		if tc.token == "unconfigured" {
			s.deps.Token = ""
		}
		r := httptest.NewRequest("GET", "http://localhost/api/snapshots?"+tc.query, nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("X-Operator-Token", tc.token)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != tc.status || !strings.Contains(body, tc.want) || strings.Contains(body, "hidden") != (tc.want == "hidden") {
			t.Errorf("%s: %d %s", tc.query, w.Code, body)
		}
	}
}
