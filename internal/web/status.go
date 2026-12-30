package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/obs"
)

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.deps.Operator.Status(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "status_unavailable"})
		return
	}
	report, _ := s.usageReport(r.Context(), obs.UsageQuery{})
	routingTiers := s.routingTiers(r.Context(), obs.UsageQuery{Limit: 2000}, report.Recorded)
	billing := self.Billing{Status: "unknown"}
	if s.deps.BillingStatus != nil {
		billing = s.deps.BillingStatus()
	}
	proactive := false
	if s.deps.LiveRoomProactive != nil {
		proactive = s.deps.LiveRoomProactive.LiveRoomProactive()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"billing": billing, "mode": status.Mode, "paused": status.Paused, "presence": status.Presence,
		"metrics": status.Metrics, "usage": report, "routing_tiers": routingTiers, "retry_dead": s.retryDead(r),
		"watch": s.watchStatus(), "watch_control_available": s.deps.WatchControl != nil,
		"watch_modality_control_available": s.watchModalityControl() != nil,
		"shutdown_available":               s.deps.Shutdown != nil, "pending_approvals": status.PendingApprovals, "dry_run": s.deps.DryRun,
		"live_direct_only": s.deps.LiveDirectOnly, "live_room_proactive": proactive,
		"live_room_proactive_control_available": s.deps.LiveRoomProactive != nil,
	})
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	q := obs.UsageQuery{
		Purpose: strings.TrimSpace(r.URL.Query().Get("purpose")),
		Model:   strings.TrimSpace(r.URL.Query().Get("model")),
		Limit:   intQuery(r, 50),
	}
	if rawHours := strings.TrimSpace(r.URL.Query().Get("hours")); rawHours != "" {
		hours, err := strconv.Atoi(rawHours)
		if err != nil || hours <= 0 || hours > 24*365 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_hours"})
			return
		}
		since := s.deps.Now().UTC().Add(-time.Duration(hours) * time.Hour)
		q.Since = &since
	}
	report, err := s.usageReport(r.Context(), q)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "usage_unavailable"})
		return
	}
	var recent []obs.LLMUsageRecord
	if s.deps.Usage != nil {
		if rows, listErr := s.deps.Usage.ListUsage(r.Context(), q); listErr == nil {
			recent = rows
		}
	}
	if recent == nil {
		recent = []obs.LLMUsageRecord{}
	}
	var processTokens map[string]obs.TokenUsage
	if s.deps.Metrics != nil {
		processTokens = s.deps.Metrics.Snapshot().LLMTokens
	}
	tierQuery := q
	if tierQuery.Limit < 2000 {
		tierQuery.Limit = 2000
	}
	routingTiers := s.routingTiers(r.Context(), tierQuery, report.Recorded)
	writeJSON(w, http.StatusOK, map[string]any{
		"persistent":       report.Persistent,
		"recorded":         report.Recorded,
		"estimate":         report.Estimate,
		"provider_billing": report.ProviderBilling,
		"routing_tiers":    routingTiers,
		"recent":           recent,
		"process_metrics":  processTokens,
	})
}

func (s *Server) routingTiers(ctx context.Context, q obs.UsageQuery, summary obs.UsageSummary) map[string]obs.RoutingTierStats {
	var records []obs.LLMUsageRecord
	if s.deps.Usage != nil {
		if q.Limit <= 0 {
			q.Limit = 2000
		}
		if rows, err := s.deps.Usage.ListUsage(ctx, q); err == nil {
			records = rows
		}
	}
	var runtimeStats map[string]obs.RoutingRuntimeStats
	if s.deps.Metrics != nil {
		runtimeStats = s.deps.Metrics.RoutingSnapshot()
	}
	return obs.SummarizeTierRouting(records, summary, s.deps.Billing, runtimeStats)
}

func (s *Server) usageReport(ctx context.Context, q obs.UsageQuery) (obs.UsageReport, error) {
	if s.deps.Usage == nil {
		empty := obs.NewUsageSummary()
		return obs.UsageReport{
			Persistent:      false,
			Recorded:        empty,
			Estimate:        obs.EstimateCost(empty, s.deps.Billing),
			ProviderBilling: obs.UnconnectedProviderBilling(),
		}, nil
	}
	summary, err := s.deps.Usage.SummarizeUsage(ctx, q)
	if err != nil {
		return obs.UsageReport{
			Persistent:      true,
			Recorded:        obs.NewUsageSummary(),
			Estimate:        obs.CostEstimate{Status: "unpriced", Currency: s.deps.Billing.Currency, Note: "读取持久化用量失败。"},
			ProviderBilling: obs.UnconnectedProviderBilling(),
		}, err
	}
	return obs.UsageReport{
		Persistent:      true,
		Recorded:        summary,
		Estimate:        obs.EstimateCost(summary, s.deps.Billing),
		ProviderBilling: obs.UnconnectedProviderBilling(),
	}, nil
}

func (s *Server) retryDead(r *http.Request) map[string]any {
	out := map[string]any{"opportunity_retry": 0, "opportunity_dead": 0, "opportunity_expired": 0,
		"action_retry": 0, "action_unknown": 0, "action_dead": 0}
	if s.deps.Attention != nil {
		if values, err := s.deps.Attention.ListOpportunities(r.Context(), attention.StatusRetryWait, 1000); err == nil {
			out["opportunity_retry"] = len(values)
			if len(values) > 0 {
				last := values[0]
				out["latest_retry_opportunity"] = map[string]any{
					"kind":   last.Kind,
					"reason": last.LastError,
				}
			}
		}
		if values, err := s.deps.Attention.ListOpportunities(r.Context(), attention.StatusDead, 1000); err == nil {
			out["opportunity_dead"] = len(values)
			if len(values) > 0 {
				last := values[0]
				out["latest_dead_opportunity"] = map[string]any{
					"kind":   last.Kind,
					"reason": last.LastError,
				}
			}
		}
		if values, err := s.deps.Attention.ListOpportunities(r.Context(), attention.StatusExpired, 1000); err == nil {
			out["opportunity_expired"] = len(values)
			if len(values) > 0 {
				last := values[0]
				latest := map[string]any{
					"kind":     last.Kind,
					"deadline": last.Deadline, "reason": last.LastError,
				}
				// 保留原有公开直播过期定位字段，私聊及未知通道不得带出账号。
				if last.Channel == event.ChannelLive {
					latest["id"], latest["thread_id"] = last.ID, last.ThreadID
				}
				out["latest_expired_opportunity"] = latest
			}
		}
	}
	if s.deps.Metrics != nil {
		reasons, recent := s.deps.Metrics.NonDeliverySnapshot()
		if len(reasons) > 0 {
			out["non_delivery_reasons"] = reasons
		}
		if len(recent) > 0 {
			out["recent_non_deliveries"] = recent
		}
	}
	if lister, ok := s.deps.Actions.(action.Lister); ok {
		for key, status := range map[string]action.Status{
			"action_retry": action.StatusRetryWait, "action_unknown": action.StatusUnknown,
			"action_dead": action.StatusDead,
		} {
			if values, err := lister.ListActions(r.Context(), status, 1000); err == nil {
				out[key] = len(values)
			}
		}
	}
	return out
}

func (s *Server) watchStatus() any {
	if s.deps.WatchStatus == nil {
		return map[string]any{"state": "disabled"}
	}
	return s.deps.WatchStatus()
}
