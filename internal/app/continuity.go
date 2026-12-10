package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	collectordm "RaiseMyFish/internal/collector/dm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/obs"
)

const defaultInboundClaimTTL = 2 * time.Minute

// inboundLedgerRequiredTag 与仅历史的回复资格标记独立，记录 App 已进入入站记账流程。
const inboundLedgerRequiredTag = "inbound_ledger_required"

// prepareInboundContinuity 在事件入站前核对本机账本、同账号平台出站证据、通道开关与来源证明，
// 返回应写入事件日志的事件（不合格/已人工回复/待核对者已打上 HistoryOnly 标签）以及待落盘的账本记录。
// 账本记录在 Room.Ingest 持久化成功后才落盘，保证采集游标与账本只在入站持久化成功后推进。
func (a *App) prepareInboundContinuity(ctx context.Context, e event.Event) (event.Event, *channel.InboundReplyRecord) {
	if a == nil || a.Stores.Continuity == nil {
		return e, nil
	}
	if e.Kind != event.KindMessage || (e.Channel != event.ChannelDM && e.Channel != event.ChannelComment) {
		return e, nil
	}
	now := a.Now().UTC()
	switch e.Channel {
	case event.ChannelDM:
		return a.prepareDMInbound(ctx, e, now)
	case event.ChannelComment:
		return a.prepareCommentInbound(ctx, e, now)
	default:
		return e, nil
	}
}

func (a *App) prepareDMInbound(ctx context.Context, e event.Event, now time.Time) (event.Event, *channel.InboundReplyRecord) {
	p, _ := event.ParseDMProvenance(e)
	recv, peer, msgKey, hasKey := event.DMInboundKey(e)
	if recv == "" {
		recv = strings.TrimSpace(a.Config.Channels.DM.SelfID)
		if recv == "" {
			recv = strings.TrimSpace(a.Config.Identity.SelfID)
		}
	}
	if peer == "" {
		peer = strings.TrimSpace(e.ActorID)
	}
	if msgKey == "" {
		msgKey = e.ID
	}
	readStatus := p.ReadStatus
	if readStatus == "" {
		if p.AlreadyRead == "true" {
			readStatus = event.DMReadStatusRead
		} else if p.AlreadyRead == "false" {
			readStatus = event.DMReadStatusUnread
		} else {
			readStatus = event.DMReadStatusUnknown
		}
	}

	var occ *time.Time
	if !e.OccurredAt.IsZero() {
		t := e.OccurredAt.UTC()
		occ = &t
	}
	rec := channel.InboundReplyRecord{
		EventID:           e.ID,
		AccountID:         recv,
		Channel:           event.ChannelDM,
		ThreadID:          e.ThreadID,
		TargetKey:         peer,
		PlatformMsgID:     msgKey,
		PlatformSeq:       p.MsgSeqno,
		ReadStatus:        readStatus,
		CursorSnapshot:    p.CursorSnapshot,
		RemoteOutboundID:  p.RemoteOutboundID,
		RemoteOutboundSeq: p.RemoteOutboundSeq,
		OccurredAt:        occ,
		CreatedAt:         now,
		UpdatedAt:         now,
	}

	// 1. 先核对本机动作账本与平台回执（防止重启/重复采集重复处理，并识别投递 unknown）。
	if canonicalKey, ok := event.DMReplyIdempotencyKey(e); ok {
		if st, actID, detail := a.lookupLocalActionState(ctx, event.ChannelDM, e.ID, canonicalKey); st != "" {
			rec.Status = st
			rec.ActionID = actID
			if st == channel.InboundRepliedAuto {
				rec.ReasonCode = "local_receipt_acked"
				rec.ReasonDetail = detail
			} else {
				rec.ReasonCode = "delivery_unknown"
				rec.ReasonDetail = detail
			}
			return markEventHistoryOnly(e, rec.ReasonCode), &rec
		}
	}

	// 2. 核对同账号平台出站记录：若检测到后续同账号出站，对照本机回执区分「本机已回」与「手机/网页人工已回」。
	if p.RemoteReplied == "true" {
		if p.RemoteOutboundID != "" && a.hasLocalReceipt(ctx, p.RemoteOutboundID) {
			rec.Status = channel.InboundRepliedAuto
			rec.ReasonCode = "local_receipt_matched"
			rec.ReasonDetail = "同账号后续出站（msg_key=" + p.RemoteOutboundID + "）与本机平台回执一致，已回复"
		} else {
			rec.Status = channel.InboundManualReplied
			rec.ReasonCode = "phone_manual_replied"
			rec.ReasonDetail = "检测到同账号在手机或网页端发出的后续回复（msg_key=" + p.RemoteOutboundID + ", seq=" + p.RemoteOutboundSeq + "），跳过自动回复"
		}
		return markEventHistoryOnly(e, rec.ReasonCode), &rec
	}

	// 3. 核对来源证明与离线接续资格（首轮建基线、换号、游标丢失、摘要降级、分页缺口、时间缺失、无出站证据的已读）。
	if !hasKey {
		rec.Status = channel.InboundNeedsReview
		rec.ReasonCode = "dm_identity_invalid"
		rec.ReasonDetail = "私信缺少可核验的接收账号、对端或平台消息 ID，留在面板待核对"
		return markEventHistoryOnly(e, rec.ReasonCode), &rec
	}
	if ok, reason := event.CheckDMReplyEligibility(e, now, attention.DMReplyWindow); !ok {
		rec.Status = channel.InboundNeedsReview
		rec.ReasonCode = reason
		rec.ReasonDetail = describeDMIneligibleReason(reason)
		return markEventHistoryOnly(e, rec.ReasonCode), &rec
	}

	// 4. 区分进程离线与操作者主动关闭通道：手动关闭/仅采集或早于重开水位的积压保留在面板待核对。
	if blocked, code, detail := a.checkChannelManualBacklog(event.ChannelDM, e); blocked {
		rec.Status = channel.InboundNeedsReview
		rec.ReasonCode = code
		rec.ReasonDetail = detail
		return markEventHistoryOnly(e, code), &rec
	}

	// 5. 具备完整证据且仍待回复（含手机只读未回）：若账本已存在非待回复态则沿用账本态，否则登记为 pending_reply。
	if existing, err := a.Stores.Continuity.GetInboundReply(ctx, e.ID); err == nil && existing.Status != channel.InboundPendingReply {
		rec.Status = existing.Status
		rec.ReasonCode = existing.ReasonCode
		rec.ReasonDetail = existing.ReasonDetail
		return markEventHistoryOnly(e, existing.ReasonCode), &rec
	}
	rec.Status = channel.InboundPendingReply
	if readStatus == event.DMReadStatusRead {
		rec.ReasonCode = "phone_read_only_eligible"
		rec.ReasonDetail = "手机/网页已读但核对完整会话流确认同账号无后续回复，按可信平台游标接续回复"
	} else {
		rec.ReasonCode = "offline_resume_eligible"
		rec.ReasonDetail = "按可信平台游标增量接续，已核对本机账本与同账号出站记录，仍待回复"
	}
	return e, &rec
}

func (a *App) prepareCommentInbound(ctx context.Context, e event.Event, now time.Time) (event.Event, *channel.InboundReplyRecord) {
	p, _ := event.ParseCommentProvenance(e)
	recv, oid, rpid, hasKey := event.CommentInboundKey(e, a.Config.Identity.SelfID)
	if recv == "" {
		recv = strings.TrimSpace(a.Config.Channels.Comment.SelfID)
		if recv == "" {
			recv = strings.TrimSpace(a.Config.Identity.SelfID)
		}
	}
	if oid == "" {
		oid = strings.TrimPrefix(e.ThreadID, "comment:")
	}
	if rpid == "" {
		rpid = e.ID
	}
	readStatus := p.ReadStatus
	if readStatus == "" {
		readStatus = event.DMReadStatusUnknown
	}
	var occ *time.Time
	if !e.OccurredAt.IsZero() {
		t := e.OccurredAt.UTC()
		occ = &t
	}
	rec := channel.InboundReplyRecord{
		EventID:          e.ID,
		AccountID:        recv,
		Channel:          event.ChannelComment,
		ThreadID:         e.ThreadID,
		TargetKey:        oid,
		PlatformMsgID:    rpid,
		PlatformSeq:      p.NotifyID,
		ReadStatus:       readStatus,
		CursorSnapshot:   p.CursorSnapshot,
		RemoteOutboundID: p.RemoteOutboundID,
		OccurredAt:       occ,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	// 1. 先核对本机动作账本与平台回执。
	if canonicalKey, ok := event.CommentReplyIdempotencyKey(e, recv); ok {
		if st, actID, detail := a.lookupLocalActionState(ctx, event.ChannelComment, e.ID, canonicalKey); st != "" {
			rec.Status = st
			rec.ActionID = actID
			if st == channel.InboundRepliedAuto {
				rec.ReasonCode = "local_receipt_acked"
				rec.ReasonDetail = detail
			} else {
				rec.ReasonCode = "delivery_unknown"
				rec.ReasonDetail = detail
			}
			return markEventHistoryOnly(e, rec.ReasonCode), &rec
		}
	}

	// 2. 核对评论来源证明、分页缺口与远端人工回复证据。
	if !hasKey {
		rec.Status = channel.InboundNeedsReview
		rec.ReasonCode = "comment_identity_invalid"
		rec.ReasonDetail = "评论缺少可核验的目标 oid 或评论 rpid，留在面板待核对"
		return markEventHistoryOnly(e, rec.ReasonCode), &rec
	}
	if ok, code, detail := event.CheckCommentReplyEligibility(e); !ok {
		if code == "comment_manual_replied" {
			rec.Status = channel.InboundManualReplied
		} else {
			rec.Status = channel.InboundNeedsReview
		}
		rec.ReasonCode = code
		rec.ReasonDetail = detail
		return markEventHistoryOnly(e, code), &rec
	}

	// 3. 核对操作者主动关闭通道期间的积压。
	if blocked, code, detail := a.checkChannelManualBacklog(event.ChannelComment, e); blocked {
		rec.Status = channel.InboundNeedsReview
		rec.ReasonCode = code
		rec.ReasonDetail = detail
		return markEventHistoryOnly(e, code), &rec
	}

	// 4. 通过核对：若账本已存在非待回复态则沿用，否则登记为 pending_reply。
	if existing, err := a.Stores.Continuity.GetInboundReply(ctx, e.ID); err == nil && existing.Status != channel.InboundPendingReply {
		rec.Status = existing.Status
		rec.ReasonCode = existing.ReasonCode
		rec.ReasonDetail = existing.ReasonDetail
		return markEventHistoryOnly(e, existing.ReasonCode), &rec
	}
	rec.Status = channel.InboundPendingReply
	rec.ReasonCode = "offline_resume_eligible"
	rec.ReasonDetail = "评论按可信 msgfeed 游标接续且未在手机/网页查看，核对本机账本无重复或未知回执，允许自动回复"
	return e, &rec
}

func (a *App) lookupLocalActionState(ctx context.Context, ch event.Channel, eventID, canonicalKey string) (channel.InboundReplyStatus, string, string) {
	if a.Stores.Actions == nil {
		return "", "", ""
	}
	var matches []action.Action
	if lookup, ok := a.Stores.Actions.(action.ReplyTargetLookup); ok {
		if list, err := lookup.ListRepliesByTarget(ctx, ch, eventID, canonicalKey); err == nil {
			matches = append(matches, list...)
		}
	} else if ch == event.ChannelDM {
		if lookup, ok := a.Stores.Actions.(action.DMReplyLookup); ok {
			if list, err := lookup.ListDMRepliesByTarget(ctx, eventID, canonicalKey); err == nil {
				matches = append(matches, list...)
			}
		}
	} else if existing, err := a.Stores.Actions.GetByKey(ctx, canonicalKey); err == nil {
		matches = append(matches, existing)
	}
	for _, act := range matches {
		switch act.Status {
		case action.StatusAcked:
			return channel.InboundRepliedAuto, act.ID, "本机动作账本已存在平台确认回执（action=" + act.ID + "），跳过重复回复"
		case action.StatusUnknown:
			return channel.InboundNeedsReview, act.ID, "本机曾尝试发送但平台回执未知（action=" + act.ID + "），禁止自动补发，留在面板待核对"
		}
	}
	return "", "", ""
}

func (a *App) hasLocalReceipt(ctx context.Context, platformMsgID string) bool {
	platformMsgID = strings.TrimSpace(platformMsgID)
	if platformMsgID == "" || a.Stores.Actions == nil {
		return false
	}
	lister, okL := a.Stores.Actions.(action.Lister)
	inspector, okI := a.Stores.Actions.(action.Inspector)
	if !okL || !okI {
		return false
	}
	list, err := lister.ListActions(ctx, action.StatusAcked, 200)
	if err != nil {
		return false
	}
	for _, act := range list {
		if r, found, err := inspector.GetReceipt(ctx, act.ID); err == nil && found && strings.TrimSpace(r.PlatformMsgID) == platformMsgID {
			return true
		}
	}
	return false
}

func (a *App) checkChannelManualBacklog(ch event.Channel, e event.Event) (bool, string, string) {
	if a.channelModes == nil || !a.channelModes.enforced {
		return false, "", ""
	}
	st, ok := a.channelModes.get(ch)
	if !ok {
		return false, "", ""
	}
	if st.Mode == channel.ModeOff {
		return true, "channel_manually_closed", "该通道当前处于操作者手动关闭状态，积压消息保留在面板待明确选择处理"
	}
	if st.Mode == channel.ModeCollectOnly {
		return true, "channel_collect_only", "该通道当前处于操作者设置的仅采集模式，积压消息保留在面板待明确选择处理"
	}
	if st.AutoReplySince != nil && !st.AutoReplySince.IsZero() && eventPredatesSince(e, st.AutoReplySince.UTC()) {
		return true, "channel_backlog_before_enable", "该消息发生于通道手动关闭或重新开启自动回复（" + st.AutoReplySince.UTC().Format(time.RFC3339) + "）之前，不自动补发，可在面板明确选择处理"
	}
	return false, "", ""
}

func markEventHistoryOnly(e event.Event, reason string) event.Event {
	e.Salience = 0
	if e.Channel == event.ChannelDM {
		if !event.HasTag(e.Tags, event.TagDMHistoryOnly) {
			e.Tags = append(e.Tags, event.TagDMHistoryOnly)
		}
		filtered := make([]string, 0, len(e.Tags))
		for _, t := range e.Tags {
			if t == event.TagDMReplyEligible || t == event.TagDMOfflineResumed {
				continue
			}
			filtered = append(filtered, t)
		}
		if reason != "" && !event.HasTag(filtered, reason) {
			filtered = append(filtered, reason)
		}
		e.Tags = filtered
		return e
	}
	if e.Channel == event.ChannelComment {
		if !event.HasTag(e.Tags, event.TagCommentHistoryOnly) {
			e.Tags = append(e.Tags, event.TagCommentHistoryOnly)
		}
		if reason != "" && !event.HasTag(e.Tags, reason) {
			e.Tags = append(e.Tags, reason)
		}
	}
	return e
}

func describeDMIneligibleReason(code string) string {
	switch code {
	case "dm_history_backfill", "dm_not_post_baseline":
		return "首次同步建基线、换号或游标重建期间的历史私信，禁止自动补发，留在面板待核对"
	case "dm_session_summary":
		return "会话消息详情拉取失败降级为会话摘要，缺少完整序号与出站证据，禁止自动补发"
	case "dm_pagination_gap":
		return "单轮拉取存在分页缺口或中途失败，无法确认缺口区间是否已人工回复，留在面板待核对"
	case "dm_already_read":
		return "平台已标已读且缺少完整会话流同账号出站核对证据，禁止猜测自动回复"
	case "dm_read_status_unknown":
		return "平台未返回可核对的已读水位（ack_seqno），远端处理状态无可靠证据，留在面板待核对"
	case "dm_time_untrusted", "dm_time_mismatch":
		return "私信缺少可信的平台原始时间戳，禁止自动补发"
	case "stale_dm":
		return "私信超过常规回复窗口且缺少离线可信游标证明，留在面板待核对"
	default:
		return "未通过私信自动回复资格核验（" + code + "），留在面板待核对"
	}
}

// RecordPlatformOutbounds 核对私信采集器观测到的同账号平台出站，
// 若非本机回执对应的出站（即手机/网页人工回复），将同会话更早的待回复入站标为人工已处理。
func (a *App) RecordPlatformOutbounds(ctx context.Context, selfID string, outbounds []collectordm.OutboundObservation) {
	if a == nil || a.Stores.Continuity == nil || len(outbounds) == 0 {
		return
	}
	now := a.Now().UTC()
	for _, ob := range outbounds {
		if strings.TrimSpace(ob.PeerID) == "" || strings.TrimSpace(ob.Seqno) == "" {
			continue
		}
		if ob.MsgKey != "" && a.hasLocalReceipt(ctx, ob.MsgKey) {
			continue
		}
		detail := fmt.Sprintf("检测到同账号在手机或网页端发出的后续回复（msg_key=%s, seq=%s），已自动跳过更早待回复入站", ob.MsgKey, ob.Seqno)
		_, _ = a.Stores.Continuity.MarkInboundManualRepliedBeforeSeq(
			ctx, selfID, event.ChannelDM, ob.PeerID, ob.Seqno, ob.MsgKey, "phone_manual_replied", detail, now,
		)
	}
}

// requiresInboundLedger 明确界定哪些入站事件在绕过 App.Ingest 直接进入生成/发送时，
// 仍必须具备回复处理账本记录（缺失即拒绝/等待）。
// 生产平台采集的私信（含 msg_seqno / cursor_snapshot / remote_replied / offline_resumed / has_gap）
// 与评论（含 collect_mode / post_baseline / read_status / has_gap / remote_replied）严格要求账本就绪；
// 直接向底层 EventLog + Dispatcher 注入的既有非平台合成测试事件保留兼容边界。
func requiresInboundLedger(ev event.Event) bool {
	if ev.Kind != event.KindMessage {
		return false
	}
	if event.HasTag(ev.Tags, inboundLedgerRequiredTag) {
		return true
	}
	if ev.Channel == event.ChannelDM {
		if p, ok := event.ParseDMProvenance(ev); ok {
			return p.MsgSeqno != "" || p.CursorSnapshot != "" || p.RemoteReplied != "" || p.OfflineResumed != "" || p.HasGap != ""
		}
		return false
	}
	if ev.Channel == event.ChannelComment {
		if p, ok := event.ParseCommentProvenance(ev); ok {
			return p.CollectMode != "" || p.PostBaseline != "" || p.ReadStatus != "" || p.HasGap != "" || p.RemoteReplied != ""
		}
	}
	return false
}

// prepareInboundProjection 在记账后按账本状态确定场景中的回复资格。
func (a *App) prepareInboundProjection(ctx context.Context, e event.Event) (event.Event, bool, error) {
	if a == nil {
		return e, false, nil
	}
	store := a.Stores.Continuity
	if store == nil || !requiresInboundLedger(e) {
		return e, true, nil
	}
	rec, err := store.GetInboundReply(ctx, e.ID)
	if errors.Is(err, channel.ErrContinuityNotFound) {
		switch {
		case !event.HasTag(e.Tags, inboundLedgerRequiredTag) && legacyHistoryImport(e):
			err = nil
		case e.ReceivedAt.Before(inboundRepairCutoff(a.Now().UTC())):
			// 仅补录超出启动补录窗的未投影前缀。
			rec, err = a.recordMissingInbound(ctx, e)
		default:
			return e, false, nil
		}
	}
	if err != nil {
		return e, false, err
	}
	if rec.Status != channel.InboundPendingReply && rec.Status != channel.InboundGenerating {
		// 只调整场景采用的资格，避免修改内存事件日志共享的标签切片。
		e.Tags = slices.Clone(e.Tags)
		e = markEventHistoryOnly(e, rec.ReasonCode)
	}
	return e, true, nil
}

func legacyHistoryImport(e event.Event) bool {
	if e.Channel == event.ChannelDM {
		proof, _ := event.ParseDMProvenance(e)
		_, reason := event.CheckDMReplyEligibility(e, e.ReceivedAt, 0)
		return proof.RemoteReplied != "true" && inboundHistoryExemption(reason)
	}
	_, reason, _ := event.CheckCommentReplyEligibility(e)
	return inboundHistoryExemption(reason)
}

// claimInboundForWorker 为当前实例原子抢占单条入站的生成权，防止多端共享账本时重复生成或发送。
func (a *App) claimInboundForWorker(ctx context.Context, eventID string, now time.Time) (bool, error) {
	if a == nil || a.Stores.Continuity == nil {
		return true, nil
	}
	record, err := a.Stores.Continuity.GetInboundReply(ctx, eventID)
	if err != nil {
		if errors.Is(err, channel.ErrContinuityNotFound) {
			if a.Stores.Events != nil {
				if ev, gerr := a.Stores.Events.Get(ctx, eventID); gerr == nil && requiresInboundLedger(ev) {
					return false, errors.New("inbound_ledger_not_ready")
				}
			}
			return true, nil
		}
		return false, err
	}
	owner := a.instanceID
	if owner == "" {
		owner = "fishd"
	}
	claimed, err := a.Stores.Continuity.ClaimInboundReply(ctx, eventID, owner, defaultInboundClaimTTL, now)
	if err != nil || claimed {
		return claimed, err
	}
	if record.Status == channel.InboundPendingReply || record.Status == channel.InboundGenerating {
		// 另一端可能刚在上一次读取之后抢占，按当前租约等待。
		record, err = a.Stores.Continuity.GetInboundReply(ctx, eventID)
		if err != nil {
			return false, err
		}
		if record.Status == channel.InboundGenerating && record.ClaimExpiresAt != nil && record.ClaimExpiresAt.After(now) {
			return false, &channel.InboundClaimBusy{RetryAt: *record.ClaimExpiresAt}
		}
	}
	return false, nil
}

func (a *App) releaseInboundForWorker(ctx context.Context, eventID, nextStatus, reasonCode, reasonDetail string, now time.Time) {
	if a == nil || a.Stores.Continuity == nil {
		return
	}
	st := channel.InboundReplyStatus(nextStatus)
	if !channel.ValidInboundReplyStatus(st) {
		st = channel.InboundPendingReply
	}
	_ = a.Stores.Continuity.ReleaseInboundReply(ctx, eventID, a.instanceID, st, reasonCode, reasonDetail, now)
}

func (a *App) markInboundRepliedForWorker(ctx context.Context, eventID, actionID string, now time.Time) {
	if a == nil || a.Stores.Continuity == nil {
		return
	}
	_ = a.Stores.Continuity.MarkInboundReplied(ctx, eventID, actionID, now)
}

func (a *App) markInboundUnknownForWorker(ctx context.Context, eventID, _ string, reasonDetail string, now time.Time) {
	if a == nil || a.Stores.Continuity == nil {
		return
	}
	_ = a.Stores.Continuity.MarkInboundNeedsReview(ctx, eventID, "delivery_unknown", reasonDetail, now)
}

type inboundReplyVerifier interface {
	VerifyInboundReply(context.Context, event.Event) (string, string)
}

func inboundVerifier(channels []channel.Channel, name event.Channel) func(context.Context, event.Event) (string, string) {
	for _, ch := range channels {
		if verifier, ok := ch.(inboundReplyVerifier); ok && ch.Name() == name {
			return verifier.VerifyInboundReply
		}
	}
	return nil
}

func selectedInboundReply(ctx context.Context, store channel.ContinuityStore, eventID string) bool {
	if store == nil {
		return false
	}
	rec, err := store.GetInboundReply(ctx, eventID)
	return err == nil && rec.ManualOverride && (rec.Status == channel.InboundPendingReply || rec.Status == channel.InboundGenerating)
}

func verifySelectedInbound(ctx context.Context, store channel.ContinuityStore, verify func(context.Context, event.Event) (string, string), e event.Event, now time.Time) error {
	status, outboundID := verify(ctx, e)
	if status == "false" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return &action.Error{Code: "inbound_remote_check_cancelled", Cause: err, Retryable: true}
	}
	code, detail := string(e.Channel)+"_remote_unverified", "无法在平台确认原消息尚未回复，保留待核对"
	var err error
	if status == "true" {
		code, detail = string(e.Channel)+"_remote_already_replied", "平台已发现同账号后续回复"
		err = store.MarkInboundManualReplied(ctx, e.ID, outboundID, "", code, detail, now)
	} else {
		err = store.MarkInboundNeedsReview(ctx, e.ID, code, detail, now)
	}
	if err != nil {
		return &action.Error{Code: "inbound_ledger_check_failed", Cause: err, Retryable: true}
	}
	return &action.Error{Code: code, Cause: errors.New(detail), Permanent: true}
}

// ResolveInboundReply 执行操作者在面板对「待核对 / 手动关闭期间积压」记录的明确选择处理。
func (a *App) ResolveInboundReply(ctx context.Context, eventID string, decision channel.InboundResolveDecision, actor, reason string) (channel.InboundReplyRecord, error) {
	if a == nil || a.Stores.Continuity == nil {
		return channel.InboundReplyRecord{}, errors.New("离线接续账本未初始化")
	}
	now := a.Now().UTC()
	var ev event.Event
	if decision == channel.ResolveReply {
		if a.Operator != nil && !a.Operator.AllowReply() {
			return channel.InboundReplyRecord{}, errors.New("当前处于全局暂停状态，请先恢复自动回复后再选择发送")
		}
		cur, err := a.Stores.Continuity.GetInboundReply(ctx, eventID)
		if err != nil {
			return channel.InboundReplyRecord{}, err
		}
		if cur.Status != channel.InboundNeedsReview || cur.ReasonCode == "delivery_unknown" {
			return cur, errors.New("仅可对待核对且没有未知投递回执的消息选择回复")
		}
		if a.channelModes != nil && a.channelModes.enforced {
			if mode := a.channelModes.modeOf(cur.Channel); mode != channel.ModeAutoReply {
				return channel.InboundReplyRecord{}, fmt.Errorf("通道 %s 当前模式为 %s，请先切换为自动回复后再手动选择发送", cur.Channel, mode)
			}
		}
		if a.Stores.Events == nil || a.Stores.Attention == nil || a.Workers == nil {
			return cur, errors.New("回复任务组件未初始化")
		}
		ev, err = a.Stores.Events.Get(ctx, eventID)
		if err != nil {
			return cur, fmt.Errorf("读取原入站事件失败：%w", err)
		}
		if ev.Channel != cur.Channel || ev.ThreadID != cur.ThreadID || ev.Kind != event.KindMessage {
			return cur, errors.New("原入站事件与回复账本不匹配")
		}
		if verify := inboundVerifier(a.Channels, cur.Channel); verify != nil {
			if err := verifySelectedInbound(ctx, a.Stores.Continuity, verify, ev, now); err != nil {
				return cur, err
			}
		} else if ok, _ := event.CheckDMReplyEligibility(ev, now, attention.DMReplyWindow); !ok {
			return cur, errors.New("私信缺少平台复核能力，保留待核对")
		}
	}
	updated, err := a.Stores.Continuity.ResolveInboundReply(ctx, eventID, decision, actor, reason, now)
	if err != nil {
		return channel.InboundReplyRecord{}, err
	}
	if a.Stores.Audit != nil {
		_ = a.Stores.Audit.AppendAudit(ctx, obs.AuditEntry{
			ID:       id.New("audit"),
			Actor:    strings.TrimSpace(actor),
			Action:   "inbound_continuity_resolve",
			Subject:  eventID,
			Decision: string(decision),
			Detail:   updated.ReasonDetail,
			At:       now,
		})
	}
	if decision == channel.ResolveReply {
		sc, err := a.Room.Snapshot(ctx, ev.ThreadID)
		if err != nil || sc.ThreadID == "" {
			if loaded, lerr := a.Stores.Scenes.Load(ctx, ev.ThreadID); lerr == nil {
				sc = loaded
			}
		}
		op := attention.Opportunity{
			ID:            id.New("opp"),
			ThreadID:      ev.ThreadID,
			Channel:       ev.Channel,
			Kind:          attention.KindDirect,
			AddresseeID:   ev.ActorID,
			AddresseeName: ev.ActorName,
			Topic:         "面板明确选择处理积压消息",
			EventIDs:      []string{ev.ID},
			Salience:      1,
			Deadline:      now.Add(2 * time.Minute),
			Mode:          action.ModeDeep,
			Status:        attention.StatusOpen,
			Reason:        "操作者在面板明确选择回复积压/待核对消息",
			Triggers: []attention.Trigger{{
				EventID:    ev.ID,
				Text:       ev.Text,
				ActorID:    ev.ActorID,
				ActorName:  ev.ActorName,
				OccurredAt: ev.OccurredAt,
			}},
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := a.Stores.Attention.SaveOpportunity(ctx, op); err != nil {
			return updated, errors.Join(fmt.Errorf("创建手动恢复回复机会失败：%w", err),
				a.Stores.Continuity.MarkInboundNeedsReview(context.WithoutCancel(ctx), ev.ID, "manual_reply_queue_failed", "创建回复机会失败，可重新选择回复", now))
		}
		if err := a.Workers.Submit(ctx, op, sc); err != nil {
			cleanup := context.WithoutCancel(ctx)
			return updated, errors.Join(fmt.Errorf("提交手动恢复回复任务失败：%w", err),
				a.Stores.Attention.MarkOpportunity(cleanup, op.ID, attention.StatusExpired, "manual_reply_queue_failed"),
				a.Stores.Continuity.MarkInboundNeedsReview(cleanup, ev.ID, "manual_reply_queue_failed", "提交回复任务失败，可重新选择回复", now))
		}
	}
	return updated, nil
}
