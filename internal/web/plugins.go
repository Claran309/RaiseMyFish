package web

import (
	"net/http"
	"strings"

	"RaiseMyFish/internal/core/plugin"
)

// MountPlugins 仅在启动阶段挂载。禁止无令牌的本机免鉴权模式管理插件。
func (s *Server) MountPlugins(status func() any, control func(string, string) error) {
	handle := func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(s.deps.Token) == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			id, op := r.PathValue("id"), r.PathValue("op")
			if !plugin.ValidID(id) || (op != "enable" && op != "disable" && op != "reload") {
				http.Error(w, "invalid", http.StatusBadRequest)
				return
			}
			if err := control(id, op); err != nil {
				http.Error(w, "plugin_control_failed", http.StatusConflict)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, status())
	}
	s.mux.HandleFunc("GET /api/plugins", handle)
	s.mux.HandleFunc("POST /api/plugins/{id}/{op}", handle)
}
