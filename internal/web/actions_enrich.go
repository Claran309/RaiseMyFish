package web

import (
	"context"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
)

// TriggerSummary 是动作关联的原消息摘要，用于列表与审批直读。
type TriggerSummary struct {
	EventID    string    `json:"event_id"`
	ActorID    string    `json:"actor_id"`
	ActorName  string    `json:"actor_name"`
	Text       string    `json:"text"`
	OccurredAt time.Time `json:"occurred_at"`
}

// ActionView 在保留 action.Action 全部 JSON 字段的前提下补充回执、投递阶段和审批新旧分类。
type ActionView struct {
	action.Action
	Receipt          *action.Receipt  `json:"receipt,omitempty"`
	AttemptsList     []action.Attempt `json:"attempts_list,omitempty"`
	ReceiptKind      string           `json:"receipt_kind"` // real / dry_run / none
	DeliveryStage    string           `json:"delivery_stage"`
	ApprovalBucket   string           `json:"approval_bucket,omitempty"` // current / historical
	HistoricalReason string           `json:"historical_reason,omitempty"`
	TriggerEvent     *TriggerSummary  `json:"trigger_event,omitempty"`
	OpportunityState string           `json:"opportunity_state,omitempty"`
}

// RelatedActionLink 是消息流向动作与回复依据跳转的轻量引用。
type RelatedActionLink struct {
	ActionID          string        `json:"action_id"`
	Status            action.Status `json:"status"`
	DeliveryStage     string        `json:"delivery_stage"`
	ReceiptKind       string        `json:"receipt_kind"`
	ContextSnapshotID string        `json:"context_snapshot_id,omitempty"`
	Text              string        `json:"text"`
	CreatedAt         time.Time     `json:"created_at"`
}

func (s *Server) enrichAction(ctx context.Context, act action.Action) ActionView {
	view := ActionView{
		Action:      act,
		ReceiptKind: "none",
	}
	if inspector, ok := s.deps.Actions.(action.Inspector); ok {
		if receipt, found, err := inspector.GetReceipt(ctx, act.ID); err == nil && found {
			view.Receipt = &receipt
			if receipt.Verified {
				if receipt.IsDryRun() {
					view.ReceiptKind = "dry_run"
				} else {
					view.ReceiptKind = "real"
				}
			}
		}
		if attempts, err := inspector.ListAttempts(ctx, act.ID); err == nil && len(attempts) > 0 {
			view.AttemptsList = attempts
		}
	}
	view.DeliveryStage = deliveryStageFor(act, view.Receipt, view.ReceiptKind)

	var op *attention.Opportunity
	if s.deps.Attention != nil && strings.TrimSpace(act.OpportunityID) != "" {
		if got, err := s.deps.Attention.GetOpportunity(ctx, act.OpportunityID); err == nil {
			op = &got
			view.OpportunityState = string(got.Status)
		}
	}
	if act.Status == action.StatusWaitingApproval {
		bucket, reason := s.classifyApproval(act, op)
		view.ApprovalBucket = bucket
		view.HistoricalReason = reason
	}
	if s.deps.Events != nil && strings.TrimSpace(act.ReplyToEventID) != "" {
		if ev, err := s.deps.Events.Get(ctx, act.ReplyToEventID); err == nil {
			view.TriggerEvent = &TriggerSummary{
				EventID: ev.ID, ActorID: ev.ActorID, ActorName: ev.ActorName,
				Text: ev.Text, OccurredAt: ev.OccurredAt,
			}
		}
	}
	return view
}

func deliveryStageFor(act action.Action, receipt *action.Receipt, receiptKind string) string {
	switch act.Status {
	case action.StatusWaitingApproval:
		return "等待审批"
	case action.StatusRejected:
		return "已拒绝/未发送"
	case action.StatusProposed, action.StatusValidated, action.StatusCommitted:
		return "已生成待发送"
	case action.StatusSending:
		return "正在发送"
	case action.StatusRetryWait:
		return "发送失败待重试"
	case action.StatusUnknown:
		return "已尝试发送，平台结果待确认"
	case action.StatusDead:
		return "发送失败（已停止重试）"
	case action.StatusAcked:
		if receipt != nil && receipt.Verified {
			if receiptKind == "dry_run" {
				return "模拟已确认（Dry-Run）"
			}
			return "平台已确认"
		}
		return "已记账（缺少回执证据）"
	default:
		return string(act.Status)
	}
}

func (s *Server) classifyApproval(act action.Action, op *attention.Opportunity) (bucket, reason string) {
	now := s.deps.Now().UTC()
	started := s.startedAt
	if !started.IsZero() && act.CreatedAt.Before(started.Add(-2*time.Second)) {
		return "historical", "早于当前服务启动时间，属于历史待审记录"
	}
	if op != nil {
		if op.Status == attention.StatusExpired || op.Status == attention.StatusDead ||
			op.Status == attention.StatusRejected || op.Status == attention.StatusCompleted {
			return "historical", "对应回复机会已终态收口（" + string(op.Status) + "）"
		}
		if !op.Deadline.IsZero() && now.After(op.Deadline.Add(5*time.Minute)) {
			return "historical", "已超过对应回复机会的截止窗口"
		}
	}
	if now.Sub(act.CreatedAt) > 30*time.Minute {
		return "historical", "等待审批已超过 30 分钟，建议核对后再决定"
	}
	return "current", ""
}

func (s *Server) pendingApprovalCounts(ctx context.Context) (current, historical int) {
	lister, ok := s.deps.Actions.(action.Lister)
	if !ok {
		return 0, 0
	}
	actions, err := lister.ListActions(ctx, action.StatusWaitingApproval, 200)
	if err != nil {
		return 0, 0
	}
	for _, act := range actions {
		view := s.enrichAction(ctx, act)
		if view.ApprovalBucket == "historical" {
			historical++
		} else {
			current++
		}
	}
	return current, historical
}

func (s *Server) relatedActionsByEvent(ctx context.Context, threadID string) map[string][]RelatedActionLink {
	out := map[string][]RelatedActionLink{}
	lister, ok := s.deps.Actions.(action.Lister)
	if !ok {
		return out
	}
	actions, err := lister.ListActions(ctx, "", 300)
	if err != nil {
		return out
	}
	for _, act := range actions {
		if threadID != "" && act.ThreadID != threadID {
			continue
		}
		view := s.enrichAction(ctx, act)
		link := RelatedActionLink{
			ActionID:          act.ID,
			Status:            act.Status,
			DeliveryStage:     view.DeliveryStage,
			ReceiptKind:       view.ReceiptKind,
			ContextSnapshotID: act.ContextSnapshotID,
			Text:              act.Text,
			CreatedAt:         act.CreatedAt,
		}
		seen := map[string]struct{}{}
		add := func(eventID string) {
			eventID = strings.TrimSpace(eventID)
			if eventID == "" {
				return
			}
			if _, ok := seen[eventID]; ok {
				return
			}
			seen[eventID] = struct{}{}
			out[eventID] = append(out[eventID], link)
		}
		add(act.ReplyToEventID)
		for _, eid := range act.EvidenceEventIDs {
			add(eid)
		}
	}
	return out
}

func matchActionEvent(act action.Action, eventID string) bool {
	if eventID == "" {
		return true
	}
	if act.ReplyToEventID == eventID {
		return true
	}
	for _, eid := range act.EvidenceEventIDs {
		if eid == eventID {
			return true
		}
	}
	return false
}

func matchMessageFilter(e event.Event, channel, scope, kind, actorID, query string, includePrivate bool) bool {
	if !includePrivate && e.Scope == event.ScopeUserPrivate && scope == "" {
		// 默认查看全部消息时，保持展示所有可见事件，但若显式按 scope=public/room 过滤则严格匹配。
	}
	if channel != "" && string(e.Channel) != channel {
		return false
	}
	if scope != "" && string(e.Scope) != scope {
		return false
	}
	if kind != "" && string(e.Kind) != kind {
		return false
	}
	if actorID != "" && e.ActorID != actorID {
		return false
	}
	if query != "" {
		q := strings.ToLower(query)
		if !strings.Contains(strings.ToLower(e.Text), q) &&
			!strings.Contains(strings.ToLower(e.ActorName), q) &&
			!strings.Contains(strings.ToLower(e.ActorID), q) &&
			!strings.Contains(strings.ToLower(e.ID), q) &&
			!strings.Contains(strings.ToLower(e.ThreadID), q) {
			return false
		}
	}
	return true
}
