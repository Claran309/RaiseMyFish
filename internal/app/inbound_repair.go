package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

// repairUntrackedInbound 将此前绕过账本的近期平台事件补入面板。
// 原事件、采集水位和发送任务均由各自的正常路径维护。
func (a *App) repairUntrackedInbound(ctx context.Context) error {
	if a.Stores.Events == nil || a.Stores.Continuity == nil {
		return nil
	}
	until := a.Now().UTC()
	since := inboundRepairCutoff(until)
	query := event.Query{
		Channels: []event.Channel{event.ChannelDM, event.ChannelComment},
		Kinds:    []event.Kind{event.KindMessage}, Since: &since, Until: &until, Limit: 200,
	}
	for {
		events, err := a.Stores.Events.List(ctx, query)
		if err != nil {
			return err
		}
		for _, incoming := range events {
			if err := a.repairUntrackedEvent(ctx, incoming); err != nil {
				return err
			}
		}
		if len(events) < query.Limit {
			return nil
		}
		query.AfterSeq = events[len(events)-1].Seq
	}
}

func (a *App) repairUntrackedEvent(ctx context.Context, incoming event.Event) error {
	if a.skipSpeaker(incoming.Channel, incoming.ActorID) || !requiresInboundLedger(incoming) || (incoming.Source != "bilibili-dm" &&
		incoming.Source != "bilibili-comment" && !event.HasTag(incoming.Tags, inboundLedgerRequiredTag)) {
		return nil
	}
	if _, err := a.Stores.Continuity.GetInboundReply(ctx, incoming.ID); err == nil {
		return nil
	} else if !errors.Is(err, channel.ErrContinuityNotFound) {
		return fmt.Errorf("查询入站回复账本：%w", err)
	}
	_, err := a.recordMissingInbound(ctx, incoming)
	return err
}

func (a *App) recordMissingInbound(ctx context.Context, incoming event.Event) (channel.InboundReplyRecord, error) {
	_, record := a.prepareInboundContinuity(ctx, incoming)
	if record == nil {
		return channel.InboundReplyRecord{}, nil
	}
	// 批量建基线产生的旧历史没有回复资格，也无需重复堆入待核对。
	if !event.HasTag(incoming.Tags, inboundLedgerRequiredTag) && inboundHistoryExemption(record.ReasonCode) {
		return channel.InboundReplyRecord{}, nil
	}
	if record.Status == channel.InboundPendingReply {
		record.Status = channel.InboundNeedsReview
		record.ReasonCode = "inbound_recovered_needs_recheck"
		record.ReasonDetail = "已恢复此前漏记的入站。原采集时的未回复证据需要重新核对后才能自动处理。"
	}
	saved, _, err := a.Stores.Continuity.UpsertInboundReply(ctx, *record)
	return saved, err
}

func inboundHistoryExemption(reason string) bool {
	switch reason {
	case "dm_history_backfill", "dm_not_post_baseline", "dm_session_summary", "comment_first_sync_baseline":
		return true
	default:
		return false
	}
}

func inboundRepairCutoff(now time.Time) time.Time {
	return now.AddDate(0, 0, -14)
}

const inboundRepairTimeout = 30 * time.Second
