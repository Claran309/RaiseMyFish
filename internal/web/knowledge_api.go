package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"RaiseMyFish/internal/knowledge"
	"RaiseMyFish/internal/obs"
)

// KnowledgeManager 是运维面板浏览、校验、保存与重载梗库/知识文件的最小端口。
type KnowledgeManager interface {
	Dir() string
	SnapshotInfo() (knowledge.SnapshotInfo, error)
	ListEntries(knowledge.EntryFilter) knowledge.EntryListResult
	GetEntry(string) (knowledge.EntryRecord, bool)
	UpsertEntry(context.Context, knowledge.EntryInput, bool) (knowledge.SaveResult, error)
	Reload(context.Context) error
}

func (s *Server) handleKnowledgeList(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"available":   false,
			"live_reload": false,
			"total":       0,
			"files":       []string{},
			"items":       []knowledge.EntryRecord{},
			"note":        "当前未装配知识目录，请在配置中设置 knowledge.dir 后重启。",
		})
		return
	}
	filter := knowledge.EntryFilter{
		Query:      strings.TrimSpace(r.URL.Query().Get("q")),
		File:       strings.TrimSpace(r.URL.Query().Get("file")),
		Channel:    strings.TrimSpace(r.URL.Query().Get("channel")),
		Visibility: strings.TrimSpace(r.URL.Query().Get("visibility")),
		Limit:      boundedLimit(r, 30, 100),
		Offset:     nonNegIntQuery(r, "offset", 0),
	}
	res := s.deps.Knowledge.ListEntries(filter)
	note := "保存后会自动触发内存快照热重载，回复召回立即生效。"
	if !s.deps.KnowledgeLive {
		note = "当前进程未启用知识召回（knowledge.enabled=false）；可编辑磁盘文件，但需开启配置并重启后才会进入回复。"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available":   true,
		"live_reload": s.deps.KnowledgeLive,
		"revision":    res.Revision,
		"total":       res.Total,
		"limit":       filter.Limit,
		"offset":      filter.Offset,
		"files":       res.Files,
		"items":       res.Items,
		"note":        note,
	})
}

func (s *Server) handleKnowledgeDetail(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "knowledge_unavailable"})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	rec, ok := s.deps.Knowledge.GetEntry(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "knowledge_not_found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entry":       rec,
		"live_reload": s.deps.KnowledgeLive,
	})
}

func (s *Server) handleKnowledgeCreate(w http.ResponseWriter, r *http.Request) {
	s.handleKnowledgeUpsert(w, r, true)
}

func (s *Server) handleKnowledgeUpdate(w http.ResponseWriter, r *http.Request) {
	s.handleKnowledgeUpsert(w, r, false)
}

func (s *Server) handleKnowledgeUpsert(w http.ResponseWriter, r *http.Request, createOnly bool) {
	if s.deps.Knowledge == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "knowledge_unavailable"})
		return
	}
	var input knowledge.EntryInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body", "message": "请求 JSON 格式无效"})
		return
	}
	if !createOnly {
		pathID := strings.TrimSpace(r.PathValue("id"))
		if pathID != "" {
			input.ID = pathID
		}
	}
	res, err := s.deps.Knowledge.UpsertEntry(r.Context(), input, createOnly)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "validation_or_save_failed", "message": err.Error()})
		return
	}
	effectStatus := "effective_now"
	effectMessage := "已保存并热重载生效（版本 " + shortRev(res.Revision) + "）。"
	if !res.Reloaded {
		effectStatus = "reload_required"
		effectMessage = "已写入文件，但自动重载失败，需要手动重新加载：" + res.ReloadError
	} else if !s.deps.KnowledgeLive {
		effectStatus = "restart_or_enable_required"
		effectMessage = "已写入原知识文件并刷新预览（版本 " + shortRev(res.Revision) + "），但当前进程未启用知识召回，需开启 knowledge.enabled 并重启后在回复中生效。"
	}
	if s.deps.Audit != nil {
		actName := "knowledge_updated"
		if createOnly {
			actName = "knowledge_created"
		}
		now := s.deps.Now().UTC()
		_ = s.deps.Audit.AppendAudit(r.Context(), obs.AuditEntry{
			ID:       fmt.Sprintf("audit-know-%d", now.UnixNano()),
			Actor:    "operator",
			Action:   actName,
			Subject:  res.Entry.ID,
			Decision: effectStatus,
			Detail:   res.Entry.File,
			At:       now,
		})
	}
	statusCode := http.StatusOK
	if createOnly {
		statusCode = http.StatusCreated
	}
	writeJSON(w, statusCode, map[string]any{
		"entry":          res.Entry,
		"reloaded":       res.Reloaded,
		"live_reload":    s.deps.KnowledgeLive,
		"revision":       res.Revision,
		"reload_error":   res.ReloadError,
		"effect_status":  effectStatus,
		"effect_message": effectMessage,
	})
}

func (s *Server) handleKnowledgeReload(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "knowledge_unavailable"})
		return
	}
	if err := s.deps.Knowledge.Reload(r.Context()); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "reload_failed", "message": err.Error()})
		return
	}
	info, _ := s.deps.Knowledge.SnapshotInfo()
	msg := "知识快照已重新加载生效（共 " + fmt.Sprint(info.Entries) + " 条，版本 " + shortRev(info.Revision) + "）。"
	if !s.deps.KnowledgeLive {
		msg = "磁盘预览已重新加载（共 " + fmt.Sprint(info.Entries) + " 条），但当前进程未开启知识召回。"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reloaded":       true,
		"live_reload":    s.deps.KnowledgeLive,
		"entries":        info.Entries,
		"revision":       info.Revision,
		"effect_message": msg,
	})
}

func shortRev(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}
