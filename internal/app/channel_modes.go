package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/obs"
	webv2 "RaiseMyFish/internal/web"
)

type channelModeState struct {
	Channel            event.Channel
	Configured         bool
	CanControl         bool
	Mode               channel.RunMode
	AutoReplySince     *time.Time
	Revision           int64
	NextSeq            int64
	PendingNonAutoSeq  int64
	UnconfiguredReason string
	ModeLockedReason   string
	UpdatedBy          string
	Reason             string
	UpdatedAt          *time.Time
}

type channelModeController struct {
	mu         sync.RWMutex
	store      channel.ModeStore
	continuity channel.ContinuityStore
	now        func() time.Time
	enforced   bool
	states     map[event.Channel]channelModeState
}

func newChannelModeController(
	ctx context.Context,
	cfg configv2.Config,
	channels []channel.Channel,
	store channel.ModeStore,
	now func() time.Time,
	demoMode bool,
) (*channelModeController, error) {
	if now == nil {
		now = time.Now
	}
	mounted := map[event.Channel]channel.Channel{}
	for _, ch := range channels {
		if ch != nil {
			mounted[ch.Name()] = ch
		}
	}
	// 纯无通道 dry-run 测试实例（未启用任何外部通道且非房间专用模式）不因缺外部通道而阻断合成演练；
	// 只要启用了任意通道、进入正式投递或开启房间专用模式，即全面执行单通道开关门禁。
	headlessDryRun := !demoMode && cfg.Action.DryRun && len(mounted) == 0 && !cfg.Attention.LiveDirectOnly
	ctrl := &channelModeController{
		store:    store,
		now:      now,
		enforced: !headlessDryRun,
		states:   map[event.Channel]channelModeState{},
	}
	for _, ch := range channel.ManagedChannels {
		ctrl.states[ch] = initialChannelModeState(cfg, ch, mounted[ch] != nil, demoMode)
	}
	if store != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		persisted, err := store.ListChannelModes(ctx)
		if err != nil {
			return nil, fmt.Errorf("读取通道运行开关失败：%w", err)
		}
		for _, item := range persisted {
			st, ok := ctrl.states[item.Channel]
			if !ok {
				continue
			}
			// 未配置或被房间专用模式锁定的通道，即使数据库里有历史记录也强制保持关闭。
			if !st.Configured || !st.CanControl {
				st.Mode = channel.ModeOff
				st.AutoReplySince = nil
				ctrl.states[item.Channel] = st
				continue
			}
			if !channel.ValidRunMode(item.Mode) {
				continue
			}
			st.Mode = item.Mode
			if item.AutoReplySince != nil && !item.AutoReplySince.IsZero() {
				t := item.AutoReplySince.UTC()
				st.AutoReplySince = &t
			} else {
				st.AutoReplySince = nil
			}
			if item.Revision > st.Revision {
				st.Revision = item.Revision
			}
			if item.Revision > st.NextSeq {
				st.NextSeq = item.Revision
			}
			st.UpdatedBy = item.UpdatedBy
			st.Reason = item.Reason
			if !item.UpdatedAt.IsZero() {
				t := item.UpdatedAt.UTC()
				st.UpdatedAt = &t
			}
			ctrl.states[item.Channel] = st
		}
	}
	return ctrl, nil
}

func initialChannelModeState(cfg configv2.Config, ch event.Channel, isMounted bool, demoMode bool) channelModeState {
	st := channelModeState{
		Channel: ch,
		Mode:    channel.ModeOff,
	}
	if demoMode {
		switch ch {
		case event.ChannelDM:
			if cfg.Attention.LiveDirectOnly && !cfg.Channels.DM.Enabled {
				reason := "房间专用入口禁止启用私信通道（live_direct_only=true 且 channels.dm.enabled=false）"
				st.Configured = false
				st.CanControl = false
				st.UnconfiguredReason = reason
				st.ModeLockedReason = reason
				return st
			}
		}
		st.Configured = true
		st.CanControl = true
		st.Mode = channel.ModeAutoReply
		return st
	}

	switch ch {
	case event.ChannelLive:
		if cfg.Channels.Live.Enabled && isMounted {
			st.Configured = true
			st.CanControl = true
			st.Mode = channel.ModeAutoReply
			return st
		}
		reason := describeUnconfiguredChannel(cfg, ch, isMounted)
		st.UnconfiguredReason = reason
		st.ModeLockedReason = reason
		return st
	case event.ChannelDM:
		if cfg.Channels.DM.Enabled && isMounted {
			st.Configured = true
			st.CanControl = true
			st.Mode = channel.ModeAutoReply
			return st
		}
		reason := describeUnconfiguredChannel(cfg, ch, isMounted)
		st.UnconfiguredReason = reason
		st.ModeLockedReason = reason
		return st
	case event.ChannelComment:
		if cfg.Channels.Comment.Enabled && isMounted {
			st.Configured = true
			st.CanControl = true
			st.Mode = channel.ModeAutoReply
			return st
		}
		reason := describeUnconfiguredChannel(cfg, ch, isMounted)
		st.UnconfiguredReason = reason
		st.ModeLockedReason = reason
		return st
	default:
		return st
	}
}

func describeUnconfiguredChannel(cfg configv2.Config, ch event.Channel, isMounted bool) string {
	switch ch {
	case event.ChannelDM:
		if !cfg.Channels.DM.Enabled {
			if cfg.Attention.LiveDirectOnly {
				return "房间专用入口禁止启用私信通道（live_direct_only=true 且 channels.dm.enabled=false）"
			}
			hasCred, _ := inspectCredentialPresence(cfg.Channels.DM.CookieEnv, cfg.Channels.DM.CookieFileEnv)
			if !hasCred {
				return "配置未启用私信通道（channels.dm.enabled=false），且未检测到 B 站凭据"
			}
			return "配置未启用私信通道（channels.dm.enabled=false）"
		}
		if !isMounted {
			return "私信通道未完成装配"
		}
	case event.ChannelLive:
		if !cfg.Channels.Live.Enabled {
			if strings.TrimSpace(cfg.Channels.Live.RoomID) == "" {
				return "配置未启用直播弹幕通道（channels.live.enabled=false），且未配置房间号"
			}
			return "配置未启用直播弹幕通道（channels.live.enabled=false）"
		}
		if !isMounted {
			return "直播弹幕通道未完成装配"
		}
	case event.ChannelComment:
		if !cfg.Channels.Comment.Enabled {
			hasCred, _ := inspectCredentialPresence(cfg.Channels.Comment.CookieEnv, cfg.Channels.Comment.CookieFileEnv)
			if !hasCred {
				return "配置未启用评论通道（channels.comment.enabled=false），且未检测到 B 站凭据"
			}
			return "配置未启用评论通道（channels.comment.enabled=false）"
		}
		if !isMounted {
			return "评论通道未完成装配"
		}
	}
	return "该通道未配置或未启用"
}

func (c *channelModeController) get(ch event.Channel) (channelModeState, bool) {
	if c == nil {
		return channelModeState{Channel: ch, Configured: true, CanControl: true, Mode: channel.ModeAutoReply}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	st, ok := c.states[ch]
	if !ok {
		return channelModeState{Channel: ch, Configured: true, CanControl: true, Mode: channel.ModeAutoReply}, false
	}
	if st.AutoReplySince != nil {
		t := st.AutoReplySince.UTC()
		st.AutoReplySince = &t
	}
	if st.UpdatedAt != nil {
		t := st.UpdatedAt.UTC()
		st.UpdatedAt = &t
	}
	return st, true
}

func (c *channelModeController) modeOf(ch event.Channel) channel.RunMode {
	st, ok := c.get(ch)
	if !ok {
		return channel.ModeAutoReply
	}
	return st.Mode
}

func (c *channelModeController) roomGate(ch event.Channel) (allowReply bool, autoReplySince time.Time, blockReason string) {
	if c == nil || !c.enforced {
		return true, time.Time{}, ""
	}
	st, ok := c.get(ch)
	if !ok {
		return true, time.Time{}, ""
	}
	if st.Mode != channel.ModeAutoReply {
		return false, time.Time{}, "channel_mode_blocked:" + string(st.Mode)
	}
	if st.AutoReplySince != nil && !st.AutoReplySince.IsZero() {
		autoReplySince = st.AutoReplySince.UTC()
	}
	return true, autoReplySince, ""
}

func (c *channelModeController) isManualOverride(ctx context.Context, source *event.Event) bool {
	if c == nil || c.continuity == nil || source == nil || strings.TrimSpace(source.ID) == "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rec, err := c.continuity.GetInboundReply(ctx, source.ID)
	return err == nil && rec.ManualOverride && rec.Status != channel.InboundIgnored && rec.Status != channel.InboundManualReplied
}

func (c *channelModeController) checkOpportunity(ctx context.Context, op attention.Opportunity, source *event.Event, _ time.Time) (bool, string) {
	if c == nil || !c.enforced {
		return true, ""
	}
	st, ok := c.get(op.Channel)
	if !ok {
		return true, ""
	}
	if st.Mode != channel.ModeAutoReply {
		return false, "channel_mode_blocked:" + string(st.Mode)
	}
	if st.AutoReplySince != nil && !st.AutoReplySince.IsZero() {
		if c.isManualOverride(ctx, source) {
			return true, ""
		}
		since := st.AutoReplySince.UTC()
		if source != nil {
			if eventPredatesSince(*source, since) {
				return false, "channel_backlog_before_enable"
			}
			return true, ""
		}
		if len(op.Triggers) > 0 {
			for _, trig := range op.Triggers {
				if !trig.OccurredAt.IsZero() && !trig.OccurredAt.Before(since) {
					return true, ""
				}
			}
			return false, "channel_backlog_before_enable"
		}
		if op.CreatedAt.IsZero() || op.CreatedAt.Before(since) {
			return false, "channel_backlog_before_enable"
		}
	}
	return true, ""
}

func (c *channelModeController) admitModeOnly(ch event.Channel) error {
	if c == nil || !c.enforced {
		return nil
	}
	st, ok := c.get(ch)
	if !ok {
		return nil
	}
	if st.Mode != channel.ModeAutoReply {
		return &action.Error{Code: "channel_mode_blocked:" + string(st.Mode), Permanent: true}
	}
	return nil
}

func (c *channelModeController) hasAutoReplySince(ch event.Channel) bool {
	if c == nil || !c.enforced {
		return false
	}
	st, ok := c.get(ch)
	return ok && st.AutoReplySince != nil && !st.AutoReplySince.IsZero()
}

// admitBeforeSend 在完成所有查库/防重后、真正进入发送器前执行零 I/O 最终准入复核。
func (c *channelModeController) admitBeforeSend(ctx context.Context, act action.Action, source *event.Event) error {
	if c == nil || !c.enforced {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	st, ok := c.get(act.Channel)
	if !ok {
		return nil
	}
	if st.Mode != channel.ModeAutoReply {
		return &action.Error{Code: "channel_mode_blocked:" + string(st.Mode), Permanent: true}
	}
	if st.AutoReplySince != nil && !st.AutoReplySince.IsZero() {
		if c.isManualOverride(ctx, source) {
			return nil
		}
		since := st.AutoReplySince.UTC()
		if source != nil {
			if eventPredatesSince(*source, since) {
				return &action.Error{Code: "channel_backlog_before_enable", Permanent: true}
			}
			return nil
		}
		if act.CreatedAt.IsZero() || act.CreatedAt.Before(since) {
			return &action.Error{Code: "channel_backlog_before_enable", Permanent: true}
		}
	}
	return nil
}

func (c *channelModeController) checkBeforeSend(ctx context.Context, act action.Action, events event.Log) error {
	if err := c.admitModeOnly(act.Channel); err != nil {
		return err
	}
	var source *event.Event
	if c.hasAutoReplySince(act.Channel) {
		replyTo := strings.TrimSpace(act.ReplyToEventID)
		if replyTo != "" && events != nil {
			ev, err := events.Get(ctx, replyTo)
			if err == nil {
				source = &ev
			} else if !errors.Is(err, event.ErrNotFound) {
				return &action.Error{Code: "channel_source_lookup_failed", Cause: err, Retryable: true}
			}
		}
	}
	return c.admitBeforeSend(ctx, act, source)
}

func eventPredatesSince(ev event.Event, since time.Time) bool {
	if since.IsZero() {
		return false
	}
	evTime := ev.OccurredAt
	if evTime.IsZero() {
		evTime = ev.ReceivedAt
	}
	if evTime.IsZero() || evTime.Before(since) {
		return true
	}
	if !ev.ReceivedAt.IsZero() && ev.ReceivedAt.Before(since) {
		return true
	}
	return false
}

func (c *channelModeController) set(ctx context.Context, ch event.Channel, mode channel.RunMode, actor, reason string) (prev channel.RunMode, setting channel.ModeSetting, err error) {
	if !channel.IsManagedChannel(ch) {
		return "", channel.ModeSetting{}, fmt.Errorf("%w：%s", channel.ErrInvalidChannel, ch)
	}
	if !channel.ValidRunMode(mode) {
		return "", channel.ModeSetting{}, channel.ErrInvalidMode
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "operator"
	}
	reason = strings.TrimSpace(reason)

	c.mu.Lock()
	st, ok := c.states[ch]
	if !ok || !st.Configured || !st.CanControl {
		lockMsg := st.ModeLockedReason
		if lockMsg == "" {
			lockMsg = st.UnconfiguredReason
		}
		if lockMsg == "" {
			lockMsg = "该通道未配置，禁止修改运行开关"
		}
		c.mu.Unlock()
		return "", channel.ModeSetting{}, fmt.Errorf("%w：%s", channel.ErrModeLocked, lockMsg)
	}
	prev = st.Mode
	st.NextSeq++
	seq := st.NextSeq
	now := c.now().UTC()
	var since *time.Time
	if mode == channel.ModeAutoReply {
		if prev != channel.ModeAutoReply || st.PendingNonAutoSeq > st.Revision {
			t := now
			since = &t
		} else if st.AutoReplySince != nil && !st.AutoReplySince.IsZero() {
			t := st.AutoReplySince.UTC()
			since = &t
		}
	} else {
		st.PendingNonAutoSeq = seq
		if st.AutoReplySince != nil && !st.AutoReplySince.IsZero() {
			t := st.AutoReplySince.UTC()
			since = &t
		}
	}
	c.states[ch] = st
	setting = channel.ModeSetting{
		Channel:        ch,
		Mode:           mode,
		AutoReplySince: since,
		Revision:       seq,
		UpdatedBy:      actor,
		Reason:         reason,
		UpdatedAt:      now,
	}
	c.mu.Unlock()

	if c.store != nil {
		if err := c.store.SaveChannelMode(ctx, setting); err != nil {
			c.mu.Lock()
			if cur, ok := c.states[ch]; ok && cur.PendingNonAutoSeq == seq {
				cur.PendingNonAutoSeq = 0
				c.states[ch] = cur
			}
			c.mu.Unlock()
			return prev, channel.ModeSetting{}, err
		}
	}

	c.mu.Lock()
	cur := c.states[ch]
	if seq >= cur.Revision {
		cur.Mode = setting.Mode
		cur.Revision = seq
		if cur.PendingNonAutoSeq == seq {
			cur.PendingNonAutoSeq = 0
		}
		if setting.AutoReplySince != nil {
			t := setting.AutoReplySince.UTC()
			cur.AutoReplySince = &t
		} else {
			cur.AutoReplySince = nil
		}
		cur.UpdatedBy = setting.UpdatedBy
		cur.Reason = setting.Reason
		t := setting.UpdatedAt.UTC()
		cur.UpdatedAt = &t
		c.states[ch] = cur
	}
	c.mu.Unlock()
	return prev, setting, nil
}

// ChannelMode 返回指定通道当前的有效运行模式。
func (a *App) ChannelMode(ch event.Channel) channel.RunMode {
	if a == nil || a.channelModes == nil {
		return channel.ModeAutoReply
	}
	return a.channelModes.modeOf(ch)
}

// SetChannelMode 即时切换单通道的独立运行模式（关闭 / 仅采集 / 自动回复），持久化并写入审计。
func (a *App) SetChannelMode(ctx context.Context, ch event.Channel, mode channel.RunMode, actor, reason string) (webv2.Account, error) {
	if a == nil || a.channelModes == nil {
		return webv2.Account{}, errors.New("通道模式控制器未初始化")
	}
	prev, setting, err := a.channelModes.set(ctx, ch, mode, actor, reason)
	if err != nil {
		return webv2.Account{}, err
	}
	detail := fmt.Sprintf("from=%s to=%s", prev, setting.Mode)
	if setting.AutoReplySince != nil {
		detail += " auto_reply_since=" + setting.AutoReplySince.UTC().Format(time.RFC3339Nano)
	}
	if setting.Reason != "" {
		detail += " reason=" + setting.Reason
	}
	if a.Stores.Audit != nil {
		_ = a.Stores.Audit.AppendAudit(ctx, obs.AuditEntry{
			ID:       fmt.Sprintf("channel-mode-%s-%d", ch, a.Now().UTC().UnixNano()),
			Actor:    setting.UpdatedBy,
			Action:   "channel_mode_change",
			Subject:  string(ch),
			Decision: string(setting.Mode),
			Detail:   detail,
			At:       setting.UpdatedAt,
		})
	}
	a.syncChannelSupervisor(ch, setting.Mode, setting.Revision)

	accounts, listErr := a.listAccountsSnapshot(ctx, 20)
	if listErr == nil {
		for _, item := range accounts {
			if event.Channel(item.ID) == ch {
				return item, nil
			}
		}
	}
	return webv2.Account{
		ID:             string(ch),
		Channel:        string(ch),
		Platform:       platformForChannel(ch),
		Configured:     true,
		CanControl:     true,
		RunMode:        string(setting.Mode),
		AutoReplySince: setting.AutoReplySince,
		GlobalPaused:   a.Operator != nil && !a.Operator.AllowReply(),
		ModeUpdatedAt:  &setting.UpdatedAt,
		ModeUpdatedBy:  setting.UpdatedBy,
	}, nil
}

func (a *App) listAccountsSnapshot(ctx context.Context, limit int) ([]webv2.Account, error) {
	lister := channelAccounts{
		channels: a.Channels,
		runtime:  a.runtime(),
		modes:    a.channelModes,
		operator: a.Operator,
		cfg:      a.Config,
	}
	return lister.ListAccounts(ctx, limit)
}

func (a *App) findMountedChannel(name event.Channel) channel.Channel {
	for _, ch := range a.Channels {
		if ch != nil && ch.Name() == name {
			return ch
		}
	}
	return nil
}

func (a *App) syncChannelSupervisor(name event.Channel, mode channel.RunMode, rev int64) {
	if a == nil {
		return
	}
	if mode == channel.ModeOff {
		a.stopChannelSupervisor(name, rev)
		return
	}
	ch := a.findMountedChannel(name)
	if ch == nil {
		return
	}
	a.startChannelSupervisor(ch, rev)
}

func (a *App) startChannelSupervisor(ch channel.Channel, rev int64) {
	if a == nil || ch == nil {
		return
	}
	name := ch.Name()
	a.channelCtrlMu.Lock()
	if a.channelSupSeq == nil {
		a.channelSupSeq = map[event.Channel]int64{}
	}
	if rev < a.channelSupSeq[name] {
		a.channelCtrlMu.Unlock()
		return
	}
	if rev > a.channelSupSeq[name] {
		a.channelSupSeq[name] = rev
	}
	if a.channelModes != nil && a.channelModes.modeOf(name) == channel.ModeOff {
		a.channelCtrlMu.Unlock()
		return
	}
	parent := a.channelParentCtx
	if parent == nil || parent.Err() != nil {
		a.channelCtrlMu.Unlock()
		return
	}
	if a.channelSupers == nil {
		a.channelSupers = map[event.Channel]*channelSupervisor{}
	}
	if a.channelGens == nil {
		a.channelGens = map[event.Channel]uint64{}
	}
	if existing := a.channelSupers[name]; existing != nil {
		select {
		case <-existing.done:
			delete(a.channelSupers, name)
		default:
			// 已在运行中，无需重复启动。
			a.channelCtrlMu.Unlock()
			return
		}
	}
	if prevDone := a.channelStopping[name]; prevDone != nil {
		a.channelCtrlMu.Unlock()
		select {
		case <-prevDone:
		case <-time.After(2 * time.Second):
		}
		a.channelCtrlMu.Lock()
		if rev > 0 && a.channelSupSeq[name] != rev {
			a.channelCtrlMu.Unlock()
			return
		}
		parent = a.channelParentCtx
		if parent == nil || parent.Err() != nil {
			a.channelCtrlMu.Unlock()
			return
		}
		if a.channelModes != nil && a.channelModes.modeOf(name) == channel.ModeOff {
			a.channelCtrlMu.Unlock()
			return
		}
		if existing := a.channelSupers[name]; existing != nil {
			a.channelCtrlMu.Unlock()
			return
		}
	}
	a.channelGens[name]++
	gen := a.channelGens[name]
	childCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	sup := &channelSupervisor{cancel: cancel, done: done, gen: gen}
	a.channelSupers[name] = sup
	a.runtime().markStarting(name, a.Now().UTC())
	a.background.Add(1)
	a.channelCtrlMu.Unlock()

	go func() {
		defer a.background.Done()
		defer close(done)
		defer func() {
			a.channelCtrlMu.Lock()
			if cur := a.channelSupers[name]; cur == sup {
				delete(a.channelSupers, name)
			}
			if a.channelStopping != nil && a.channelStopping[name] == done {
				delete(a.channelStopping, name)
			}
			a.channelCtrlMu.Unlock()
		}()
		a.superviseChannel(childCtx, ch, gen)
	}()
}

func (a *App) stopChannelSupervisor(name event.Channel, rev int64) {
	if a == nil {
		return
	}
	a.channelCtrlMu.Lock()
	if a.channelSupSeq == nil {
		a.channelSupSeq = map[event.Channel]int64{}
	}
	if rev < a.channelSupSeq[name] {
		a.channelCtrlMu.Unlock()
		return
	}
	if rev > a.channelSupSeq[name] {
		a.channelSupSeq[name] = rev
	}
	if a.channelModes != nil && a.channelModes.modeOf(name) != channel.ModeOff {
		a.channelCtrlMu.Unlock()
		return
	}
	if a.channelGens == nil {
		a.channelGens = map[event.Channel]uint64{}
	}
	// 递增代数，使正在退出的旧循环无法覆盖已关闭状态。
	a.channelGens[name]++
	sup := a.channelSupers[name]
	if sup != nil {
		delete(a.channelSupers, name)
		if a.channelStopping == nil {
			a.channelStopping = map[event.Channel]chan struct{}{}
		}
		a.channelStopping[name] = sup.done
	}
	a.runtime().markStopped(name, a.Now().UTC())
	a.channelCtrlMu.Unlock()

	if sup != nil {
		sup.cancel()
		select {
		case <-sup.done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (a *App) isChannelGenActive(name event.Channel, gen uint64) bool {
	if a == nil {
		return false
	}
	a.channelCtrlMu.Lock()
	defer a.channelCtrlMu.Unlock()
	if len(a.channelGens) == 0 {
		return true
	}
	return a.channelGens[name] == gen
}
