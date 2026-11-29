package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

// ContinuityController 是面板对「待核对 / 手动关闭积压」入站记录执行明确处理选择的端口。
type ContinuityController interface {
	ResolveInboundReply(ctx context.Context, eventID string, decision channel.InboundResolveDecision, actor, reason string) (channel.InboundReplyRecord, error)
}

// ContinuityItemView 是在处理账本记录上补充了原消息正文、发送者与中文状态标签的面板视图。
type ContinuityItemView struct {
	channel.InboundReplyRecord
	StatusLabel     string `json:"status_label"`
	ReadStatusLabel string `json:"read_status_label"`
	ActorID         string `json:"actor_id,omitempty"`
	ActorName       string `json:"actor_name,omitempty"`
	Text            string `json:"text,omitempty"`
}

func inboundStatusLabel(st channel.InboundReplyStatus) string {
	switch st {
	case channel.InboundPendingReply:
		return "待回复"
	case channel.InboundGenerating:
		return "生成/发送中"
	case channel.InboundRepliedAuto:
		return "自动已回复"
	case channel.InboundManualReplied:
		return "人工已处理"
	case channel.InboundNeedsReview:
		return "待核对"
	case channel.InboundIgnored:
		return "已忽略"
	default:
		return string(st)
	}
}

func readStatusLabel(st string) string {
	switch strings.TrimSpace(st) {
	case event.DMReadStatusRead:
		return "平台已读"
	case event.DMReadStatusUnread:
		return "平台未读"
	default:
		return "已读未知"
	}
}

func (s *Server) enrichContinuityItem(ctx context.Context, rec channel.InboundReplyRecord) ContinuityItemView {
	view := ContinuityItemView{
		InboundReplyRecord: rec,
		StatusLabel:        inboundStatusLabel(rec.Status),
		ReadStatusLabel:    readStatusLabel(rec.ReadStatus),
	}
	if s.deps.Events != nil && strings.TrimSpace(rec.EventID) != "" {
		if ev, err := s.deps.Events.Get(ctx, rec.EventID); err == nil {
			view.ActorID = ev.ActorID
			view.ActorName = ev.ActorName
			view.Text = ev.Text
		}
	}
	return view
}

func (s *Server) handleContinuity(w http.ResponseWriter, r *http.Request) {
	if s.deps.Continuity == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled": false,
			"summary": map[string]int{
				"pending_reply":  0,
				"manual_replied": 0,
				"needs_review":   0,
				"replied_auto":   0,
				"ignored":        0,
			},
			"items":       []ContinuityItemView{},
			"cursors":     []channel.CursorRecord{},
			"read_states": []channel.ReadStateRecord{},
		})
		return
	}
	chFilter := event.Channel(strings.TrimSpace(r.URL.Query().Get("channel")))
	statusFilter := channel.InboundReplyStatus(strings.TrimSpace(r.URL.Query().Get("status")))
	accountFilter := strings.TrimSpace(r.URL.Query().Get("account_id"))
	threadFilter := strings.TrimSpace(r.URL.Query().Get("thread_id"))
	limit := intQuery(r, 100)

	allForSummary, err := s.deps.Continuity.ListInboundReplies(r.Context(), channel.InboundReplyFilter{
		AccountID: accountFilter,
		Channel:   chFilter,
		ThreadID:  threadFilter,
		Limit:     500,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "continuity_unavailable"})
		return
	}
	summary := map[string]int{
		"pending_reply":  0,
		"generating":     0,
		"manual_replied": 0,
		"needs_review":   0,
		"replied_auto":   0,
		"ignored":        0,
	}
	for _, rec := range allForSummary {
		summary[string(rec.Status)]++
	}

	filtered, err := s.deps.Continuity.ListInboundReplies(r.Context(), channel.InboundReplyFilter{
		AccountID: accountFilter,
		Channel:   chFilter,
		Status:    statusFilter,
		ThreadID:  threadFilter,
		Limit:     limit,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "continuity_unavailable"})
		return
	}
	items := make([]ContinuityItemView, 0, len(filtered))
	for _, rec := range filtered {
		items = append(items, s.enrichContinuityItem(r.Context(), rec))
	}
	cursors, _ := s.deps.Continuity.ListCursors(r.Context(), accountFilter, chFilter)
	if cursors == nil {
		cursors = []channel.CursorRecord{}
	}
	readStates, _ := s.deps.Continuity.ListReadStates(r.Context(), accountFilter, chFilter)
	if readStates == nil {
		readStates = []channel.ReadStateRecord{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":     true,
		"summary":     summary,
		"items":       items,
		"cursors":     cursors,
		"read_states": readStates,
	})
}

func (s *Server) handleContinuityResolve(w http.ResponseWriter, r *http.Request) {
	if s.deps.ContinuityControl == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "continuity_control_unavailable"})
		return
	}
	eventID := strings.TrimSpace(r.PathValue("id"))
	if eventID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_event_id"})
		return
	}
	var req struct {
		Decision string `json:"decision"`
		Actor    string `json:"actor"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	decision, err := channel.ParseInboundResolveDecision(req.Decision)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_decision", "message": err.Error()})
		return
	}
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "operator"
	}
	updated, err := s.deps.ContinuityControl.ResolveInboundReply(r.Context(), eventID, decision, actor, strings.TrimSpace(req.Reason))
	if err != nil {
		if errors.Is(err, channel.ErrContinuityNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": err.Error()})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "resolve_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"item": s.enrichContinuityItem(r.Context(), updated),
	})
}
