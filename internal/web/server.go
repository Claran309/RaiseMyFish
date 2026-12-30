// Package web 提供主人运维面板与解释 API；页面无编译期保护，必须有包含断言测试。
package web

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/viewer"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
)

// AccountLister 是账号健康页的可选端口。
type AccountLister interface {
	ListAccounts(context.Context, int) ([]Account, error)
}

// ChannelModeController 是「账号与通道」页独立运行开关的可选端口。
type ChannelModeController interface {
	SetChannelMode(ctx context.Context, ch event.Channel, mode channel.RunMode, actor, reason string) (Account, error)
}

// WatchController 是运维面板启停后台看播的可选端口。
type WatchController interface {
	StartWatch(ctx context.Context, actor, reason string) (any, error)
	StopWatch(ctx context.Context, actor, reason string) (any, error)
}

// WatchModalityController 支持独立保存视觉和语音选择，包括后台看播停用期间。
type WatchModalityController interface {
	SetWatchModality(ctx context.Context, modality string, enabled bool) error
}

func (s *Server) watchModalityControl() WatchModalityController {
	ctrl, _ := s.deps.WatchControl.(WatchModalityController)
	return ctrl
}

// ShutdownController 是运维面板优雅关闭 fishd 进程的可选端口。
type ShutdownController interface {
	RequestShutdown(ctx context.Context, actor, reason string) error
}

// LiveRoomProactiveController 是运维面板控制直播主动接话独立开关的可选端口。
type LiveRoomProactiveController interface {
	LiveRoomProactive() bool
	SetLiveRoomProactive(ctx context.Context, enabled bool, actor, reason string) (bool, error)
}

// AccountCapabilities 标明账号管理能力接线状态，未接通流程在界面明确标注。
type AccountCapabilities struct {
	QRLogin bool   `json:"qr_login"`
	Renew   bool   `json:"renew"`
	Switch  bool   `json:"switch"`
	Note    string `json:"note"`
}

// Account 是面板展示的脱敏账号与通道健康摘要；绝不包含 cookie/token 等凭据原文。
type Account struct {
	ID                 string              `json:"id"`
	Channel            string              `json:"channel,omitempty"`
	Platform           string              `json:"platform"`
	DisplayName        string              `json:"display_name"`
	Configured         bool                `json:"configured"`
	CanControl         bool                `json:"can_control"`
	RunMode            string              `json:"run_mode,omitempty"`
	AutoReplySince     *time.Time          `json:"auto_reply_since,omitempty"`
	GlobalPaused       bool                `json:"global_paused"`
	UnconfiguredReason string              `json:"unconfigured_reason,omitempty"`
	ModeLockedReason   string              `json:"mode_locked_reason,omitempty"`
	ModeUpdatedAt      *time.Time          `json:"mode_updated_at,omitempty"`
	ModeUpdatedBy      string              `json:"mode_updated_by,omitempty"`
	Status             string              `json:"status"`
	ChannelStatus      string              `json:"channel_status,omitempty"`
	LoginStatus        string              `json:"login_status,omitempty"`
	CredentialSource   string              `json:"credential_source,omitempty"`
	RoomID             string              `json:"room_id,omitempty"`
	HealthNote         string              `json:"health_note"`
	LastCheckedAt      *time.Time          `json:"last_checked_at,omitempty"`
	LastEventAt        *time.Time          `json:"last_event_at,omitempty"`
	Reconnects         int                 `json:"reconnects"`
	Capabilities       AccountCapabilities `json:"capabilities"`
}

// Deps 是 Web 服务依赖。
type Deps struct {
	Addr              string
	Token             string
	DryRun            bool
	Operator          *operator.Service
	Events            event.Log
	Scenes            scene.Store
	Contexts          corecontext.Store
	Actions           action.Ledger
	Attention         attention.Store
	Self              self.Repository
	Memory            memory.Repository
	Viewer            viewer.Store
	Knowledge         KnowledgeManager
	KnowledgeLive     bool
	Approvals         operator.Store
	Audit             obs.AuditStore
	Usage             obs.UsageStore
	Billing           obs.PricingCatalog
	BillingStatus     func() self.Billing
	Metrics           *obs.Metrics
	Accounts          AccountLister
	ChannelControl    ChannelModeController
	Continuity        channel.ContinuityStore
	ContinuityControl ContinuityController
	Ready             func(context.Context) error
	Now               func() time.Time
	StartedAt         time.Time
	WatchStatus       func() any
	WatchControl      WatchController
	Shutdown          ShutdownController
	LiveDirectOnly    bool
	LiveRoomProactive LiveRoomProactiveController
}

// Server 是 net/http 运维面板。
type Server struct {
	deps          Deps
	startedAt     time.Time
	sessionSecret []byte
	mux           *http.ServeMux
	http          *http.Server
}

// New 构造 Web 服务。
func New(deps Deps) (*Server, error) {
	if deps.Operator == nil || deps.Events == nil || deps.Scenes == nil ||
		deps.Contexts == nil || deps.Actions == nil || deps.Approvals == nil {
		return nil, errors.New("web 依赖不完整")
	}
	if strings.TrimSpace(deps.Addr) == "" {
		deps.Addr = "127.0.0.1:8090"
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	started := deps.StartedAt
	if started.IsZero() {
		started = deps.Now().UTC()
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	s := &Server{deps: deps, startedAt: started.UTC(), sessionSecret: secret, mux: http.NewServeMux()}
	s.routes()
	s.http = &http.Server{Addr: deps.Addr, Handler: s.auth(s.mux), ReadHeaderTimeout: 5 * time.Second}
	return s, nil
}

// Handler 返回测试/嵌入用 handler。
func (s *Server) Handler() http.Handler { return s.auth(s.mux) }

// Run 启动 HTTP 服务；ctx 取消时优雅关闭。
func (s *Server) Run(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- s.http.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return s.http.Shutdown(shutdown)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	s.mux.HandleFunc("GET /readyz", s.handleReady)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)

	// 鉴权与登录入口
	s.mux.HandleFunc("GET /login", s.handleLoginPage)
	s.mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	s.mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)

	// 页面路由
	s.mux.HandleFunc("GET /", s.handlePage(pageOverview))
	s.mux.HandleFunc("GET /scenes", s.handlePage(pageScenes))
	s.mux.HandleFunc("GET /messages", s.handlePage(pageMessages))
	s.mux.HandleFunc("GET /self", s.handlePage(pageSelf))
	s.mux.HandleFunc("GET /actions", s.handlePage(pageActions))
	s.mux.HandleFunc("GET /approvals", s.handlePage(pageApprovals))
	s.mux.HandleFunc("GET /growth", s.handlePage(pageGrowth))
	s.mux.HandleFunc("GET /memory", s.handlePage(pageMemory))
	s.mux.HandleFunc("GET /knowledge", s.handlePage(pageKnowledge))
	s.mux.HandleFunc("GET /logs", s.handlePage(pageLogs))
	s.mux.HandleFunc("GET /accounts", s.handlePage(pageAccounts))
	s.mux.HandleFunc("GET /why", s.handlePage(pageWhy))
	s.mux.HandleFunc("GET /operator", s.handlePage(pageOperator))

	// 运行与观测 API
	s.mux.HandleFunc("GET /api/overview", s.handleOverview)
	s.mux.HandleFunc("GET /api/status", s.handleStatus)
	s.mux.HandleFunc("GET /api/usage", s.handleUsage)
	s.mux.HandleFunc("GET /api/scenes", s.handleScenes)
	s.mux.HandleFunc("GET /api/messages", s.handleMessages)
	s.mux.HandleFunc("GET /api/self", s.handleSelf)
	s.mux.HandleFunc("GET /api/actions", s.handleActions)
	s.mux.HandleFunc("GET /api/approvals", s.handleApprovals)
	s.mux.HandleFunc("POST /api/approvals/{id}/approve", s.handleApprove)
	s.mux.HandleFunc("POST /api/approvals/{id}/reject", s.handleReject)
	s.mux.HandleFunc("GET /api/growth/pending", s.handlePendingGrowth)
	s.mux.HandleFunc("POST /api/growth/{id}/approve", s.handleApproveGrowth)
	s.mux.HandleFunc("POST /api/growth/{id}/reject", s.handleRejectGrowth)
	s.mux.HandleFunc("GET /api/logs", s.handleLogs)
	s.mux.HandleFunc("GET /api/accounts", s.handleAccounts)
	s.mux.HandleFunc("POST /api/accounts/{channel}/mode", s.handleAccountChannelMode)
	s.mux.HandleFunc("GET /api/continuity", s.handleContinuity)
	s.mux.HandleFunc("POST /api/continuity/{id}/resolve", s.handleContinuityResolve)
	s.mux.HandleFunc("GET /api/explain", s.handleExplain)
	s.mux.HandleFunc("GET /api/snapshots", s.handleSnapshots)

	// 长期记忆与观众档案 API
	s.mux.HandleFunc("GET /api/memory", s.handleMemoryList)
	s.mux.HandleFunc("GET /api/memory/{id}", s.handleMemoryDetail)
	s.mux.HandleFunc("POST /api/memory/{id}/archive", s.handleMemoryArchive)
	s.mux.HandleFunc("GET /api/viewers", s.handleViewerList)

	// 梗库 / 知识库 API
	s.mux.HandleFunc("GET /api/knowledge", s.handleKnowledgeList)
	s.mux.HandleFunc("GET /api/knowledge/{id}", s.handleKnowledgeDetail)
	s.mux.HandleFunc("POST /api/knowledge", s.handleKnowledgeCreate)
	s.mux.HandleFunc("PUT /api/knowledge/{id}", s.handleKnowledgeUpdate)
	s.mux.HandleFunc("POST /api/knowledge/reload", s.handleKnowledgeReload)

	// 主人控制与临时注入 API
	s.mux.HandleFunc("POST /api/operator/ask", s.handleOperatorAsk)
	s.mux.HandleFunc("GET /api/operator/messages", s.handleOperatorMessages)
	s.mux.HandleFunc("POST /api/operator/pause", s.handlePause)
	s.mux.HandleFunc("POST /api/operator/resume", s.handleResume)
	s.mux.HandleFunc("POST /api/operator/watch/start", s.handleWatchStart)
	s.mux.HandleFunc("POST /api/operator/watch/stop", s.handleWatchStop)
	s.mux.HandleFunc("POST /api/operator/watch/modality", s.handleWatchModality)
	s.mux.HandleFunc("POST /api/operator/live_room_proactive", s.handleLiveRoomProactive)
	s.mux.HandleFunc("POST /api/operator/shutdown", s.handleShutdown)
	s.mux.HandleFunc("POST /api/operator/inject_presence", s.handleInjectPresence)
	s.mux.HandleFunc("POST /api/operator/mode", s.handleMode)
	s.mux.HandleFunc("GET /api/operator/injections", s.handleInjectionList)
	s.mux.HandleFunc("GET /api/operator/injections/history", s.handleInjectionHistory)
	s.mux.HandleFunc("POST /api/operator/injections", s.handleInjectionCreate)
	s.mux.HandleFunc("PUT /api/operator/injections/{id}", s.handleInjectionUpdate)
	s.mux.HandleFunc("POST /api/operator/injections/{id}/revoke", s.handleInjectionRevoke)
}

type pageKind string

const (
	pageOverview  pageKind = "overview"
	pageScenes    pageKind = "scenes"
	pageMessages  pageKind = "messages"
	pageSelf      pageKind = "self"
	pageActions   pageKind = "actions"
	pageApprovals pageKind = "approvals"
	pageGrowth    pageKind = "growth"
	pageMemory    pageKind = "memory"
	pageKnowledge pageKind = "knowledge"
	pageLogs      pageKind = "logs"
	pageAccounts  pageKind = "accounts"
	pageWhy       pageKind = "why"
	pageOperator  pageKind = "operator"
)

func (s *Server) handlePage(page pageKind) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(renderPage(page, strings.TrimSpace(s.deps.Token) != "")))
	}
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if s.deps.Ready != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.deps.Ready(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	if s.deps.Metrics == nil {
		_, _ = w.Write([]byte("# metrics disabled\n"))
		return
	}
	snap := s.deps.Metrics.Snapshot()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = fmt.Fprintf(w, "fish_events_in_total %d\n", snap.EventsIn)
	_, _ = fmt.Fprintf(w, "fish_events_deduped_total %d\n", snap.EventsDeduped)
	_, _ = fmt.Fprintf(w, "fish_opportunities_total %d\n", snap.Opportunities)
	_, _ = fmt.Fprintf(w, "fish_actions_acked_total %d\n", snap.ActionsAcked)
	_, _ = fmt.Fprintf(w, "fish_actions_failed_total %d\n", snap.ActionsFailed)
	_, _ = fmt.Fprintf(w, "fish_actions_resumed_total %d\n", snap.ActionsResumed)
	_, _ = fmt.Fprintf(w, "fish_opportunity_retries_total %d\n", snap.Retries)
	_, _ = fmt.Fprintf(w, "fish_opportunity_dead_total %d\n", snap.Dead)
	_, _ = fmt.Fprintf(w, "fish_watch_failures_total %d\n", snap.WatchFailures)
	_, _ = fmt.Fprintf(w, "fish_memory_extracted_total %d\n", snap.MemoryExtracted)
	_, _ = fmt.Fprintf(w, "fish_memory_budgeted_total %d\n", snap.MemoryBudgeted)
	_, _ = fmt.Fprintf(w, "fish_memory_skipped_total %d\n", snap.MemorySkipped)
	_, _ = fmt.Fprintf(w, "fish_memory_episodes_total %d\n", snap.MemoryEpisodes)
	_, _ = fmt.Fprintf(w, "fish_queue_depth %d\n", snap.QueueDepth)
	for name, latency := range snap.Latency {
		_, _ = fmt.Fprintf(w, "fish_latency_p50_ms{stage=%q} %.3f\n", name, latency.P50.Seconds()*1000)
		_, _ = fmt.Fprintf(w, "fish_latency_p95_ms{stage=%q} %.3f\n", name, latency.P95.Seconds()*1000)
	}
	for purpose, usage := range snap.LLMTokens {
		_, _ = fmt.Fprintf(w, "fish_llm_calls_total{purpose=%q} %d\n", purpose, usage.Calls)
		_, _ = fmt.Fprintf(w, "fish_llm_prompt_tokens_total{purpose=%q} %d\n", purpose, usage.Prompt)
		_, _ = fmt.Fprintf(w, "fish_llm_cached_prompt_tokens_total{purpose=%q} %d\n", purpose, usage.CachedPrompt)
		_, _ = fmt.Fprintf(w, "fish_llm_completion_tokens_total{purpose=%q} %d\n", purpose, usage.Completion)
		_, _ = fmt.Fprintf(w, "fish_llm_unknown_usage_calls_total{purpose=%q} %d\n", purpose, usage.UnknownCalls)
	}
	if len(snap.NonDeliveryReasons) > 0 {
		reasons := make([]string, 0, len(snap.NonDeliveryReasons))
		for reason := range snap.NonDeliveryReasons {
			reasons = append(reasons, reason)
		}
		sort.Strings(reasons)
		for _, reason := range reasons {
			_, _ = fmt.Fprintf(w, "fish_non_delivery_total{reason=%q} %d\n", reason, snap.NonDeliveryReasons[reason])
		}
	}
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	status, err := s.deps.Operator.Status(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "status_unavailable"})
		return
	}
	report, _ := s.usageReport(r.Context(), obs.UsageQuery{})
	pendingCurrent, pendingHistorical := s.pendingApprovalCounts(r.Context())
	activeInjections := 0
	if list, err := s.deps.Operator.ListInjections(r.Context(), "", 100); err == nil {
		now := s.deps.Now().UTC()
		for _, inj := range list {
			if inj.ActiveAt(now) {
				activeInjections++
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":                             status.Mode,
		"paused":                           status.Paused,
		"presence":                         status.Presence,
		"self_state":                       status.State,
		"metrics":                          status.Metrics,
		"usage":                            report,
		"pending_approvals":                status.PendingApprovals,
		"pending_current":                  pendingCurrent,
		"pending_historical":               pendingHistorical,
		"active_injections":                activeInjections,
		"retry_dead":                       s.retryDead(r),
		"watch":                            s.watchStatus(),
		"watch_control_available":          s.deps.WatchControl != nil,
		"watch_modality_control_available": s.watchModalityControl() != nil,
		"shutdown_available":               s.deps.Shutdown != nil,
		"dry_run":                          s.deps.DryRun,
		"started_at":                       s.startedAt,
		"recent_confirmed_by_channel":      s.recentConfirmedByChannel(r.Context()),
		"recent_receipts_summary":          s.recentReceiptsSummary(r.Context()),
	})
}

func (s *Server) recentConfirmedByChannel(ctx context.Context) map[event.Channel]int {
	lister, ok := s.deps.Actions.(action.Lister)
	if !ok {
		return nil
	}
	actions, err := lister.ListActions(ctx, action.StatusAcked, 100)
	if err != nil {
		return nil
	}
	counts := make(map[event.Channel]int)
	for _, act := range actions {
		counts[act.Channel]++
	}
	return counts
}

func (s *Server) recentReceiptsSummary(ctx context.Context) map[string]int {
	out := map[string]int{"real": 0, "dry_run": 0, "unverified": 0}
	lister, ok := s.deps.Actions.(action.Lister)
	if !ok {
		return out
	}
	actions, err := lister.ListActions(ctx, action.StatusAcked, 100)
	if err != nil {
		return out
	}
	for _, act := range actions {
		view := s.enrichAction(ctx, act)
		switch view.ReceiptKind {
		case "real":
			out["real"]++
		case "dry_run":
			out["dry_run"]++
		default:
			out["unverified"]++
		}
	}
	return out
}

func (s *Server) handleScenes(w http.ResponseWriter, r *http.Request) {
	limit := intQuery(r, 50)
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	channelFilter := strings.TrimSpace(r.URL.Query().Get("channel"))
	threads, err := s.deps.Scenes.ListThreads(r.Context(), limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scenes_unavailable"})
		return
	}
	now := s.deps.Now().UTC()
	activeInjByThread := map[string]int{}
	if injs, err := s.deps.Operator.ListInjections(r.Context(), "", 200); err == nil {
		for _, inj := range injs {
			if inj.ActiveAt(now) {
				activeInjByThread[inj.ThreadID]++
			}
		}
	}
	out := make([]map[string]any, 0, len(threads))
	for _, thread := range threads {
		if channelFilter != "" && string(thread.Channel) != channelFilter {
			continue
		}
		sc, err := s.deps.Scenes.Load(r.Context(), thread.ID)
		if err != nil {
			continue
		}
		digest := scene.Digest(sc, now)
		if q != "" {
			hay := strings.ToLower(thread.ID + " " + thread.Title + " " + thread.RoomID + " " + thread.PeerID + " " + digest)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, map[string]any{
			"thread":            thread,
			"version":           sc.Version,
			"digest":            digest,
			"participants":      len(sc.Participants),
			"open_questions":    len(scene.OpenQuestionsFor(sc)),
			"active_injections": activeInjByThread[thread.ID],
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"scenes": out})
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.URL.Query().Get("thread_id"))
	channelFilter := strings.TrimSpace(r.URL.Query().Get("channel"))
	scopeFilter := strings.TrimSpace(r.URL.Query().Get("scope"))
	kindFilter := strings.TrimSpace(r.URL.Query().Get("kind"))
	actorFilter := strings.TrimSpace(r.URL.Query().Get("actor_id"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := intQuery(r, 80)

	evQuery := event.Query{ThreadIDs: nonEmpty(threadID), Limit: max(limit*3, 200)}
	if channelFilter != "" {
		evQuery.Channels = []event.Channel{event.Channel(channelFilter)}
	}
	if kindFilter != "" {
		evQuery.Kinds = []event.Kind{event.Kind(kindFilter)}
	}
	if actorFilter != "" {
		evQuery.ActorIDs = []string{actorFilter}
	}
	events, err := s.deps.Events.List(r.Context(), evQuery)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "events_unavailable"})
		return
	}
	relatedByEvent := s.relatedActionsByEvent(r.Context(), threadID)
	// 按最新倒序展示，便于运营优先看到最近消息。
	out := make([]map[string]any, 0, min(len(events), limit))
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if !matchMessageFilter(e, channelFilter, scopeFilter, kindFilter, actorFilter, q) {
			continue
		}
		related := relatedByEvent[e.ID]
		if related == nil {
			related = []RelatedActionLink{}
		}
		item := map[string]any{
			"id":              e.ID,
			"seq":             e.Seq,
			"thread_id":       e.ThreadID,
			"channel":         e.Channel,
			"actor_id":        e.ActorID,
			"actor_name":      e.ActorName,
			"addressee_id":    e.AddresseeID,
			"reply_to":        e.ReplyTo,
			"kind":            e.Kind,
			"text":            e.Text,
			"at":              e.OccurredAt,
			"scope":           e.Scope,
			"related_actions": related,
		}
		if s.deps.Continuity != nil && (e.Channel == event.ChannelDM || e.Channel == event.ChannelComment) {
			if rec, cerr := s.deps.Continuity.GetInboundReply(r.Context(), e.ID); cerr == nil {
				item["continuity"] = map[string]any{
					"status":              rec.Status,
					"status_label":        inboundStatusLabel(rec.Status),
					"read_status":         rec.ReadStatus,
					"read_status_label":   readStatusLabel(rec.ReadStatus),
					"reason_code":         rec.ReasonCode,
					"reason_detail":       rec.ReasonDetail,
					"cursor_snapshot":     rec.CursorSnapshot,
					"remote_outbound_id":  rec.RemoteOutboundID,
					"remote_outbound_seq": rec.RemoteOutboundSeq,
					"action_id":           rec.ActionID,
				}
			}
		}
		out = append(out, item)
		if len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out})
}

func (s *Server) handleSelf(w http.ResponseWriter, r *http.Request) {
	status, err := s.deps.Operator.Status(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "self_unavailable"})
		return
	}
	resp := map[string]any{
		"mode":                  status.Mode,
		"paused":                status.Paused,
		"presence":              status.Presence,
		"state":                 status.State,
		"proactive_rest_reason": status.State.ProactiveRestReason(),
		"reply_guidance":        status.State.ReplyGuidance(),
	}
	if s.deps.Self != nil {
		now := s.deps.Now().UTC()
		if intervals, err := s.deps.Self.ListPresence(r.Context(), now.Add(-14*24*time.Hour), now.Add(time.Minute), 20); err == nil {
			resp["presence_history"] = intervals
		}
		if narrative, err := s.deps.Self.LatestNarrative(r.Context(), "day"); err == nil {
			resp["latest_narrative"] = narrative
		} else if reflection, err := s.deps.Self.LatestNarrative(r.Context(), "reflection"); err == nil {
			resp["latest_narrative"] = reflection
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleActions(w http.ResponseWriter, r *http.Request) {
	lister, ok := s.deps.Actions.(action.Lister)
	if !ok {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "actions_listing_unavailable"})
		return
	}
	status := action.Status(strings.TrimSpace(r.URL.Query().Get("status")))
	threadID := strings.TrimSpace(r.URL.Query().Get("thread_id"))
	channelFilter := strings.TrimSpace(r.URL.Query().Get("channel"))
	eventID := strings.TrimSpace(r.URL.Query().Get("event_id"))
	receiptFilter := strings.TrimSpace(r.URL.Query().Get("receipt_kind"))
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	limit := intQuery(r, 50)

	fetchLimit := limit
	if threadID != "" || channelFilter != "" || eventID != "" || receiptFilter != "" || q != "" {
		fetchLimit = max(limit*4, 200)
	}
	actions, err := lister.ListActions(r.Context(), status, fetchLimit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "actions_unavailable"})
		return
	}
	out := make([]ActionView, 0, min(len(actions), limit))
	for _, act := range actions {
		if threadID != "" && act.ThreadID != threadID {
			continue
		}
		if channelFilter != "" && string(act.Channel) != channelFilter {
			continue
		}
		if !matchActionEvent(act, eventID) {
			continue
		}
		view := s.enrichAction(r.Context(), act)
		if receiptFilter != "" && view.ReceiptKind != receiptFilter {
			continue
		}
		if q != "" {
			hay := strings.ToLower(act.ID + " " + act.ThreadID + " " + act.Text + " " + act.AddresseeID + " " + act.FailureCode + " " + act.PolicyReason)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, view)
		if len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": out, "dry_run": s.deps.DryRun})
}

func (s *Server) handleApprovals(w http.ResponseWriter, r *http.Request) {
	lister, ok := s.deps.Actions.(action.Lister)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"actions":    []any{},
			"current":    []any{},
			"historical": []any{},
			"history":    []any{},
			"dry_run":    s.deps.DryRun,
		})
		return
	}
	actions, err := lister.ListActions(r.Context(), action.StatusWaitingApproval, intQuery(r, 50))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "approvals_unavailable"})
		return
	}
	enriched := make([]ActionView, 0, len(actions))
	current := make([]ActionView, 0)
	historical := make([]ActionView, 0)
	for _, act := range actions {
		view := s.enrichAction(r.Context(), act)
		enriched = append(enriched, view)
		if view.ApprovalBucket == "historical" {
			historical = append(historical, view)
		} else {
			current = append(current, view)
		}
	}
	history, _ := s.deps.Approvals.ListApprovals(r.Context(), "", 30)
	if history == nil {
		history = []operator.Approval{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"actions":    enriched,
		"current":    current,
		"historical": historical,
		"history":    history,
		"dry_run":    s.deps.DryRun,
	})
}

func (s *Server) handleApprove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Reason string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, true) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	act, _, err := s.deps.Operator.Approve(r.Context(), id, "operator", body.Reason)
	if err != nil {
		message := err.Error()
		if act.Said() {
			message = "平台投递已确认，内部记账异常。 " + message
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": "approve_failed", "message": message})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"action": s.enrichAction(r.Context(), act)})
}

func (s *Server) handleReject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Reason string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, true) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	act, _, err := s.deps.Operator.Reject(r.Context(), id, "operator", body.Reason)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "reject_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"action": s.enrichAction(r.Context(), act)})
}

func (s *Server) handlePendingGrowth(w http.ResponseWriter, r *http.Request) {
	logs, err := s.deps.Operator.PendingGrowth(r.Context(), intQuery(r, 50))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "growth_unavailable"})
		return
	}
	history := []self.GrowthLog{}
	if s.deps.Self != nil {
		if all, err := s.deps.Self.ListGrowth(r.Context(), 50); err == nil {
			for _, g := range all {
				if g.Status != "pending" {
					history = append(history, g)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"growth": logs, "history": history})
}

func (s *Server) handleApproveGrowth(w http.ResponseWriter, r *http.Request) {
	s.handleGrowthDecision(w, r, true)
}

func (s *Server) handleRejectGrowth(w http.ResponseWriter, r *http.Request) {
	s.handleGrowthDecision(w, r, false)
}

func (s *Server) handleGrowthDecision(w http.ResponseWriter, r *http.Request, approve bool) {
	var body struct {
		Reason string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, true) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	id := r.PathValue("id")
	var (
		entry self.GrowthLog
		err   error
	)
	if approve {
		entry, err = s.deps.Operator.ApproveGrowth(r.Context(), id, "operator", body.Reason)
	} else {
		entry, err = s.deps.Operator.RejectGrowth(r.Context(), id, "operator", body.Reason)
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "growth_decision_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"growth": entry})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if s.deps.Audit == nil {
		writeJSON(w, http.StatusOK, map[string]any{"audit": []any{}})
		return
	}
	actorFilter := strings.TrimSpace(r.URL.Query().Get("actor"))
	actionFilter := strings.TrimSpace(r.URL.Query().Get("action"))
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	limit := intQuery(r, 100)
	entries, err := s.deps.Audit.ListAudit(r.Context(), max(limit*2, 200))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "audit_unavailable"})
		return
	}
	out := make([]obs.AuditEntry, 0, min(len(entries), limit))
	for _, entry := range entries {
		if actorFilter != "" && entry.Actor != actorFilter {
			continue
		}
		if actionFilter != "" && entry.Action != actionFilter {
			continue
		}
		if q != "" {
			hay := strings.ToLower(entry.Actor + " " + entry.Action + " " + entry.Subject + " " + entry.Decision + " " + entry.Detail)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, entry)
		if len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": out})
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	globalPaused := s.deps.Operator != nil && !s.deps.Operator.AllowReply()
	globalMode := ""
	if s.deps.Operator != nil {
		globalMode = string(s.deps.Operator.Mode())
	}
	if s.deps.Accounts == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"accounts":                []any{},
			"global_paused":           globalPaused,
			"global_mode":             globalMode,
			"channel_control_enabled": s.deps.ChannelControl != nil,
			"capabilities": AccountCapabilities{
				QRLogin: false, Renew: false, Switch: false,
				Note: "扫码登录、凭据续期与多账号切换尚未接通，当前请在环境变量或凭据文件中更新后重启。",
			},
		})
		return
	}
	accounts, err := s.deps.Accounts.ListAccounts(r.Context(), intQuery(r, 50))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "accounts_unavailable"})
		return
	}
	// 兜底填充脱敏字段，兼容只填了基础字段的测试 AccountLister。
	for i := range accounts {
		if accounts[i].Channel == "" {
			accounts[i].Channel = accounts[i].ID
		}
		if accounts[i].ChannelStatus == "" {
			accounts[i].ChannelStatus = accounts[i].Status
		}
		if accounts[i].LoginStatus == "" {
			accounts[i].LoginStatus = "unknown"
		}
		if accounts[i].RunMode == "" {
			if accounts[i].Configured || accounts[i].CanControl {
				accounts[i].RunMode = string(channel.ModeAutoReply)
			} else {
				accounts[i].RunMode = string(channel.ModeOff)
			}
		}
		accounts[i].GlobalPaused = globalPaused
		if accounts[i].Capabilities.Note == "" {
			accounts[i].Capabilities.Note = "扫码登录、凭据续期与多账号切换尚未接通，当前请在环境变量或凭据文件中更新后重启。"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":                accounts,
		"global_paused":           globalPaused,
		"global_mode":             globalMode,
		"channel_control_enabled": s.deps.ChannelControl != nil,
	})
}

func (s *Server) handleAccountChannelMode(w http.ResponseWriter, r *http.Request) {
	if s.deps.ChannelControl == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{
			"error":   "channel_control_unavailable",
			"message": "当前运行模式未装配通道运行开关控制器。",
		})
		return
	}
	ch := event.Channel(strings.ToLower(strings.TrimSpace(r.PathValue("channel"))))
	if !channel.IsManagedChannel(ch) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid_channel",
			"message": "仅支持调整 live（弹幕）、dm（私信）、comment（评论）、qq（QQ）通道开关。",
		})
		return
	}
	var body struct {
		Mode   string `json:"mode"`
		Reason string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, false) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid_body",
			"message": "请求格式无效。",
		})
		return
	}
	mode, err := channel.ParseRunMode(body.Mode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid_mode",
			"message": err.Error(),
		})
		return
	}
	account, err := s.deps.ChannelControl.SetChannelMode(r.Context(), ch, mode, "operator", body.Reason)
	if err != nil {
		switch {
		case errors.Is(err, channel.ErrModeLocked):
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error":   "channel_mode_locked",
				"message": err.Error(),
			})
		case errors.Is(err, channel.ErrInvalidChannel), errors.Is(err, channel.ErrInvalidMode):
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "invalid_channel_mode",
				"message": err.Error(),
			})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error":   "channel_mode_update_failed",
				"message": err.Error(),
			})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"account":       account,
		"global_paused": s.deps.Operator != nil && !s.deps.Operator.AllowReply(),
	})
}

func (s *Server) handleExplain(w http.ResponseWriter, r *http.Request) {
	snapshotID := strings.TrimSpace(r.URL.Query().Get("snapshot_id"))
	actionID := strings.TrimSpace(r.URL.Query().Get("action_id"))
	if snapshotID == "" && actionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "snapshot_id_or_action_id_required"})
		return
	}
	explanation, err := s.deps.Operator.Explain(r.Context(), snapshotID, actionID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "explanation_not_found"})
		return
	}
	receiptKind := "none"
	deliveryStage := ""
	if explanation.Action != nil {
		if explanation.Receipt != nil && explanation.Receipt.Verified {
			if explanation.Receipt.IsDryRun() {
				receiptKind = "dry_run"
			} else {
				receiptKind = "real"
			}
		}
		deliveryStage = deliveryStageFor(*explanation.Action, explanation.Receipt, receiptKind)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"snapshot":           explanation.Snapshot,
		"action":             explanation.Action,
		"receipt":            explanation.Receipt,
		"attempts":           explanation.Attempts,
		"opportunity":        explanation.Opportunity,
		"injection_applied":  explanation.InjectionApplied,
		"applied_injections": explanation.AppliedInjections,
		"receipt_kind":       receiptKind,
		"delivery_stage":     deliveryStage,
	})
}

// Snapshot 不持久化请求受众，只有可识别的公开线程才允许默认展示。
func publicSnapshotThread(id string) bool {
	parts := strings.Split(id, ":")
	for _, p := range parts {
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "", "private", "dm", "user_private", "system":
			return false
		}
	}
	switch parts[0] {
	case "live", "comment":
		return len(parts) > 1
	case "qq":
		return len(parts) == 3 && parts[1] == "group" || len(parts) == 4 && parts[2] == "group"
	}
	return false
}

func publicSnapshot(snap corecontext.Snapshot) bool {
	if !publicSnapshotThread(snap.ThreadID) || snap.Manifest.ThreadID != "" && snap.Manifest.ThreadID != snap.ThreadID {
		return false
	}
	for _, turn := range snap.RecentTurns {
		if turn.Scope == event.ScopeUserPrivate || turn.Scope == event.ScopeSystem || turn.ThreadID != "" && !publicSnapshotThread(turn.ThreadID) {
			return false
		}
	}
	return true
}

// 仓储只支持前缀截取。过滤后不足一页时扩大窗口，最多读取最近 1000 条完整快照。
func (s *Server) visibleSnapshots(r *http.Request, threadID string, limit int, private bool) ([]corecontext.Snapshot, error) {
	const maxFetch = 1000
	for fetch := limit; ; fetch = min(maxFetch, fetch*4) {
		snaps, err := s.deps.Contexts.ListSnapshots(r.Context(), threadID, fetch)
		if err != nil || private {
			return snaps, err
		}
		visible := make([]corecontext.Snapshot, 0, limit)
		for i := range snaps {
			if publicSnapshot(snaps[i]) {
				visible = append(visible, snaps[i])
				if len(visible) == limit {
					return visible, nil
				}
			}
		}
		if len(snaps) < fetch || fetch == maxFetch {
			return visible, nil
		}
	}
}

func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.URL.Query().Get("thread_id"))
	limit := intQuery(r, 30)
	values := r.URL.Query()["include_private"]
	private := len(values) == 1 && values[0] == "true"
	if private {
		token := strings.TrimSpace(s.deps.Token)
		if token == "" || !s.isTokenAuthorized(r, token) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "operator_required"})
			return
		}
	} else if threadID != "" && !publicSnapshotThread(threadID) {
		writeJSON(w, http.StatusOK, map[string]any{"snapshots": []any{}})
		return
	}
	snaps, err := s.visibleSnapshots(r, threadID, limit, private)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "snapshots_unavailable"})
		return
	}
	out := make([]map[string]any, 0, len(snaps))
	for _, snap := range snaps {
		triggerText := ""
		if len(snap.Triggers) > 0 {
			triggerText = snap.Triggers[0].Text
		}
		out = append(out, map[string]any{
			"id":                snap.ID,
			"thread_id":         snap.ThreadID,
			"created_at":        snap.CreatedAt,
			"opportunity_id":    snap.Manifest.Opportunity,
			"trigger_preview":   triggerText,
			"used_tokens":       snap.Budget.UsedTokens,
			"max_tokens":        snap.Budget.MaxTokens,
			"injection_applied": len(snap.Manifest.AppliedInjections) > 0 || len(snap.AppliedInjections) > 0,
			"injection_count":   max(len(snap.Manifest.AppliedInjections), len(snap.AppliedInjections)),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": out})
}

func (s *Server) handleOperatorAsk(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Question string `json:"question"`
	}
	if !readObject(w, r, 64<<10, &body, false) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	msg, err := s.deps.Operator.Ask(r.Context(), body.Question, "operator")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ask_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) handleOperatorMessages(w http.ResponseWriter, r *http.Request) {
	messages, err := s.deps.Approvals.ListMessages(r.Context(), intQuery(r, 50))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "messages_unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
}

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, true) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	if err := s.deps.Operator.Pause(r.Context(), "operator", body.Reason); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "pause_failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "paused"})
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, true) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	if err := s.deps.Operator.Resume(r.Context(), "operator", body.Reason); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resume_failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "running"})
}

func (s *Server) handleLiveRoomProactive(w http.ResponseWriter, r *http.Request) {
	if s.deps.LiveRoomProactive == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{
			"error":   "live_room_proactive_unavailable",
			"message": "当前运行模式未装配直播主动接话开关控制器。",
		})
		return
	}
	var body struct {
		Enabled *bool  `json:"enabled"`
		Reason  string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, false) || body.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid_body",
			"message": "请提供有效的 enabled 布尔值。",
		})
		return
	}
	enabled, err := s.deps.LiveRoomProactive.SetLiveRoomProactive(r.Context(), *body.Enabled, "operator", body.Reason)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error":   "live_room_proactive_update_failed",
			"message": err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":              "ok",
		"live_room_proactive": enabled,
		"live_direct_only":    s.deps.LiveDirectOnly,
	})
}

func (s *Server) handleWatchStart(w http.ResponseWriter, r *http.Request) {
	if s.deps.WatchControl == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "watch_control_unavailable", "message": "当前运行模式未装配看播开关控制。"})
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, true) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	status, err := s.deps.WatchControl.StartWatch(r.Context(), "operator", body.Reason)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "watch_start_failed", "message": err.Error(), "watch": status})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "running", "watch": status})
}

func (s *Server) handleWatchStop(w http.ResponseWriter, r *http.Request) {
	if s.deps.WatchControl == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "watch_control_unavailable", "message": "当前运行模式未装配看播开关控制。"})
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, true) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	status, err := s.deps.WatchControl.StopWatch(r.Context(), "operator", body.Reason)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "watch_stop_failed", "message": err.Error(), "watch": status})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "stopped", "watch": status})
}

func (s *Server) handleWatchModality(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Modality string `json:"modality"`
		Enabled  *bool  `json:"enabled"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Enabled == nil ||
		(body.Modality != "vision" && body.Modality != "asr") || dec.Decode(new(any)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body", "message": "请选择 vision 或 asr，并提供 enabled 布尔值。"})
		return
	}
	ctrl := s.watchModalityControl()
	if ctrl == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "watch_modality_unavailable", "message": "当前运行模式未提供独立的感知开关。"})
		return
	}
	if err := ctrl.SetWatchModality(r.Context(), body.Modality, *body.Enabled); err != nil {
		if errors.Is(err, perception.ErrWatchModalityUnavailable) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "watch_modality_unavailable", "message": err.Error()})
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "watch_modality_update_failed", "message": "保存看播设置失败，请检查服务日志。"})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "watch": s.watchStatus()})
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if s.deps.Shutdown == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "shutdown_unavailable", "message": "当前运行模式未装配一键关闭控制器。"})
		return
	}
	var body struct {
		Confirmed bool   `json:"confirmed"`
		Reason    string `json:"reason"`
	}
	if !readObject(w, r, 4096, &body, false) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body", "message": "请求体格式无效。"})
		return
	}
	if !body.Confirmed {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "shutdown_confirmation_required", "message": "关闭 fishd 必须显式确认（confirmed=true）。"})
		return
	}
	if err := s.deps.Shutdown.RequestShutdown(r.Context(), "operator", body.Reason); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "shutdown_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "shutting_down",
		"message": "已触发 fishd 优雅停机：正在暂停新回复、排空任务并释放端口。",
	})
}

func (s *Server) handleInjectPresence(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IntervalID int64  `json:"interval_id"`
		Internal   string `json:"internal"`
		Public     string `json:"public"`
	}
	if !readObject(w, r, 64<<10, &body, false) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	msg, err := s.deps.Operator.InjectPresenceReason(r.Context(), body.IntervalID, body.Internal, body.Public, "operator")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "inject_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) handleMode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode string `json:"mode"`
	}
	if !readObject(w, r, 4096, &body, false) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	if err := s.deps.Operator.SetMode(r.Context(), "operator", operator.Mode(body.Mode)); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_mode", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "mode": body.Mode})
}

// readObject 在执行操作前校验完整请求，只有原因可选的操作允许空请求体。
func readObject(w http.ResponseWriter, r *http.Request, limit int64, dst any, optional bool) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return false
	}
	if len(raw) == 0 {
		return optional
	}
	return strings.TrimSpace(string(raw)) != "null" && json.Unmarshal(raw, dst) == nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func intQuery(r *http.Request, fallback int) int {
	value, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || value <= 0 || value > 1000 {
		return fallback
	}
	return value
}

func nonEmpty(value string) []string {
	if value == "" {
		return nil
	}
	return []string{value}
}
