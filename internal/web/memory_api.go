package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/viewer"
	"RaiseMyFish/internal/obs"
)

func (s *Server) handleMemoryList(w http.ResponseWriter, r *http.Request) {
	if s.deps.Memory == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "memory_unavailable"})
		return
	}
	opStore, ok := s.deps.Memory.(memory.OperatorStore)
	if !ok {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "memory_listing_unavailable"})
		return
	}
	scope := event.Scope(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope != "" && !scope.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_scope"})
		return
	}
	includePrivate := boolQuery(r, "include_private")
	if scope == event.ScopeUserPrivate && !includePrivate {
		writeJSON(w, http.StatusOK, map[string]any{
			"items":           []memory.Item{},
			"total":           0,
			"limit":           boundedLimit(r, 20, 100),
			"offset":          nonNegIntQuery(r, "offset", 0),
			"include_private": false,
			"isolation_note":  "未开启私密记忆查看开关，查询层已自动隔离 user_private 记录。",
		})
		return
	}
	filter := memory.ListFilter{
		Query:          strings.TrimSpace(r.URL.Query().Get("q")),
		Kind:           memory.Kind(strings.TrimSpace(r.URL.Query().Get("kind"))),
		Status:         memory.Status(strings.TrimSpace(r.URL.Query().Get("status"))),
		Scope:          scope,
		IncludePrivate: includePrivate,
		ThreadID:       strings.TrimSpace(r.URL.Query().Get("thread_id")),
		OwnerID:        strings.TrimSpace(r.URL.Query().Get("owner_id")),
		Limit:          boundedLimit(r, 20, 100),
		Offset:         nonNegIntQuery(r, "offset", 0),
	}
	result, err := opStore.ListItems(r.Context(), filter)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "memory_query_failed"})
		return
	}
	type memoryListItem struct {
		memory.Item
		Protected bool `json:"protected"`
	}
	items := make([]memoryListItem, 0, len(result.Items))
	for _, it := range result.Items {
		items = append(items, memoryListItem{Item: it, Protected: memory.NeverArchive(it.Kind)})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":           items,
		"total":           result.Total,
		"limit":           filter.Limit,
		"offset":          filter.Offset,
		"include_private": includePrivate,
	})
}

func (s *Server) handleMemoryDetail(w http.ResponseWriter, r *http.Request) {
	if s.deps.Memory == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "memory_unavailable"})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "memory_id_required"})
		return
	}
	item, err := s.deps.Memory.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "memory_not_found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "memory_load_failed"})
		return
	}
	includePrivate := boolQuery(r, "include_private")
	if item.Scope == event.ScopeUserPrivate && !includePrivate {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "private_scope_requires_explicit_opt_in"})
		return
	}
	evidence, err := s.deps.Memory.Evidence(r.Context(), item.ID)
	if err != nil {
		evidence = []memory.Evidence{}
	}
	sourceEvents := make([]TriggerSummary, 0, len(item.SourceEventIDs))
	if s.deps.Events != nil {
		for _, eid := range item.SourceEventIDs {
			if ev, getErr := s.deps.Events.Get(r.Context(), eid); getErr == nil {
				sourceEvents = append(sourceEvents, TriggerSummary{
					EventID: ev.ID, ActorID: ev.ActorID, ActorName: ev.ActorName,
					Text: ev.Text, OccurredAt: ev.OccurredAt,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"item":          item,
		"evidence":      evidence,
		"source_events": sourceEvents,
		"protected":     memory.NeverArchive(item.Kind),
	})
}

func (s *Server) handleMemoryArchive(w http.ResponseWriter, r *http.Request) {
	if s.deps.Memory == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "memory_unavailable"})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "memory_id_required"})
		return
	}
	var body struct {
		Confirmed bool   `json:"confirmed"`
		Reason    string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	if !body.Confirmed {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "archive_confirmation_required"})
		return
	}
	before, err := s.deps.Memory.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "memory_not_found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "memory_load_failed"})
		return
	}
	now := s.deps.Now().UTC()
	if err := s.deps.Memory.Archive(r.Context(), id, now); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "memory_archive_failed"})
		return
	}
	after, _ := s.deps.Memory.Get(r.Context(), id)
	protected := memory.NeverArchive(before.Kind)
	archived := after.Status == memory.StatusArchived
	decision := "archived"
	message := "已归档，该条记忆已从正常召回中退出。"
	if protected && !archived {
		decision = "protected_weakened"
		message = "该类别（边界/承诺/核心/称呼）受核心规则保护，不可直接归档退出召回，已按规则降低强度。"
	}
	if s.deps.Audit != nil {
		_ = s.deps.Audit.AppendAudit(r.Context(), obs.AuditEntry{
			ID:       fmt.Sprintf("audit-mem-%d", now.UnixNano()),
			Actor:    "operator",
			Action:   "memory_archive",
			Subject:  id,
			Decision: decision,
			Detail:   strings.TrimSpace(body.Reason),
			At:       now,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"item":      after,
		"archived":  archived,
		"protected": protected,
		"message":   message,
	})
}

func (s *Server) handleViewerList(w http.ResponseWriter, r *http.Request) {
	if s.deps.Viewer == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "viewer_unavailable"})
		return
	}
	lister, ok := s.deps.Viewer.(viewer.Lister)
	if !ok {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "viewer_listing_unavailable"})
		return
	}
	scope := event.Scope(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope != "" && !scope.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_scope"})
		return
	}
	includePrivate := boolQuery(r, "include_private")
	if scope == event.ScopeUserPrivate && !includePrivate {
		writeJSON(w, http.StatusOK, map[string]any{
			"items":           []viewer.Profile{},
			"total":           0,
			"limit":           boundedLimit(r, 20, 100),
			"offset":          nonNegIntQuery(r, "offset", 0),
			"include_private": false,
			"isolation_note":  "未开启私密档案查看开关，查询层已自动隔离 user_private 记录。",
		})
		return
	}
	filter := viewer.ListFilter{
		Query:          strings.TrimSpace(r.URL.Query().Get("q")),
		Scope:          scope,
		IncludePrivate: includePrivate,
		ThreadID:       strings.TrimSpace(r.URL.Query().Get("thread_id")),
		OwnerID:        strings.TrimSpace(r.URL.Query().Get("owner_id")),
		Limit:          boundedLimit(r, 20, 100),
		Offset:         nonNegIntQuery(r, "offset", 0),
	}
	result, err := lister.ListProfiles(r.Context(), filter)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "viewer_query_failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":           result.Items,
		"total":           result.Total,
		"limit":           filter.Limit,
		"offset":          filter.Offset,
		"include_private": includePrivate,
	})
}

func boolQuery(r *http.Request, key string) bool {
	v := strings.TrimSpace(strings.ToLower(r.URL.Query().Get(key)))
	return v == "1" || v == "true" || v == "yes"
}

func nonNegIntQuery(r *http.Request, key string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 0 {
		return fallback
	}
	return v
}

func boundedLimit(r *http.Request, fallback, max int) int {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return fallback
	}
	if v > max {
		return max
	}
	return v
}
