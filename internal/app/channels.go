package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/room"
	webv2 "RaiseMyFish/internal/web"
)

type channelRouter struct {
	mu      sync.RWMutex
	senders map[event.Channel]action.Sender
	guard   *dmSendGuard
}

func newChannelRouter(channels []channel.Channel, events event.Log, now func() time.Time) *channelRouter {
	return newChannelRouterWithLedger(channels, events, nil, "", now)
}

func newChannelRouterWithLedger(channels []channel.Channel, events event.Log, actions action.Ledger, expectedDMSelfID string, now func() time.Time) *channelRouter {
	r := &channelRouter{senders: map[event.Channel]action.Sender{}}
	for _, ch := range channels {
		if ch != nil {
			r.senders[ch.Name()] = ch
		}
	}
	r.guard = newDMSendGuard(nil, events, actions, expectedDMSelfID, now)
	r.guard.verifyRemoteComment = inboundVerifier(channels, event.ChannelComment)
	r.guard.verifyRemoteDM = inboundVerifier(channels, event.ChannelDM)
	return r
}

func (r *channelRouter) Send(ctx context.Context, act action.Action) (action.Receipt, error) {
	sender, err := r.sender(act.Channel)
	if err != nil {
		return action.Receipt{}, err
	}
	if r.guard != nil {
		if err := r.guard.prepareAndAdmit(ctx, act); err != nil {
			return action.Receipt{}, err
		}
		return r.guard.sendBinding(ctx, sender, act)
	}
	return sender.Send(ctx, act)
}

type dmSendGuard struct {
	testAllowed         func(action.Action) bool
	ownerIDs            []string
	ownerIDsFor         func(event.Channel) []string
	qqSelfID            string
	experiences         cognition.ExperienceRetriever
	base                action.Sender
	events              event.Log
	actions             action.Ledger
	continuity          channel.ContinuityStore
	expectedSelfID      string
	now                 func() time.Time
	allowGlobal         func() bool
	channelModes        *channelModeController
	channelCheck        func(context.Context, action.Action) error
	checkLiveProactive  func(action.Action) error
	verifyRemoteComment func(context.Context, event.Event) (string, string)
	verifyRemoteDM      func(context.Context, event.Event) (string, string)
}

func newDMSendGuard(base action.Sender, events event.Log, actions action.Ledger, expectedSelfID string, now func() time.Time) *dmSendGuard {
	if now == nil {
		now = time.Now
	}
	return &dmSendGuard{
		base:           base,
		events:         events,
		actions:        actions,
		expectedSelfID: strings.TrimSpace(expectedSelfID),
		now:            now,
	}
}

func (g *dmSendGuard) Send(ctx context.Context, act action.Action) (action.Receipt, error) {
	if err := g.prepareAndAdmit(ctx, act); err != nil {
		return action.Receipt{}, err
	}
	return g.sendBinding(ctx, g.base, act)
}

func (g *dmSendGuard) admitModeOnly(act action.Action) error {
	if g.allowGlobal != nil && !g.allowGlobal() {
		return &action.Error{Code: "global_paused", Permanent: true}
	}
	if g.channelModes != nil {
		if err := g.channelModes.admitModeOnly(act.Channel); err != nil {
			return err
		}
	}
	if g.checkLiveProactive != nil {
		if err := g.checkLiveProactive(act); err != nil {
			return err
		}
	}
	return nil
}

func (g *dmSendGuard) admitFinal(ctx context.Context, act action.Action, source *event.Event) error {
	if g.allowGlobal != nil && !g.allowGlobal() {
		return &action.Error{Code: "global_paused", Permanent: true}
	}
	if g.channelModes != nil {
		if err := g.channelModes.admitBeforeSend(ctx, act, source); err != nil {
			return err
		}
	}
	if g.checkLiveProactive != nil {
		if err := g.checkLiveProactive(act); err != nil {
			return err
		}
	}
	return nil
}

func isProactiveLiveAction(act action.Action) bool {
	if act.Channel != event.ChannelLive {
		return false
	}
	// 面向具体观众或绑定具体入站消息的回复（如点名/直接提问）不属于房间主动接话。
	if strings.TrimSpace(act.AddresseeID) != "" || strings.TrimSpace(act.ReplyToEventID) != "" {
		return false
	}
	return true
}

func makeLiveProactiveActionCheck(roomRef *atomic.Pointer[room.Manager]) func(action.Action) error {
	return makeLiveProactiveActionCheckWithStart(roomRef, nil)
}

func makeLiveProactiveActionCheckWithStart(roomRef *atomic.Pointer[room.Manager], extraSince func() time.Time) func(action.Action) error {
	return func(act action.Action) error {
		if !isProactiveLiveAction(act) {
			return nil
		}
		mgr := roomRef.Load()
		if mgr == nil {
			return nil
		}
		enabled, since := mgr.LiveRoomProactiveState()
		if !enabled {
			return &action.Error{Code: "live_room_proactive_disabled", Permanent: true}
		}
		if extraSince != nil {
			if startAt := extraSince(); !startAt.IsZero() && startAt.After(since) {
				since = startAt
			}
		}
		if !since.IsZero() {
			var metadata action.LiveRoomReplyMetadata
			if json.Unmarshal(act.Metadata, &metadata) != nil || metadata.OpportunityCreatedAt.IsZero() ||
				metadata.OpportunityCreatedAt.Before(since) {
				return &action.Error{Code: "live_room_proactive_backlog_before_enable", Permanent: true}
			}
		}
		return nil
	}
}

func makeLiveProactiveOpportunityCheck(roomRef *atomic.Pointer[room.Manager]) func(attention.Opportunity) (bool, string) {
	return func(op attention.Opportunity) (bool, string) {
		if op.Kind != attention.KindLiveRoom {
			return true, ""
		}
		mgr := roomRef.Load()
		if mgr == nil {
			return true, ""
		}
		enabled, since := mgr.LiveRoomProactiveState()
		if !enabled {
			return false, "live_room_proactive_disabled"
		}
		if !since.IsZero() && (op.CreatedAt.IsZero() || op.CreatedAt.Before(since)) {
			return false, "live_room_proactive_backlog_before_enable"
		}
		return true, ""
	}
}

// prepareAndAdmit 依次完成：快速无 I/O 前置校验 → 来源与防重查库 → 紧贴发送器入口的零 I/O 最终准入复核。
// 确保在查库期间若触发通道关闭、切换仅采集、重开刷新水位或全局暂停，必在真正进入平台发送器前拦下。
func (g *dmSendGuard) prepareAndAdmit(ctx context.Context, act action.Action) error {
	if g.testAllowed != nil && !g.testAllowed(act) {
		return &action.Error{Code: "test_scope", Permanent: true}
	}
	// 审批和恢复可能跨账号重启，发送时重新核对动作主体和目标。
	if strings.HasPrefix(act.IdempotencyKey, "plugin:") && (act.Channel != event.ChannelQQ || act.ActorID != g.qqSelfID || !qqPushTarget(g.qqSelfID, act.ThreadID, act.AddresseeID)) {
		return &action.Error{Code: "plugin_target_invalid", Permanent: true}
	}
	if strings.HasPrefix(act.IdempotencyKey, reminderKey) {
		if err := g.validateReminder(ctx, act); err != nil {
			return err
		}
	}
	if err := g.admitModeOnly(act); err != nil {
		return err
	}
	if g.channelModes == nil && g.channelCheck != nil {
		if err := g.channelCheck(ctx, act); err != nil {
			return err
		}
	}
	if strings.HasPrefix(act.IdempotencyKey, "silence:dm_owner:") {
		if !g.ownerNotification(act) {
			return &action.Error{Code: "dm_owner_invalid", Permanent: true}
		}
		return g.admitFinal(ctx, act, nil)
	}
	var source *event.Event
	if act.Channel == event.ChannelDM {
		loaded, err := g.verifyBeforeSend(ctx, act)
		if err != nil {
			return err
		}
		source = &loaded
	} else if act.Channel == event.ChannelComment {
		if replyTo := strings.TrimSpace(act.ReplyToEventID); replyTo != "" {
			if err := g.checkInboundLedgerBeforeSend(ctx, replyTo); err != nil {
				return err
			}
			if g.events != nil {
				ev, err := g.events.Get(ctx, replyTo)
				if err == nil {
					source = &ev
					if key, ok := event.CommentReplyIdempotencyKey(ev, g.expectedSelfID); ok {
						if err := g.checkCommentAtMostOnce(ctx, act.ID, ev.ID, key); err != nil {
							return err
						}
					}
					if err := g.checkRemoteComment(ctx, ev); err != nil {
						return err
					}
				} else if !errors.Is(err, event.ErrNotFound) {
					return &action.Error{Code: "channel_source_lookup_failed", Cause: err, Retryable: true}
				}
			}
		}
	} else if g.channelModes != nil && g.channelModes.hasAutoReplySince(act.Channel) {
		if replyTo := strings.TrimSpace(act.ReplyToEventID); replyTo != "" && g.events != nil {
			ev, err := g.events.Get(ctx, replyTo)
			if err == nil {
				source = &ev
			} else if !errors.Is(err, event.ErrNotFound) {
				return &action.Error{Code: "channel_source_lookup_failed", Cause: err, Retryable: true}
			}
		}
	}
	return g.admitFinal(ctx, act, source)
}

func (g *dmSendGuard) checkRemoteComment(ctx context.Context, incoming event.Event) error {
	if g.verifyRemoteComment == nil || !requiresInboundLedger(incoming) {
		return nil
	}
	replyStatus, outboundID := g.verifyRemoteComment(ctx, incoming)
	if replyStatus == "false" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return &action.Error{Code: "comment_remote_check_cancelled", Cause: err, Retryable: true}
	}
	code := "comment_remote_unverified"
	detail := "发送前无法重新确认该评论是否已回复。"
	if replyStatus == "true" {
		code = "comment_remote_already_replied"
		detail = "发送前查到同账号已回复该评论。"
	}
	if g.continuity != nil {
		if replyStatus == "true" {
			err := g.continuity.MarkInboundManualReplied(ctx, incoming.ID, outboundID, "", code, detail, g.now().UTC())
			if err != nil {
				return &action.Error{Code: "comment_ledger_check_failed", Cause: err, Retryable: true}
			}
		} else {
			if err := g.continuity.MarkInboundNeedsReview(ctx, incoming.ID, code, detail, g.now().UTC()); err != nil {
				return &action.Error{Code: "comment_ledger_check_failed", Cause: err, Retryable: true}
			}
		}
	}
	return &action.Error{Code: code, Permanent: true}
}

func (g *dmSendGuard) Verify(ctx context.Context, act action.Action) (action.Receipt, error) {
	return g.base.Verify(ctx, act)
}

// 主人通知无入站可绑定，须同时核对接收人、通道和完整私聊线程。
func (g *dmSendGuard) ownerNotification(act action.Action) bool {
	if !strings.HasPrefix(act.IdempotencyKey, "silence:dm_owner:") || act.ReplyToEventID != "" || act.AddresseeID == "" {
		return false
	}
	owners := g.ownerIDs
	if g.ownerIDsFor != nil {
		owners = g.ownerIDsFor(act.Channel)
	}
	for _, id := range owners {
		if strings.TrimSpace(id) != act.AddresseeID {
			continue
		}
		switch act.Channel {
		case event.ChannelDM:
			return g.expectedSelfID != "" && act.ThreadID == "dm:"+g.expectedSelfID+":"+act.AddresseeID
		case event.ChannelQQ:
			return g.qqSelfID != "" && act.ThreadID == "qq:"+g.qqSelfID+":private:"+act.AddresseeID
		}
	}
	return false
}

// verifyBeforeSend 在任何私信外发（自动、重试、人工批准、重启恢复）前执行五重强制核验。
func (g *dmSendGuard) verifyBeforeSend(ctx context.Context, act action.Action) (event.Event, error) {
	if act.Channel != event.ChannelDM {
		return event.Event{}, nil
	}
	replyTo := strings.TrimSpace(act.ReplyToEventID)
	if g.ownerNotification(act) {
		return event.Event{}, nil
	}
	if replyTo == "" {
		return event.Event{}, &action.Error{Code: "dm_missing_reply_to", Permanent: true}
	}
	if g.events == nil {
		return event.Event{}, &action.Error{Code: "dm_source_unavailable", Permanent: true}
	}
	source, err := g.events.Get(ctx, replyTo)
	if err != nil {
		missing := errors.Is(err, event.ErrNotFound)
		return event.Event{}, &action.Error{Code: "dm_source_unavailable", Cause: err, Permanent: missing, Retryable: !missing}
	}
	now := g.now().UTC()
	eligible, reason := event.CheckDMReplyEligibility(source, now, attention.DMReplyWindow)
	manual := selectedInboundReply(ctx, g.continuity, source.ID)
	if !eligible && !manual {
		if reason == "stale_dm" {
			return event.Event{}, &action.Error{Code: "stale_dm_before_send", Permanent: true}
		}
		return event.Event{}, &action.Error{Code: "dm_ineligible_before_send:" + reason, Permanent: true}
	}
	recv, peer, msgKey, ok := event.DMInboundKey(source)
	if !ok {
		return event.Event{}, &action.Error{Code: "dm_identity_invalid", Permanent: true}
	}
	if g.expectedSelfID != "" && recv != g.expectedSelfID {
		return event.Event{}, &action.Error{Code: "dm_account_mismatch", Permanent: true}
	}
	if act.ThreadID != "" && source.ThreadID != "" && act.ThreadID != source.ThreadID {
		return event.Event{}, &action.Error{Code: "dm_thread_mismatch", Permanent: true}
	}
	if act.AddresseeID != "" && act.AddresseeID != peer {
		return event.Event{}, &action.Error{Code: "dm_peer_mismatch", Permanent: true}
	}
	canonicalKey := "dm-reply:" + recv + ":" + peer + ":" + msgKey
	if err := g.checkAtMostOnce(ctx, act.ID, source.ID, canonicalKey); err != nil {
		return event.Event{}, err
	}
	if err := g.checkInboundLedgerBeforeSend(ctx, source.ID); err != nil {
		return event.Event{}, err
	}
	if manual && g.verifyRemoteDM != nil {
		if err := verifySelectedInbound(ctx, g.continuity, g.verifyRemoteDM, source, now); err != nil {
			return event.Event{}, err
		}
		if err := g.checkInboundLedgerBeforeSend(ctx, source.ID); err != nil {
			return event.Event{}, err
		}
	} else if !eligible {
		return event.Event{}, &action.Error{Code: "dm_remote_unverified", Permanent: true}
	}
	return source, nil
}

func (g *dmSendGuard) checkInboundLedgerBeforeSend(ctx context.Context, replyToEventID string) error {
	if g.continuity == nil || strings.TrimSpace(replyToEventID) == "" {
		return nil
	}
	rec, err := g.continuity.GetInboundReply(ctx, replyToEventID)
	if err != nil {
		if errors.Is(err, channel.ErrContinuityNotFound) {
			if g.events != nil {
				if ev, gerr := g.events.Get(ctx, replyToEventID); gerr == nil && requiresInboundLedger(ev) {
					return &action.Error{Code: "inbound_ledger_missing", Retryable: true}
				}
			}
			return nil
		}
		return &action.Error{Code: "inbound_ledger_check_failed", Cause: err, Retryable: true}
	}
	switch rec.Status {
	case channel.InboundManualReplied:
		return &action.Error{Code: "inbound_manual_replied", Permanent: true}
	case channel.InboundRepliedAuto:
		return &action.Error{Code: "inbound_already_replied", Permanent: true}
	case channel.InboundIgnored:
		return &action.Error{Code: "inbound_ignored", Permanent: true}
	case channel.InboundNeedsReview:
		return &action.Error{Code: "inbound_needs_review", Permanent: true}
	default:
		return nil
	}
}

func (g *dmSendGuard) checkCommentAtMostOnce(ctx context.Context, currentActionID, replyToEventID, canonicalKey string) error {
	if g.actions == nil {
		return nil
	}
	var siblings []action.Action
	if lookup, ok := g.actions.(action.ReplyTargetLookup); ok {
		list, err := lookup.ListRepliesByTarget(ctx, event.ChannelComment, replyToEventID, canonicalKey)
		if err != nil {
			return &action.Error{Code: "comment_ledger_check_failed", Cause: err, Retryable: true}
		}
		siblings = list
	} else if existing, err := g.actions.GetByKey(ctx, canonicalKey); err == nil {
		siblings = append(siblings, existing)
	}
	for _, other := range siblings {
		if other.ID == currentActionID {
			continue
		}
		switch other.Status {
		case action.StatusAcked:
			return &action.Error{Code: "comment_already_replied", Permanent: true}
		case action.StatusUnknown, action.StatusSending:
			return &action.Error{Code: "comment_reply_uncertain", Unknown: true}
		}
	}
	return nil
}

func (g *dmSendGuard) checkAtMostOnce(ctx context.Context, currentActionID, replyToEventID, canonicalKey string) error {
	if g.actions == nil {
		return nil
	}
	var siblings []action.Action
	if lookup, ok := g.actions.(action.DMReplyLookup); ok {
		list, err := lookup.ListDMRepliesByTarget(ctx, replyToEventID, canonicalKey)
		if err != nil {
			return &action.Error{Code: "dm_ledger_check_failed", Cause: err, Retryable: true}
		}
		siblings = list
	} else {
		if existing, err := g.actions.GetByKey(ctx, canonicalKey); err == nil {
			siblings = append(siblings, existing)
		}
	}
	for _, other := range siblings {
		if other.ID == currentActionID {
			continue
		}
		switch other.Status {
		case action.StatusAcked:
			return &action.Error{Code: "dm_already_replied", Permanent: true}
		case action.StatusUnknown, action.StatusSending:
			return &action.Error{Code: "dm_reply_uncertain", Unknown: true}
		}
	}
	return nil
}

var _ action.Sender = (*dmSendGuard)(nil)

// sweepStaleDMApprovals 在启动恢复阶段清理已过期、无来源、换号或已回复的旧待审私信动作，
// 避免历史遗留审批被误放行或长期阻塞队列。
func (a *App) sweepStaleDMApprovals(ctx context.Context) {
	if a == nil || a.Dispatcher == nil || a.Stores.Actions == nil || a.Stores.Events == nil {
		return
	}
	lister, ok := a.Stores.Actions.(action.Lister)
	if !ok {
		return
	}
	waiting, err := lister.ListActions(ctx, action.StatusWaitingApproval, 200)
	if err != nil || len(waiting) == 0 {
		return
	}
	expectedSelfID := strings.TrimSpace(a.Config.Channels.DM.SelfID)
	if expectedSelfID == "" {
		expectedSelfID = strings.TrimSpace(a.Config.Identity.SelfID)
	}
	guard := newDMSendGuard(nil, a.Stores.Events, a.Stores.Actions, expectedSelfID, a.Now)
	guard.ownerIDsFor = a.Config.OwnerIDsFor
	for _, act := range waiting {
		if act.Channel != event.ChannelDM {
			continue
		}
		if _, err := guard.verifyBeforeSend(ctx, act); err != nil {
			code := "dm_recovery_ineligible"
			var aerr *action.Error
			if errors.As(err, &aerr) && aerr.Code != "" {
				code = aerr.Code
			}
			rejected, rerr := a.Dispatcher.Reject(ctx, act.ID, "dm_recovery_guard:"+code)
			if rerr == nil && rejected.OpportunityID != "" && a.Stores.Attention != nil {
				_ = a.Stores.Attention.MarkOpportunity(ctx, rejected.OpportunityID, attention.StatusExpired, "dm_recovery_guard:"+code)
			}
		}
	}
}

func (r *channelRouter) Verify(ctx context.Context, act action.Action) (action.Receipt, error) {
	sender, err := r.sender(act.Channel)
	if err != nil {
		return action.Receipt{}, err
	}
	return sender.Verify(ctx, act)
}

func (r *channelRouter) sender(ch event.Channel) (action.Sender, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	sender := r.senders[ch]
	if sender == nil {
		return nil, &sendError{Code: "channel_unavailable", Cause: fmt.Errorf("通道 %s 未装配", ch)}
	}
	return sender, nil
}

type sendError struct {
	Code  string
	Cause error
}

func (e *sendError) Error() string     { return "动作发送失败（" + e.Code + "）" }
func (e *sendError) Unwrap() error     { return e.Cause }
func (e *sendError) ErrorCode() string { return e.Code }

var _ action.Sender = (*channelRouter)(nil)

type channelAccounts struct {
	channels []channel.Channel
	runtime  *channelRuntime
	modes    *channelModeController
	operator *operator.Service
	cfg      configv2.Config
}

func (a channelAccounts) ListAccounts(_ context.Context, limit int) ([]webv2.Account, error) {
	mounted := map[event.Channel]channel.Channel{}
	order := make([]event.Channel, 0, len(channel.ManagedChannels)+len(a.channels))
	seen := map[event.Channel]bool{}
	for _, name := range channel.ManagedChannels {
		order = append(order, name)
		seen[name] = true
	}
	for _, ch := range a.channels {
		if ch == nil {
			continue
		}
		mounted[ch.Name()] = ch
		if !seen[ch.Name()] {
			order = append(order, ch.Name())
			seen[ch.Name()] = true
		}
	}
	out := make([]webv2.Account, 0, len(order))
	states := map[event.Channel]channelState{}
	if a.runtime != nil {
		states = a.runtime.snapshot()
	}
	globalPaused := a.operator != nil && !a.operator.AllowReply()
	caps := webv2.AccountCapabilities{
		QRLogin: false,
		Renew:   false,
		Switch:  false,
		Note:    "扫码登录、凭据续期与多账号切换尚未接通，当前请在环境变量或凭据文件中更新后重启。",
	}
	for _, name := range order {
		ch := mounted[name]
		modeState, hasMode := a.modes.get(name)
		if !hasMode {
			modeState = channelModeState{
				Channel:    name,
				Configured: ch != nil,
				CanControl: false,
				Mode:       channel.ModeOff,
			}
			if ch != nil {
				modeState.Mode = channel.ModeAutoReply
			}
		}
		var (
			chStatus    string
			note        string
			lastChecked *time.Time
			lastEvent   *time.Time
			reconnects  int
		)
		if ch != nil {
			health := ch.Health()
			rt := states[name]
			chStatus, note = channelStatus(health, rt)
			if modeState.Mode == channel.ModeOff && (chStatus == "" || chStatus == "starting" || chStatus == "offline") {
				chStatus = "stopped"
			}
			if !rt.UpdatedAt.IsZero() {
				t := rt.UpdatedAt.UTC()
				lastChecked = &t
			}
			if !health.LastEventAt.IsZero() {
				t := health.LastEventAt.UTC()
				lastEvent = &t
			}
			reconnects = rt.Reconnects
			if health.Reconnects > reconnects {
				reconnects = health.Reconnects
			}
		} else if !modeState.Configured {
			chStatus = "unconfigured"
		} else if modeState.Mode == channel.ModeOff {
			chStatus = "stopped"
		} else {
			chStatus = "offline"
		}
		loginStatus, credSource, roomID, displayName := a.accountLoginMeta(name, chStatus, note)
		out = append(out, webv2.Account{
			ID:                 string(name),
			Channel:            string(name),
			Platform:           platformForChannel(name),
			DisplayName:        displayName,
			Configured:         modeState.Configured,
			CanControl:         modeState.CanControl,
			RunMode:            string(modeState.Mode),
			AutoReplySince:     modeState.AutoReplySince,
			GlobalPaused:       globalPaused,
			UnconfiguredReason: modeState.UnconfiguredReason,
			ModeLockedReason:   modeState.ModeLockedReason,
			ModeUpdatedAt:      modeState.UpdatedAt,
			ModeUpdatedBy:      modeState.UpdatedBy,
			Status:             chStatus,
			ChannelStatus:      chStatus,
			LoginStatus:        loginStatus,
			CredentialSource:   credSource,
			RoomID:             roomID,
			HealthNote:         note,
			LastCheckedAt:      lastChecked,
			LastEventAt:        lastEvent,
			Reconnects:         reconnects,
			Capabilities:       caps,
		})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func platformForChannel(ch event.Channel) string {
	switch ch {
	case event.ChannelLive, event.ChannelComment, event.ChannelDM:
		return "bilibili"
	case event.ChannelQQ:
		return "qq"
	default:
		return string(ch)
	}
}

func (a channelAccounts) accountLoginMeta(name event.Channel, chStatus, healthNote string) (loginStatus, credSource, roomID, displayName string) {
	var envName, fileEnvName, selfID string
	switch name {
	case event.ChannelLive:
		envName = a.cfg.Channels.Live.CookieEnv
		fileEnvName = a.cfg.Channels.Live.CookieFileEnv
		roomID = strings.TrimSpace(a.cfg.Channels.Live.RoomID)
		selfID = strings.TrimSpace(a.cfg.Channels.Live.SelfID)
		displayName = "B站直播"
	case event.ChannelComment:
		envName = a.cfg.Channels.Comment.CookieEnv
		fileEnvName = a.cfg.Channels.Comment.CookieFileEnv
		selfID = strings.TrimSpace(a.cfg.Channels.Comment.SelfID)
		displayName = "B站评论"
	case event.ChannelDM:
		envName = a.cfg.Channels.DM.CookieEnv
		fileEnvName = a.cfg.Channels.DM.CookieFileEnv
		selfID = strings.TrimSpace(a.cfg.Channels.DM.SelfID)
		displayName = "B站私信"
	case event.ChannelQQ:
		envName = a.cfg.Channels.QQ.TokenEnv
		selfID = strings.TrimSpace(a.cfg.Channels.QQ.SelfID)
		displayName = "QQ 通道"
	default:
		displayName = string(name)
	}
	if selfID != "" {
		displayName += "（UID " + selfID + "）"
	}
	hasCred, sourceLabel := inspectCredentialPresence(envName, fileEnvName)
	credSource = sourceLabel
	lowerNote := strings.ToLower(healthNote)
	switch {
	case !hasCred:
		loginStatus = "missing"
	case strings.Contains(lowerNote, "auth") || strings.Contains(lowerNote, "cookie") ||
		strings.Contains(lowerNote, "login") || strings.Contains(lowerNote, "401") ||
		strings.Contains(healthNote, "凭据") || strings.Contains(healthNote, "登录"):
		loginStatus = "auth_error"
	case chStatus == "active":
		loginStatus = "authenticated"
	default:
		loginStatus = "configured_unverified"
	}
	return loginStatus, credSource, roomID, displayName
}

// inspectCredentialPresence 仅探测环境变量或凭据文件是否非空，绝不读取或回传凭据原文。
func inspectCredentialPresence(envName, fileEnvName string) (bool, string) {
	if key := strings.TrimSpace(envName); key != "" {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true, "环境变量 " + key + "（已配置）"
		}
	}
	if key := strings.TrimSpace(fileEnvName); key != "" {
		path := strings.TrimSpace(os.Getenv(key))
		if path != "" {
			if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 0 {
				return true, "凭据文件 " + key + "（已配置）"
			}
			return false, "凭据文件 " + key + "（缺失或为空）"
		}
	}
	return false, "未检测到已配置的凭据"
}

func channelStatus(health channel.Health, runtime channelState) (string, string) {
	if runtime.Status != "" {
		note := runtime.LastError
		if note == "" || (note == "通道健康检查异常" && health.LastError != "" && health.LastError != "channel_error") {
			note = health.LastError
		}
		return runtime.Status, note
	}
	if health.Running && health.OK {
		return "active", ""
	}
	if health.Running {
		return "degraded", health.LastError
	}
	return "offline", health.LastError
}

type channelState struct {
	Status     string
	LastError  string
	Reconnects int
	UpdatedAt  time.Time
}

type channelRuntime struct {
	mu     sync.RWMutex
	states map[event.Channel]channelState
}

func newChannelRuntime(channels []channel.Channel) *channelRuntime {
	r := &channelRuntime{states: map[event.Channel]channelState{}}
	for _, ch := range channels {
		if ch != nil {
			r.states[ch.Name()] = channelState{Status: "starting"}
		}
	}
	return r
}

func (r *channelRuntime) markStarting(name event.Channel, at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.states[name]
	state.Status = "starting"
	state.LastError = ""
	state.UpdatedAt = at
	r.states[name] = state
}

func (r *channelRuntime) markStopped(name event.Channel, at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.states[name]
	state.Status = "stopped"
	state.LastError = ""
	state.UpdatedAt = at
	r.states[name] = state
}

func (r *channelRuntime) markActive(name event.Channel, at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.states[name]
	state.Status = "active"
	state.LastError = ""
	state.UpdatedAt = at
	r.states[name] = state
}

func (r *channelRuntime) markFailure(name event.Channel, at time.Time) int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.states[name]
	state.Status = "degraded"
	state.LastError = "通道启动失败，等待重连"
	state.Reconnects++
	state.UpdatedAt = at
	r.states[name] = state
	return state.Reconnects
}

func (r *channelRuntime) markDegraded(name event.Channel, at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.states[name]
	if state.Status == "active" || state.Status == "" {
		state.Status = "degraded"
		state.LastError = "通道健康检查异常"
		state.UpdatedAt = at
	}
	r.states[name] = state
}

func (r *channelRuntime) snapshot() map[event.Channel]channelState {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[event.Channel]channelState, len(r.states))
	for name, state := range r.states {
		out[name] = state
	}
	return out
}

func (r *channelRuntime) status(name event.Channel) channelState {
	if r == nil {
		return channelState{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.states[name]
}
