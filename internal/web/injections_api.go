package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
)

type injectionView struct {
	corecontext.TemporaryInjection
	Status           string `json:"status"`
	RemainingSeconds int64  `json:"remaining_seconds"`
}

func toInjectionView(inj corecontext.TemporaryInjection, now time.Time) injectionView {
	rem := int64(0)
	if inj.ActiveAt(now) {
		rem = int64(inj.ExpiresAt.Sub(now).Seconds())
		if rem < 0 {
			rem = 0
		}
	}
	return injectionView{
		TemporaryInjection: inj,
		Status:             inj.StatusAt(now),
		RemainingSeconds:   rem,
	}
}

func (s *Server) handleInjectionList(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.URL.Query().Get("thread_id"))
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	list, err := s.deps.Operator.ListInjections(r.Context(), threadID, intQuery(r, 100))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "injections_unavailable"})
		return
	}
	now := s.deps.Now().UTC()
	out := make([]injectionView, 0, len(list))
	activeCount := 0
	for _, inj := range list {
		view := toInjectionView(inj, now)
		if view.Status == "active" {
			activeCount++
		}
		if statusFilter != "" && view.Status != statusFilter {
			continue
		}
		out = append(out, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"injections":   out,
		"active_count": activeCount,
	})
}

func (s *Server) handleInjectionHistory(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.URL.Query().Get("thread_id"))
	if threadID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "thread_id_required", "message": "请选择要查询的场景"})
		return
	}
	history, err := s.deps.Operator.InjectionHistory(r.Context(), threadID, intQuery(r, 50))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "injection_history_unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": history})
}

type injectionPayload struct {
	ThreadID        string `json:"thread_id"`
	Kind            string `json:"kind"`
	Content         string `json:"content"`
	ExpiresAt       string `json:"expires_at"`
	DurationMinutes int    `json:"duration_minutes"`
}

func (p injectionPayload) resolveExpiry(now time.Time) (time.Time, error) {
	if raw := strings.TrimSpace(p.ExpiresAt); raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			return t.UTC(), nil
		}
		if t, err := time.Parse("2006-01-02T15:04", raw); err == nil {
			return t.UTC(), nil
		}
		return time.Time{}, errors.New("有效期时间格式无效，请使用 RFC3339 或选择时长")
	}
	if p.DurationMinutes > 0 {
		return now.Add(time.Duration(p.DurationMinutes) * time.Minute), nil
	}
	return time.Time{}, nil
}

func (s *Server) handleInjectionCreate(w http.ResponseWriter, r *http.Request) {
	var body injectionPayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body", "message": "请求 JSON 格式无效"})
		return
	}
	now := s.deps.Now().UTC()
	expiresAt, err := body.resolveExpiry(now)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_expires_at", "message": err.Error()})
		return
	}
	if expiresAt.IsZero() {
		expiresAt = now.Add(30 * time.Minute)
	}
	inj, err := s.deps.Operator.CreateInjection(r.Context(), body.ThreadID, corecontext.InjectionKind(body.Kind), body.Content, expiresAt, "operator")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "create_injection_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"injection": toInjectionView(inj, now),
	})
}

func (s *Server) handleInjectionUpdate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var body injectionPayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body", "message": "请求 JSON 格式无效"})
		return
	}
	now := s.deps.Now().UTC()
	expiresAt, err := body.resolveExpiry(now)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_expires_at", "message": err.Error()})
		return
	}
	inj, err := s.deps.Operator.UpdateInjection(r.Context(), id, body.ThreadID, corecontext.InjectionKind(body.Kind), body.Content, expiresAt, "operator")
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, corecontext.ErrInjectionNotFound) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": "update_injection_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"injection": toInjectionView(inj, now),
	})
}

func (s *Server) handleInjectionRevoke(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	inj, err := s.deps.Operator.RevokeInjection(r.Context(), id, "operator", body.Reason)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, corecontext.ErrInjectionNotFound) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": "revoke_injection_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"injection": toInjectionView(inj, s.deps.Now().UTC()),
	})
}
