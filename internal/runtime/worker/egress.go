package worker

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"go.uber.org/zap"
)

func (p *Pool) submitDraft(ctx context.Context, j job, d turnDraft, claimedEventID string, claimSettled *bool) {
	text, selfID, roomReply := d.text, d.selfID, d.roomReply
	replyTo := ""
	actionKey := "reply:" + j.opportunity.ThreadID + ":" + strings.Join(j.opportunity.EventIDs, ",")
	var metadata json.RawMessage
	if roomReply {
		actionKey = "reply:" + j.opportunity.ID
		var err error
		metadata, err = json.Marshal(action.LiveRoomReplyMetadata{OpportunityCreatedAt: j.opportunity.CreatedAt})
		if err != nil {
			p.fail(ctx, j, "live_room_proactive_metadata_invalid", false, time.Time{})
			return
		}
	} else if len(j.opportunity.EventIDs) > 0 {
		replyTo = j.opportunity.EventIDs[len(j.opportunity.EventIDs)-1]
	}
	if replyTo != "" {
		if source, err := p.deps.Events.Get(ctx, replyTo); err == nil {
			if len(source.Payload) > 0 {
				metadata = append(json.RawMessage(nil), source.Payload...)
			}
			switch j.opportunity.Channel {
			case event.ChannelDM:
				if dmKey, ok := event.DMReplyIdempotencyKey(source); ok {
					actionKey = dmKey
				}
			case event.ChannelComment:
				if commentKey, ok := event.CommentReplyIdempotencyKey(source, selfID); ok {
					actionKey = commentKey
				}
			}
		}
	}
	evidenceEvents := j.opportunity.EventIDs
	if len(evidenceEvents) > action.MaxEvidenceEvents {
		evidenceEvents = evidenceEvents[len(evidenceEvents)-action.MaxEvidenceEvents:]
	}
	proposal := action.Proposal{
		IdempotencyKey: actionKey,
		ThreadID:       j.opportunity.ThreadID,
		Channel:        j.opportunity.Channel, OpportunityID: j.opportunity.ID, ActorID: selfID,
		AddresseeID: j.opportunity.AddresseeID, ReplyToEventID: replyTo, Text: text,
		Mode: j.opportunity.Mode, ContextSnapshotID: d.snapshotID,
		EvidenceEventIDs: append([]string(nil), evidenceEvents...), Metadata: metadata,
	}
	p.deps.Metrics.IncProposed()
	act, err := p.deps.Dispatcher.Submit(ctx, proposal)
	if err != nil {
		if act.ID == "" {
			p.attempt(ctx, j, "action_failed")
			p.fail(ctx, j, "action_failed", true, time.Time{})
			return
		}
		p.deps.Metrics.IncFailed()
		p.deps.Logger.Error("投递账本写入失败", zap.String("action_id", act.ID),
			zap.String("status", string(act.Status)), zap.String("opportunity_id", j.opportunity.ID), zap.Error(err))
	}
	switch act.Status {
	case action.StatusAcked:
		p.deps.Metrics.IncAcked()
		if claimedEventID != "" && p.deps.OnInboundReplied != nil {
			p.deps.OnInboundReplied(ctx, claimedEventID, act.ID, p.deps.Now().UTC())
			*claimSettled = true
		}
		if err := p.recordAcked(ctx, act, j.opportunity.ID); err != nil {
			p.deps.Metrics.IncFailed()
			p.deps.Logger.Error("确认动作待补账", zap.String("action_id", act.ID),
				zap.String("opportunity_id", j.opportunity.ID), zap.Error(err))
		}
	case action.StatusWaitingApproval:
		p.deps.Metrics.IncApproval()
		approvalCode := "waiting_approval"
		if policyCode := strings.TrimSpace(act.PolicyCode); policyCode != "" {
			approvalCode = "waiting_approval:" + policyCode
		}
		if claimedEventID != "" && p.deps.ReleaseInboundReply != nil {
			p.deps.ReleaseInboundReply(ctx, claimedEventID, "pending_reply", "waiting_approval", "已生成草稿等待审批（action="+act.ID+"）", p.deps.Now().UTC())
			*claimSettled = true
		}
		_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusClaimed, approvalCode)
		p.recordNonDelivery("policy_approval", approvalCode, &j.opportunity, act.ID)
	case action.StatusRetryWait:
		next := time.Time{}
		if act.NextRetryAt != nil {
			next = *act.NextRetryAt
		}
		code := actionNonDeliveryCode(act, "action_retry")
		if claimedEventID != "" && p.deps.ReleaseInboundReply != nil {
			p.deps.ReleaseInboundReply(ctx, claimedEventID, "pending_reply", code, "发送失败等待重试（"+code+"）", p.deps.Now().UTC())
			*claimSettled = true
		}
		p.fail(ctx, j, code, true, next)
	case action.StatusUnknown, action.StatusSending:
		p.deps.Metrics.IncFailed()
		code := actionNonDeliveryCode(act, "delivery_unknown")
		if claimedEventID != "" && p.deps.OnInboundUnknown != nil {
			p.deps.OnInboundUnknown(ctx, claimedEventID, act.ID, "发送结果未知，禁止自动重试，已转入待核对（action="+act.ID+"）", p.deps.Now().UTC())
			*claimSettled = true
		}
		_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusDead, code)
		p.deps.Metrics.IncDead()
		p.recordNonDelivery("delivery", code, &j.opportunity, act.ID)
	case action.StatusDead, action.StatusRejected:
		p.deps.Metrics.IncFailed()
		stage := "delivery"
		fallback := "action_dead"
		if act.Status == action.StatusRejected {
			p.attempt(ctx, j, "policy_rejected")
			stage = "policy_rejected"
			fallback = "policy_rejected"
		}
		code := actionNonDeliveryCode(act, fallback)
		if claimedEventID != "" && p.deps.ReleaseInboundReply != nil {
			if code != "dm_already_replied" && code != "comment_already_replied" && code != "inbound_manual_replied" && code != "inbound_already_replied" {
				p.deps.ReleaseInboundReply(ctx, claimedEventID, "needs_review", code, "动作终止未发出（"+code+"），留在面板待核对", p.deps.Now().UTC())
			}
			*claimSettled = true
		}
		_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusDead, code)
		p.deps.Metrics.IncDead()
		p.recordNonDelivery(stage, code, &j.opportunity, act.ID)
	}
}
