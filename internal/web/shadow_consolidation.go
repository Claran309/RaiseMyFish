package web

import (
	"context"
	"net/http"
	"strings"
	"time"

	"RaiseMyFish/internal/core/cognition"
)

func (s *Server) MountConsolidation(read func(context.Context) (cognition.ConsolidationStats, error)) {
	s.mux.HandleFunc("GET /api/shadow/consolidation", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token := strings.TrimSpace(s.deps.Token)
		if token == "" || !s.isTokenAuthorized(r, token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		stats, err := read(ctx)
		if err != nil {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, stats)
	})
}
