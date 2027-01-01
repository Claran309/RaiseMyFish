package worker

import (
	"context"
	"errors"
	"time"

	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"go.uber.org/zap"
)

func (p *Pool) process(ctx context.Context, j job) {
	p.inflight.Add(1)
	defer p.inflight.Add(-1)
	defer func() {
		if !j.submittedAt.IsZero() {
			if elapsed := p.deps.Now().Sub(j.submittedAt); elapsed >= 0 {
				p.deps.Metrics.Observe("reply_end_to_end", elapsed)
			}
		}
	}()
	key := j.opportunity.AddresseeID
	if key == "" {
		key = j.opportunity.ThreadID
	}
	lock := p.acquireUserLock(key)
	lock.mu.Lock()
	defer func() {
		lock.mu.Unlock()
		p.releaseUserLock(lock)
	}()

	start := p.deps.Now().UTC()
	expiration := ""
	var boundSource *event.Event
	if len(j.opportunity.EventIDs) > 0 && p.deps.Events != nil {
		boundID := j.opportunity.EventIDs[len(j.opportunity.EventIDs)-1]
		source, err := p.deps.Events.Get(ctx, boundID)
		if err == nil {
			boundSource = &source
		} else if !errors.Is(err, event.ErrNotFound) && j.opportunity.Channel == event.ChannelDM {
			p.fail(ctx, j, "dm_source_lookup_failed", true, time.Time{})
			return
		}
	}
	if p.deps.AllowReply != nil && !p.deps.AllowReply() {
		expiration = "global_paused_before_context"
	} else if j.opportunity.Kind == attention.KindLiveRoom && p.deps.CheckLiveProactive != nil {
		if ok, reason := p.deps.CheckLiveProactive(j.opportunity); !ok {
			expiration = reason
			if expiration == "" {
				expiration = "live_room_proactive_disabled"
			}
		}
	}
	if expiration == "" && p.deps.CheckChannelReply != nil {
		if ok, reason := p.deps.CheckChannelReply(ctx, j.opportunity, boundSource, start); !ok {
			expiration = reason
			if expiration == "" {
				expiration = "channel_mode_blocked"
			}
		}
	}
	isOfflineResumedDM := false
	selectedDM := false
	if j.opportunity.Channel == event.ChannelDM && boundSource != nil {
		if prov, ok := event.ParseDMProvenance(*boundSource); ok && prov.OfflineResumed == "true" && prov.RemoteReplied == "false" {
			isOfflineResumedDM = true
		}
		if expiration == "" && p.deps.AllowSelectedDM != nil {
			selectedDM = p.deps.AllowSelectedDM(ctx, *boundSource)
		}
	}
	switch {
	case expiration != "":
		// 已由全局暂停或通道模式门禁拦截
	case j.opportunity.ExpiredAt(start):
		expiration = attention.ExpiredBeforeContext
	case !isOfflineResumedDM && !selectedDM && j.opportunity.StaleDMAt(start):
		expiration = attention.StaleDMBeforeContext
	case j.opportunity.Channel == event.ChannelDM:
		if len(j.opportunity.EventIDs) == 0 {
			expiration = "dm_ineligible_before_context:dm_missing_reply_to"
		} else if boundSource == nil {
			expiration = "dm_ineligible_before_context:dm_source_unavailable"
		} else if ok, reason := event.CheckDMReplyEligibility(*boundSource, start, attention.DMReplyWindow); !ok && !selectedDM {
			if reason == "stale_dm" {
				expiration = attention.StaleDMBeforeContext
			} else {
				expiration = "dm_ineligible_before_context:" + reason
			}
		}
	}
	if expiration != "" {
		if err := p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusExpired, expiration); err != nil {
			p.deps.Logger.Error("保存机会过期状态失败", zap.String("opportunity_id", j.opportunity.ID))
			p.retry(ctx, j.opportunity, "opportunity_expire_failed", time.Time{})
			return
		}
		p.recordNonDelivery("pre_context", expiration, &j.opportunity, "")
		return
	}
	// 多端共享同一处理账本时，生成前原子抢占入站租约，防止两端为同一条私信或评论同时生成或发送。
	claimedEventID := ""
	claimSettled := false
	if boundSource != nil && (j.opportunity.Channel == event.ChannelDM || j.opportunity.Channel == event.ChannelComment) && p.deps.ClaimInboundReply != nil {
		claimed, err := p.deps.ClaimInboundReply(ctx, boundSource.ID, start)
		if err != nil {
			var busy *channel.InboundClaimBusy
			if errors.As(err, &busy) {
				p.retry(ctx, j.opportunity, "inbound_claim_busy", busy.RetryAt)
			} else {
				p.fail(ctx, j, "inbound_claim_failed", true, time.Time{})
			}
			return
		}
		if !claimed {
			_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusCompleted, "inbound_already_claimed_or_handled")
			p.recordNonDelivery("inbound_claim", "inbound_already_claimed_or_handled", &j.opportunity, "")
			return
		}
		claimedEventID = boundSource.ID
		defer func() {
			if claimedEventID != "" && !claimSettled && p.deps.ReleaseInboundReply != nil {
				p.deps.ReleaseInboundReply(context.WithoutCancel(ctx), claimedEventID, "pending_reply", "", "", p.deps.Now().UTC())
			}
		}()
	}
	_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusClaimed)
	draft, ok := p.runTurn(ctx, j, start, boundSource)
	if ok && draft.silent {
		_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusCompleted, "link_cooldown")
		if claimedEventID != "" && p.deps.ReleaseInboundReply != nil {
			// 没有平台回执，禁止标记已回复或自动重发。
			p.deps.ReleaseInboundReply(ctx, claimedEventID, "needs_review", "link_cooldown", "同会话链接在冷却期内，未发送", p.deps.Now().UTC())
			claimSettled = true
		}
		return
	}
	if ok {
		p.submitDraft(ctx, j, draft, claimedEventID, &claimSettled)
	}
}
