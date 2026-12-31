package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	coresilence "RaiseMyFish/internal/core/silence"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/contextproviders"
	gatesilence "RaiseMyFish/internal/runtime/silence"
	"RaiseMyFish/internal/runtime/toolruntime"
)

const (
	defaultSilenceQueueCap   = 256
	defaultSilenceRetryBase  = 200 * time.Millisecond
	maxSilenceRetryBackoff   = 5 * time.Second
	silenceEnqueueOpTimeout  = 3 * time.Second
	peerResolvedWindow       = 90 * time.Second
	peerResolvedMaxFollowups = 4
)

type silenceAuditReader interface {
	Records() []coresilence.Decision
}

type silenceEnqueueItem struct {
	owner string
	ev    event.Event
}

// 主动门控独立消费持久队列，也须在生成和执行显式指令前拦截旧对话。
type currentConversationSource struct {
	gatesilence.Source
	modes  *channelModeController
	direct func(event.Event) bool
	since  time.Time
	now    func() time.Time
}

func (q currentConversationSource) Claim(ctx context.Context) (event.Delivery, error) {
	for {
		d, err := q.Source.Claim(ctx)
		if err != nil || !gatesilence.ShadowTarget(d.Event) {
			return d, err
		}
		allow, watermark, _ := q.modes.roomGate(d.Event.Channel)
		if !allow || eventPredatesSince(d.Event, watermark) {
			if err := q.Finish(ctx, d, time.Time{}); err != nil {
				return event.Delivery{}, err
			}
			continue
		}
		// 直播泛聊已有专属开关、水位和拒绝审计，继续交给门控处理。
		if d.Event.Channel == event.ChannelLive && !q.direct(d.Event) {
			return d, nil
		}
		since := attention.ReplyWatermark(d.Event.Channel, q.now(), q.since)
		if !silenceEventTriggerTime(d.Event).Before(since) {
			return d, nil
		}
		if err := q.Finish(ctx, d, time.Time{}); err != nil {
			return event.Delivery{}, err
		}
	}
}

type silenceGateDeps struct {
	source  gatesilence.Source
	store   coresilence.Store
	audit   coresilence.Audit
	closeFn func() error
	enqueue func(context.Context, string, event.Event) error
	reader  silenceAuditReader
}

func (a *App) buildSilenceGateDeps(ctx context.Context) silenceGateDeps {
	if events, ok := a.Stores.Events.(*postgres.EventStore); ok {
		shadow := events.Shadow()
		pgAudit := shadow.NewGateAuditWithContext(ctx)
		return silenceGateDeps{
			source:  shadow,
			store:   shadow,
			audit:   pgAudit,
			closeFn: pgAudit.Close,
			enqueue: shadow.Enqueue,
		}
	}
	if shared, ok := a.Stores.Experiences.(*inmem.ShadowStore); ok {
		memAudit := newInmemSilenceAudit()
		return silenceGateDeps{
			source:  shared,
			store:   inmem.NewCooldowns(),
			audit:   memAudit,
			closeFn: memAudit.Close,
			enqueue: shared.Enqueue,
			reader:  memAudit,
		}
	}
	backend := inmem.New()
	if a.Now != nil {
		backend.DB.SetNow(a.Now)
	}
	q := backend.Shadow()
	memAudit := newInmemSilenceAudit()
	return silenceGateDeps{
		source:  q,
		store:   inmem.NewCooldowns(),
		audit:   memAudit,
		closeFn: memAudit.Close,
		enqueue: q.Enqueue,
		reader:  memAudit,
	}
}

// configureSilenceSubmit 在显式配置主动沉默门控（Enabled && !ShadowMode）且具备 Dispatcher 时，
// 通过正规构造路径自动接入既有受控提案链 SubmitSilenceDecision；
// 默认 ShadowMode=true 或禁用态下不装配，依赖缺失时由 startSilenceGate 安全拒绝。
func (a *App) configureSilenceSubmit() {
	if a == nil || !a.Config.SilenceGate.Enabled || a.Config.SilenceGate.ShadowMode {
		return
	}
	if a.SilenceSubmit != nil || a.Dispatcher == nil {
		return
	}
	a.SilenceSubmit = a.SubmitSilenceDecision
	a.silenceSubmitDefault = true
}

// silenceGateOwnsPublicConversation 定义主动沉默门控的唯一回复归属边界：
// 仅接管公屏/群聊对话入站（live 与 QQ 群聊）；私聊（B 站 DM / QQ 私聊）、评论区（含入站回复账本与防重闭环）
// 及非目标/Context-Only 事件继续归原链路处理，绝不吞掉其他通道或扩大外发权限。
func (a *App) silenceGateOwnsPublicConversation(ch event.Channel, private bool) bool {
	if a == nil || !a.Config.SilenceGate.Enabled || a.Config.SilenceGate.ShadowMode {
		return false
	}
	return ch == event.ChannelLive || (ch == event.ChannelQQ && !private)
}

func (a *App) silenceGateOwnsScene(sc scene.Scene) bool {
	isPrivate := sc.Kind == scene.KindDM || sc.Channel == event.ChannelDM ||
		(sc.Channel == event.ChannelQQ && (strings.TrimSpace(sc.PeerID) != "" || !strings.Contains(strings.ToLower(strings.TrimSpace(sc.ThreadID)), ":group:")))
	return a.silenceGateOwnsPublicConversation(sc.Channel, isPrivate)
}

func (a *App) silenceGateOwnsEvent(e event.Event) bool {
	if e.Domain != "" && e.Domain != event.Conversation {
		return false
	}
	if e.Kind != "" && e.Kind != event.KindMessage {
		return false
	}
	return a.silenceGateOwnsPublicConversation(e.Channel, e.Private())
}

// 两档模型可能属于不同供应商，按实际端点隔离请求去重键。只记录不透明快照号。
func (a *App) recordGateUsage(ctx context.Context, purpose, snapshotID string, resp reasoner.Response, err error, elapsed time.Duration) {
	if purpose != "gate_strong" || a.StrongReasoner == nil || a.Usage == nil {
		a.recordReasonerUsage(ctx, purpose, snapshotID, snapshotID, resp, err, elapsed)
		return
	}
	base := strings.TrimSpace(a.Config.LLM.StrongBaseURL)
	if base == "" {
		base = a.Config.LLM.BaseURL
	}
	model := strings.TrimSpace(resp.Model)
	if model == "" && a.LLMEnabled {
		model = strings.TrimSpace(a.Config.LLM.StrongModel)
	}
	if model == "" {
		model = a.defaultLLMModel()
	}
	if resp.Latency > 0 {
		elapsed = resp.Latency
	}
	usage := resp.EffectiveUsage()
	_, _ = a.Usage.Record(ctx, obs.LLMUsageRecord{
		TraceID: snapshotID, ContextID: snapshotID, Purpose: purpose, Model: model,
		ProviderScope: reasonerProviderScope(a.StrongReasoner, base), RequestID: resp.RequestID,
		PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens, CachedPromptTokens: usage.CachedPromptTokens,
		OK: err == nil, ErrorCode: reasonerUsageErrorCode(err), LatencyMS: int(elapsed.Milliseconds()),
	})
}

// startSilenceGate 按配置启动 V4 主动沉默门控后台循环。
// 1. 影子入队通过有界非阻塞 channel 交由单一后台 goroutine 带超时异步消费，绝不阻塞 App.Ingest V2 热路径；
// 2. gate.Run 遇可恢复错误时按指数退避重启，仅在 ctx.Done() 时优雅退出并关闭审计器刷盘。
func (a *App) startSilenceGate(ctx context.Context) error {
	if !a.Config.SilenceGate.Enabled {
		return nil
	}
	strong := a.StrongReasoner
	if strong == nil {
		strong = a.Reasoner
	}
	if a.Reasoner == nil || strong == nil {
		return errors.New("沉默门控缺少推理模型")
	}

	active := !a.Config.SilenceGate.ShadowMode
	var submit func(context.Context, event.Delivery, gatesilence.Result) error
	if active {
		submit = a.SilenceSubmit
		if submit == nil {
			return errors.New("主动沉默门控缺少提案入口")
		}
		if a.silenceSubmitDefault && a.Dispatcher == nil {
			return errors.New("主动沉默门控缺少动作调度器")
		}
	}

	deps := a.buildSilenceGateDeps(ctx)
	enqueueFn := deps.enqueue
	if a.silenceEnqueueOverride != nil {
		enqueueFn = a.silenceEnqueueOverride
	}
	now := a.Now
	if now == nil {
		now = time.Now
	}
	startAt := now().UTC()
	if active {
		deps.source = currentConversationSource{modes: a.channelModes, Source: deps.source, direct: a.isDirectSilenceEventForApp, since: startAt.Truncate(time.Second), now: now}
	}
	gate, err := gatesilence.New(gatesilence.Options{
		PluginTurn:       a.pluginTurn,
		Direct:           a.isDirectSilenceEventForApp,
		Fast:             a.Reasoner,
		RecordUsage:      a.recordGateUsage,
		Strong:           strong,
		Store:            deps.store,
		Audit:            deps.audit,
		Read:             a.readSilenceSnapshot,
		Now:              a.Now,
		CheckProactive:   a.checkSilenceProactiveDelivery,
		PrepareTurn:      a.prepareSilenceTurn,
		ReplyTemperature: a.Config.LLM.Temperature,
		PrivateMaxTokens: a.Config.EffectivePrivateMaxTokens(),
		Active:           active,
	})
	if err != nil {
		_ = deps.closeFn()
		return err
	}

	gate.WarmActions(a.startupActions)
	queueCap := a.silenceQueueCap
	if queueCap <= 0 {
		queueCap = defaultSilenceQueueCap
	}
	enqueueCh := make(chan silenceEnqueueItem, queueCap)

	a.silenceMu.Lock()
	a.silenceEnqueueCh = enqueueCh
	a.silenceAudit = deps.reader
	if active {
		a.silenceLiveStartAt = startAt
	}
	a.silenceMu.Unlock()

	// 单一受控异步入队消费者：带单次超时，ctx 取消即优雅退出，严禁逐事件起无界 goroutine。
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		defer func() {
			a.silenceMu.Lock()
			if a.silenceEnqueueCh == enqueueCh {
				a.silenceEnqueueCh = nil
			}
			a.silenceMu.Unlock()
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case item := <-enqueueCh:
				enqCtx, cancel := context.WithTimeout(ctx, silenceEnqueueOpTimeout)
				err := enqueueFn(enqCtx, item.owner, item.ev)
				cancel()
				if err != nil && ctx.Err() == nil && a.Metrics != nil {
					a.Metrics.IncFailed()
				}
			}
		}
	}()

	// 门控主循环：遇可恢复错误按指数退避重启，绝不永久停摆；仅在 ctx.Done() 时关闭审计器刷盘。
	retryBase := a.silenceRetryBase
	if retryBase <= 0 {
		retryBase = defaultSilenceRetryBase
	}
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		defer func() {
			_ = deps.closeFn()
		}()
		backoff := retryBase
		for ctx.Err() == nil {
			started := time.Now()
			err := gate.Run(ctx, deps.source, submit)
			if err == nil || ctx.Err() != nil {
				return
			}
			if a.Metrics != nil {
				a.Metrics.IncFailed()
			}
			if time.Since(started) >= maxSilenceRetryBackoff {
				backoff = retryBase
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(maxSilenceRetryBackoff, backoff*2)
		}
	}()
	return nil
}

// SilenceAuditRecords 返回内存模式下已记录的门控审计副本（用于离线测试与诊断）。
func (a *App) SilenceAuditRecords() []coresilence.Decision {
	a.silenceMu.RLock()
	r := a.silenceAudit
	a.silenceMu.RUnlock()
	if r == nil {
		return nil
	}
	return r.Records()
}

// enqueueSilenceShadow 在 V2 主链路落库后以非阻塞旁路投递到有界入队通道。
// 1. Shadow 模式下仅审计公屏和群聊，绝不阻塞 App.Ingest 或改变既有 V2 发送行为；
// 2. 主动模式下仅入队归属沉默门控的公屏/群聊对话事件与非对话事件，不抢占或干扰私聊与评论区 V2 主链路。
func (a *App) enqueueSilenceShadow(res event.AppendResult) {
	if !res.Inserted {
		return
	}
	a.silenceMu.RLock()
	ch := a.silenceEnqueueCh
	a.silenceMu.RUnlock()
	if ch == nil {
		return
	}
	ev := res.Event
	if a.Config.SilenceGate.ShadowMode {
		if !gatesilence.ShadowTarget(ev) {
			return
		}
	} else {
		isConversation := ev.Domain == "" || ev.Domain == event.Conversation
		if isConversation && !a.silenceGateOwnsEvent(ev) {
			return
		}
	}
	owner := strings.TrimSpace(ev.ActorID)
	if owner == "" {
		owner = strings.TrimSpace(a.Config.Identity.SelfID)
	}
	if owner == "" {
		owner = "system"
	}
	select {
	case ch <- silenceEnqueueItem{owner: owner, ev: ev}:
	default:
		if a.Metrics != nil {
			a.Metrics.IncDropped(1)
		}
	}
}

func (a *App) ownerRoute() (event.Channel, string, string, error) {
	for _, ch := range []event.Channel{event.ChannelDM, event.ChannelQQ} {
		if ch == event.ChannelDM && !a.Config.Channels.DM.Enabled || ch == event.ChannelQQ && !a.Config.Channels.QQ.Enabled {
			continue
		}
		for _, raw := range a.Config.OwnerIDsFor(ch) {
			owner := strings.TrimSpace(raw)
			if owner == "" || strings.Contains(owner, ":") {
				continue
			}
			if ch == event.ChannelDM {
				return ch, "dm:" + a.channelSelfID(ch) + ":" + owner, owner, nil
			}
			return ch, "qq:" + a.channelSelfID(ch) + ":private:" + owner, owner, nil
		}
	}
	return "", "", "", &action.Error{Code: "dm_owner_unavailable", Permanent: true}
}

// SubmitSilenceDecision 将主动沉默门控产出的 speak/dm_owner 候选转为幂等提案，
// 经由既有 Dispatcher -> Policy/Approval -> ActionLedger -> dmSendGuard -> 平台发送器闭环执行，
// 与 V2 共享 reply:<thread>:<event_id> 幂等键并回写已确认动作到场景，防止 V2 与沉默门控双发。
func (a *App) SubmitSilenceDecision(ctx context.Context, d event.Delivery, out gatesilence.Result) error {
	if a == nil || a.Dispatcher == nil {
		return errors.New("动作调度器未装配")
	}
	if out.Shadow || (out.Action != "speak" && out.Action != "dm_owner") {
		return nil
	}
	text := strings.TrimSpace(out.Text)
	if text == "" {
		return nil
	}
	e := d.Event
	channel := e.Channel
	threadID := e.ThreadID
	addresseeID := e.ActorID
	replyTo := e.ID
	mode := action.ModeFast
	if channel == event.ChannelDM || channel == event.ChannelComment || channel == event.ChannelQQ {
		mode = action.ModeDeep
	}
	idempotencyKey := "reply:" + threadID + ":" + e.ID
	var metadata json.RawMessage
	if out.Action == "speak" {
		// 仅允许主动沉默门控接管范围内的公屏/群聊对话事件提交回复，防止扩大外发权限或越界替代 DM/评论。
		if !a.silenceGateOwnsPublicConversation(e.Channel, e.Private()) && (a.Config.SilenceGate.Enabled && !a.Config.SilenceGate.ShadowMode) {
			return nil
		}
		if e.Private() || e.Channel == event.ChannelDM || e.Channel == event.ChannelComment || event.IsContextOnlySelfKind(e.Kind) {
			return nil
		}
		// 无论上游调用路径如何，提交前均复用本轮 SnapshotID 与真实内部 trace 核验承诺声明与代主人承诺。
		text = strings.TrimSpace(toolruntime.VerifyCommitmentReply(text, out.SnapshotID, out.Trace))
		if text == "" {
			return nil
		}
		isDirect := out.Direct && a.isDirectSilenceEventForApp(e)
		if e.Channel == event.ChannelLive && !isDirect {
			if reason := a.checkSilenceLiveProactive(e); reason != "" {
				return nil
			}
			triggerAt := silenceEventTriggerTime(e)
			if triggerAt.IsZero() {
				return nil
			}
			encoded, err := json.Marshal(action.LiveRoomReplyMetadata{OpportunityCreatedAt: triggerAt})
			if err != nil {
				return err
			}
			addresseeID = ""
			replyTo = ""
			metadata = encoded
		}
	}
	if out.Action == "dm_owner" {
		var err error
		channel, threadID, addresseeID, err = a.ownerRoute()
		if err != nil {
			return err
		}
		replyTo = ""
		mode = action.ModeDeep
		idempotencyKey = "silence:dm_owner:" + e.ID
	}
	if a.Metrics != nil {
		a.Metrics.IncProposed()
	}
	act, err := a.Dispatcher.Submit(ctx, action.Proposal{
		IdempotencyKey:    idempotencyKey,
		Channel:           channel,
		ThreadID:          threadID,
		ActorID:           a.channelSelfID(channel),
		AddresseeID:       addresseeID,
		ReplyToEventID:    replyTo,
		ContextSnapshotID: out.SnapshotID,
		EvidenceEventIDs:  []string{e.ID},
		Text:              text,
		Mode:              mode,
		Metadata:          metadata,
	})
	if err != nil {
		if a.Metrics != nil {
			a.Metrics.IncFailed()
		}
		return err
	}
	switch act.Status {
	case action.StatusAcked:
		if a.Metrics != nil {
			a.Metrics.IncAcked()
		}
		if a.Room != nil {
			_ = recordActionEvent(ctx, a.Room, a.Config.Identity.SelfName, act)
		}
	case action.StatusWaitingApproval:
		if a.Metrics != nil {
			a.Metrics.IncApproval()
		}
	case action.StatusDead, action.StatusRejected:
		if a.Metrics != nil {
			a.Metrics.IncFailed()
		}
	}
	return nil
}

func silenceEventTriggerTime(e event.Event) time.Time {
	if !e.OccurredAt.IsZero() {
		return e.OccurredAt.UTC()
	}
	if !e.ReceivedAt.IsZero() {
		return e.ReceivedAt.UTC()
	}
	return time.Time{}
}

func (a *App) silenceLiveStartWatermark() time.Time {
	if a == nil {
		return time.Time{}
	}
	a.silenceMu.RLock()
	defer a.silenceMu.RUnlock()
	return a.silenceLiveStartAt
}

// checkSilenceLiveProactive 严格继承 V2 直播主动接话运行时开关与防补发水位：
// 关闭态一律阻断；开启态同时校验重新启用水位与本次启动水位，禁止旧积压借重启或重开被补发。
func (a *App) checkSilenceLiveProactive(e event.Event) string {
	if e.Channel != event.ChannelLive {
		return ""
	}
	if a == nil || a.Room == nil {
		return "live_room_proactive_disabled"
	}
	enabled, since := a.Room.LiveRoomProactiveState()
	if !enabled {
		return "live_room_proactive_disabled"
	}
	if startAt := a.silenceLiveStartWatermark(); !startAt.IsZero() && startAt.After(since) {
		since = startAt
	}
	triggerAt := silenceEventTriggerTime(e)
	if !since.IsZero() && (triggerAt.IsZero() || triggerAt.Before(since)) {
		return "live_room_proactive_backlog_before_enable"
	}
	return ""
}

func (a *App) checkSilenceProactiveDelivery(d event.Delivery) string {
	return a.checkSilenceLiveProactive(d.Event)
}

// prepareSilenceTurn 仅在主动沉默门控命中归属公屏/群聊的真正直呼目标时，
// 复用可信入站端口 toolruntime.ExecuteExplicit 执行显式指令并绑定本轮 snapshotID；
// Shadow 模式、非目标事件、自发事件及公屏泛聊（!snap.Direct）绝不触发任何写入副作用。
func (a *App) prepareSilenceTurn(ctx context.Context, d event.Delivery, snap gatesilence.Snapshot, snapshotID string) ([]toolruntime.Evidence, string, error) {
	if a == nil || !a.Config.SilenceGate.Enabled || a.Config.SilenceGate.ShadowMode {
		return nil, "", nil
	}
	if !snap.Direct || strings.TrimSpace(snapshotID) == "" {
		return nil, "", nil
	}
	e := d.Event
	if !a.silenceGateOwnsEvent(e) || a.isSelfActor(e.Channel, e.ActorID) || !a.isDirectSilenceEventForApp(e) {
		return nil, "", nil
	}
	temporal, ok := a.Stores.Experiences.(toolruntime.TemporalRuntime)
	if !ok || temporal == nil || a.Stores.Events == nil {
		return nil, "", nil
	}
	var sc scene.Scene
	if a.Stores.Scenes != nil && strings.TrimSpace(e.ThreadID) != "" {
		if loaded, err := a.Stores.Scenes.Load(ctx, e.ThreadID); err == nil {
			sc = loaded
		}
	}
	now := time.Now().UTC()
	if a.Now != nil {
		now = a.Now().UTC()
	}
	req := corecontext.Request{
		SnapshotID: snapshotID,
		ThreadID:   e.ThreadID,
		EventSeq:   max(e.Seq, sc.LastSeq),
		Scene:      sc,
		Audience: event.Audience{
			Channel:  e.Channel,
			ThreadID: e.ThreadID,
			ActorID:  e.ActorID,
			Private:  e.Private(),
		},
		SelfID:    a.channelSelfID(e.Channel),
		SelfNames: []string{a.Config.Identity.SelfName},
		OwnerIDs:  append([]string(nil), a.Config.OwnerIDsFor(e.Channel)...),
		Opportunity: &corecontext.Opportunity{
			ID:          "silence:" + e.ID,
			AddresseeID: e.ActorID,
			EventIDs:    []string{e.ID},
			Triggers: []corecontext.Trigger{{
				EventID:    e.ID,
				ActorID:    e.ActorID,
				ActorName:  e.ActorName,
				Text:       e.Text,
				OccurredAt: e.OccurredAt,
			}},
		},
		Now: now,
	}
	trace, err := toolruntime.ExecuteExplicit(ctx, temporal, a.Stores.Events, req)
	if err != nil {
		return nil, "写入未确认，不能宣称成功。", err
	}
	if len(trace) == 0 {
		return nil, "", nil
	}
	parts := make([]string, 0, len(trace))
	for _, item := range trace {
		if s := strings.TrimSpace(item.Summary); s != "" {
			parts = append(parts, s)
		}
	}
	return trace, strings.Join(parts, "；"), nil
}

// channelSelfID 按通道可信配置解析该通道自身账号标识；
// 若通道显式配置了专属 SelfID，则严格只认该通道 SelfID（绝不混用其他通道账号），未配置时回退 Identity.SelfID。
func (a *App) channelSelfID(ch event.Channel) string {
	var configured string
	switch ch {
	case event.ChannelLive:
		configured = strings.TrimSpace(a.Config.Channels.Live.SelfID)
	case event.ChannelComment:
		configured = strings.TrimSpace(a.Config.Channels.Comment.SelfID)
	case event.ChannelDM:
		configured = strings.TrimSpace(a.Config.Channels.DM.SelfID)
	case event.ChannelQQ:
		configured = strings.TrimSpace(a.Config.Channels.QQ.SelfID)
	}
	if configured != "" {
		return configured
	}
	return strings.TrimSpace(a.Config.Identity.SelfID)
}

func (a *App) isSelfActor(ch event.Channel, actorID string) bool {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return false
	}
	if chSelf := a.channelSelfID(ch); chSelf != "" && actorID == chSelf {
		return true
	}
	if idSelf := strings.TrimSpace(a.Config.Identity.SelfID); idSelf != "" && actorID == idSelf {
		return true
	}
	return false
}

func (a *App) isDirectSilenceEventForApp(e event.Event) bool {
	chSelf := a.channelSelfID(e.Channel)
	idSelf := strings.TrimSpace(a.Config.Identity.SelfID)
	selfName := strings.TrimSpace(a.Config.Identity.SelfName)
	if a.isSelfActor(e.Channel, e.ActorID) {
		return false
	}
	// 自有作品评论由评论适配器写入 Identity.SelfID（payload.source == "bili-owned-assets"），
	// 其余场景严格使用对应通道可信配置的 SelfID，避免不同通道账号交叉误判。
	if e.Channel == event.ChannelComment && idSelf != "" && strings.TrimSpace(e.AddresseeID) == idSelf {
		if p, ok := event.ParseCommentProvenance(e); ok && p.Source == "bili-owned-assets" {
			return true
		}
	}
	return event.IsDirectMention(e, chSelf, selfName)
}

func (a *App) readSilenceSnapshot(ctx context.Context, d event.Delivery) (gatesilence.Snapshot, error) {
	e := d.Event
	snap := gatesilence.Snapshot{
		System: strings.TrimSpace(strings.Join([]string{
			strings.TrimSpace(a.Persona.Constitution),
			strings.TrimSpace(a.Persona.Soul),
			strings.TrimSpace(a.Persona.Rules),
		}, "\n")),
		Seq:            max(int64(1), e.Seq),
		PeerSeq:        max(int64(1), e.Seq),
		TriggerRoomSeq: 1,
		RoomSeq:        1,
		Direct:         a.isDirectSilenceEventForApp(e),
		ColdRoom:       d.Reconsider,
	}
	if strings.TrimSpace(e.ThreadID) == "" {
		return snap, nil
	}
	var sc scene.Scene
	if a.Stores.Scenes != nil {
		loaded, err := a.Stores.Scenes.Load(ctx, e.ThreadID)
		if err != nil {
			if !errors.Is(err, scene.ErrNotFound) {
				return gatesilence.Snapshot{}, err
			}
		} else {
			sc = loaded
		}
	}
	if sc.LastSeq > 0 {
		snap.Seq = max(snap.Seq, sc.LastSeq)
	}
	var lines []string
	for _, rec := range sc.Recent {
		if rec.ThreadID != "" && rec.ThreadID != e.ThreadID || rec.Scope == event.ScopeUserPrivate || rec.Scope == event.ScopeSystem {
			continue
		}
		if !a.isSelfActor(e.Channel, rec.ActorID) && rec.Seq > snap.PeerSeq {
			snap.PeerSeq = rec.Seq
		}
		if text := strings.TrimSpace(rec.Text); text != "" {
			lines = append(lines, text)
		}
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	if gatesilence.ShadowTarget(e) {
		repo, _ := a.Stores.Events.(contextproviders.Namesakes)
		ids, _ := a.Stores.Experiences.(cognition.IdentityReader)
		if hint := contextproviders.NicknameHint(ctx, repo, ids, event.Audience{Channel: e.Channel, ThreadID: e.ThreadID, ActorID: e.ActorID}, e.ActorName, a.Config.OwnerIDsFor(e.Channel)); hint != "" {
			lines = append(lines, hint)
		}
	}
	snap.Context = strings.Join(lines, "\n")
	for i := len(sc.RecentActions) - 1; i >= 0 && len(snap.RecentSelf) < 5; i-- {
		act := sc.RecentActions[i]
		if act.Verified && strings.TrimSpace(act.Text) != "" {
			snap.RecentSelf = append(snap.RecentSelf, act.Text)
		}
	}
	// 计算同房真实水位/计数（仅统计同一 ThreadID 在触发事件之后的新增对话消息，不受跨房全局 event_log.seq 影响）。
	a.fillRoomWatermark(ctx, e, sc, &snap)

	snap.HighDensitySpam = a.detectHighDensitySpam(e, sc.Recent)
	snap.Familiar = a.isFamiliarSilenceActor(ctx, e)
	if !snap.ColdRoom {
		snap.ColdRoom = detectColdRoom(e, sc.Recent)
	}
	snap.SceneKind = inferSilenceSceneKind(e, snap)
	if !e.Private() && !snap.Direct {
		followups := a.loadSilenceFollowups(ctx, e, sc)
		snap.PeerResolved = isPeerResolvedByFollowups(e, a.channelSelfID(e.Channel), followups)
	}
	return snap, nil
}

func (a *App) fillRoomWatermark(ctx context.Context, trigger event.Event, sc scene.Scene, snap *gatesilence.Snapshot) {
	if snap == nil || strings.TrimSpace(trigger.ThreadID) == "" {
		return
	}
	limit := int(coresilence.DirectMaxSeqDrift) + 8
	if a.Stores.Events != nil && trigger.Seq > 0 {
		listed, err := a.Stores.Events.List(ctx, event.Query{
			ThreadIDs: []string{trigger.ThreadID},
			AfterSeq:  trigger.Seq,
			Limit:     limit,
		})
		if err == nil {
			var newer int64
			for _, ev := range listed {
				if ev.Seq > snap.Seq {
					snap.Seq = ev.Seq
				}
				if !a.isSelfActor(trigger.Channel, ev.ActorID) && ev.Seq > snap.PeerSeq {
					snap.PeerSeq = ev.Seq
				}
				if ev.ID == trigger.ID {
					continue
				}
				if ev.Kind == "" || ev.Kind == event.KindMessage {
					newer++
				}
			}
			snap.TriggerRoomSeq = 1
			snap.RoomSeq = 1 + newer
			return
		}
	}
	var newer int64
	for _, rec := range sc.Recent {
		if rec.ID == trigger.ID {
			continue
		}
		if rec.Kind != "" && rec.Kind != event.KindMessage {
			continue
		}
		if trigger.Seq > 0 && rec.Seq > 0 {
			if rec.Seq > trigger.Seq {
				newer++
			}
		} else if !trigger.OccurredAt.IsZero() && !rec.At.IsZero() && rec.At.After(trigger.OccurredAt) {
			newer++
		}
	}
	snap.TriggerRoomSeq = 1
	snap.RoomSeq = 1 + newer
}

func (a *App) isFamiliarSilenceActor(ctx context.Context, e event.Event) bool {
	actorID := strings.TrimSpace(e.ActorID)
	if actorID == "" {
		return false
	}
	if corecontext.IsOwnerActor(actorID, a.Config.OwnerIDsFor(e.Channel)) {
		return true
	}
	if a.Stores.Self == nil || strings.TrimSpace(e.ThreadID) == "" {
		return false
	}
	rel, err := a.Stores.Self.GetRelationship(ctx, e.ThreadID, actorID)
	if err != nil {
		return false
	}
	return rel.Familiarity >= 0.6 || rel.Trust >= 0.6 || rel.InteractionCount >= 5
}

func (a *App) detectHighDensitySpam(trigger event.Event, recent []scene.RecentEvent) bool {
	if trigger.Private() || len(recent) == 0 {
		return false
	}
	ref := trigger.OccurredAt
	if ref.IsZero() {
		ref = trigger.ReceivedAt
	}
	const floodWindow = 15 * time.Second
	peerInWindow := 0
	spamInWindow := 0
	for i := len(recent) - 1; i >= 0; i-- {
		rec := recent[i]
		if rec.Kind != "" && rec.Kind != event.KindMessage {
			continue
		}
		if a.isSelfActor(trigger.Channel, rec.ActorID) {
			continue
		}
		if !ref.IsZero() && !rec.At.IsZero() && ref.Sub(rec.At) > floodWindow {
			break
		}
		peerInWindow++
		if isSpamBurstText(rec.Text) {
			spamInWindow++
		}
	}
	return peerInWindow >= 6 || spamInWindow >= 3
}

func isSpamBurstText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	runes := silenceCleanRunes(trimmed)
	if len(runes) == 0 {
		return true
	}
	allDigits := true
	unique := make(map[rune]struct{}, len(runes))
	for _, r := range runes {
		if !unicode.IsDigit(r) {
			allDigits = false
		}
		unique[r] = struct{}{}
	}
	return (allDigits && len(runes) >= 3) || (len(runes) >= 4 && len(unique) <= 2)
}

func detectColdRoom(trigger event.Event, recent []scene.RecentEvent) bool {
	if trigger.Private() || len(recent) == 0 {
		return false
	}
	ref := trigger.OccurredAt
	if ref.IsZero() {
		ref = trigger.ReceivedAt
	}
	if ref.IsZero() {
		return false
	}
	for i := len(recent) - 1; i >= 0; i-- {
		rec := recent[i]
		if rec.ID == trigger.ID || (trigger.Seq > 0 && rec.Seq >= trigger.Seq) {
			continue
		}
		if !rec.At.IsZero() {
			return ref.Sub(rec.At) >= 2*time.Minute
		}
	}
	return false
}

func inferSilenceSceneKind(e event.Event, snap gatesilence.Snapshot) coresilence.SceneKind {
	if e.Private() {
		return coresilence.ScenePrivateCompanion
	}
	if snap.HighDensitySpam {
		return coresilence.SceneSpamFlood
	}
	if snap.Familiar && isVentingOrEmotionalText(e.Text) {
		return coresilence.SceneFamiliarVent
	}
	if isBanterText(e.Text) {
		return coresilence.SceneBanter
	}
	if snap.ColdRoom {
		return coresilence.SceneColdWarmup
	}
	return coresilence.SceneDefault
}

func isVentingOrEmotionalText(text string) bool {
	for _, marker := range []string{"好累", "累死", "难过", "委屈", "崩溃", "睡不着", "焦虑", "心累", "头疼", "压力好大", "撑不住", "想哭", "破防", "叹气", "烦死"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func isBanterText(text string) bool {
	for _, marker := range []string{"接梗", "玩梗", "哈哈", "笑死", "好活", "整活", "草", "离谱", "绷不住", "爆笑"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func (a *App) loadSilenceFollowups(ctx context.Context, trigger event.Event, sc scene.Scene) []event.Event {
	if a.Stores.Events != nil {
		q := event.Query{ThreadIDs: []string{trigger.ThreadID}, Limit: 24}
		if trigger.Seq > 0 {
			q.AfterSeq = trigger.Seq
		}
		if listed, err := a.Stores.Events.List(ctx, q); err == nil && len(listed) > 0 {
			return listed
		}
	}
	out := make([]event.Event, 0, len(sc.Recent))
	for _, rec := range sc.Recent {
		out = append(out, event.Event{
			ID:          rec.ID,
			Seq:         rec.Seq,
			Channel:     rec.Channel,
			ThreadID:    rec.ThreadID,
			ActorID:     rec.ActorID,
			ActorName:   rec.ActorName,
			AddresseeID: rec.AddresseeID,
			Kind:        rec.Kind,
			Text:        rec.Text,
			Scope:       rec.Scope,
			OccurredAt:  rec.At,
		})
	}
	return out
}

// isPeerResolvedByFollowups 基于触发事件与同线程后续其他成员的明确回复关系或紧随实质性回答判断他人是否已答，
// 自动排除刷屏、纯感叹、无关插话及提问者/自身的后续发言。
func isPeerResolvedByFollowups(trigger event.Event, selfID string, followups []event.Event) bool {
	if trigger.Private() || len(followups) == 0 {
		return false
	}
	triggerText := strings.TrimSpace(trigger.Text)
	if triggerText == "" {
		return false
	}
	isQuestion := strings.ContainsAny(triggerText, "?？吗呢么")
	triggerGrams := silenceBigrams(triggerText)

	seenAfter := 0
	for _, ev := range followups {
		if ev.ID != "" && ev.ID == trigger.ID {
			continue
		}
		if trigger.Seq > 0 && ev.Seq > 0 && ev.Seq <= trigger.Seq {
			continue
		}
		if trigger.Seq == 0 && !trigger.OccurredAt.IsZero() && !ev.OccurredAt.IsZero() && ev.OccurredAt.Before(trigger.OccurredAt) {
			continue
		}
		if ev.Kind != "" && ev.Kind != event.KindMessage {
			continue
		}
		if ev.ActorID == "" || ev.ActorID == selfID || ev.ActorID == trigger.ActorID {
			continue
		}
		// 明确回复了另一条消息的发言，绝不当作回答当前 trigger。
		if ev.ReplyTo != "" && ev.ReplyTo != trigger.ID {
			continue
		}
		seenAfter++
		if !isSubstantivePeerAnswer(ev.Text) {
			continue
		}
		// 1. 明确回复关系：ReplyTo 命中或定向回复原提问者
		if trigger.ID != "" && ev.ReplyTo != "" && ev.ReplyTo == trigger.ID {
			return true
		}
		if trigger.ActorID != "" && ev.AddresseeID == trigger.ActorID {
			return true
		}
		if trigger.ActorName != "" && strings.Contains(ev.Text, trigger.ActorName) {
			return true
		}
		// 2. 紧随提问后的同主题实质性回答（有界步数与时间窗内，至少命中 2 个非停用共享二元词以排除无关插话）
		if isQuestion && seenAfter <= peerResolvedMaxFollowups {
			if !trigger.OccurredAt.IsZero() && !ev.OccurredAt.IsZero() && ev.OccurredAt.Sub(trigger.OccurredAt) > peerResolvedWindow {
				continue
			}
			if sharedBigramCount(triggerGrams, silenceBigrams(ev.Text)) >= 2 {
				return true
			}
		}
	}
	return false
}

// isSubstantivePeerAnswer 过滤刷屏梗、纯感叹附和、单字符重复与纯反问句，仅保留实质性回答。
func isSubstantivePeerAnswer(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || coresilence.Empty(trimmed) {
		return false
	}
	if strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") {
		return false
	}
	cleanRunes := silenceCleanRunes(trimmed)
	if len(cleanRunes) < 3 {
		return false
	}
	// 过滤纯数字/纯同字刷屏（如 666666、233333、哈哈哈哈）
	allDigits := true
	unique := make(map[rune]struct{}, len(cleanRunes))
	for _, r := range cleanRunes {
		if !unicode.IsDigit(r) {
			allDigits = false
		}
		unique[r] = struct{}{}
	}
	if allDigits || len(unique) <= 1 {
		return false
	}
	switch string(cleanRunes) {
	case "好家伙", "牛蛙", "绝了", "笑死", "离谱", "加油", "收到", "明白", "知道啦", "确实啊":
		return false
	}
	return true
}

func silenceCleanRunes(s string) []rune {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			out = append(out, unicode.ToLower(r))
		}
	}
	return out
}

func silenceBigrams(s string) map[[2]rune]struct{} {
	rs := silenceCleanRunes(s)
	if len(rs) < 2 {
		return nil
	}
	stop := map[[2]rune]struct{}{
		{'今', '晚'}: {}, {'今', '天'}: {}, {'明', '天'}: {}, {'昨', '天'}: {},
		{'刚', '才'}: {}, {'现', '在'}: {}, {'时', '候'}: {}, {'一', '下'}: {},
		{'大', '家'}: {}, {'估', '计'}: {}, {'可', '能'}: {}, {'应', '该'}: {},
		{'真', '的'}: {}, {'感', '觉'}: {}, {'已', '经'}: {}, {'不', '是'}: {},
		{'没', '有'}: {}, {'什', '么'}: {}, {'怎', '么'}: {}, {'是', '不'}: {},
		{'有', '没'}: {}, {'可', '以'}: {}, {'知', '道'}: {}, {'这', '个'}: {},
		{'那', '个'}: {}, {'我', '们'}: {}, {'你', '们'}: {}, {'他', '们'}: {},
	}
	out := make(map[[2]rune]struct{}, len(rs)-1)
	for i := 1; i < len(rs); i++ {
		bg := [2]rune{rs[i-1], rs[i]}
		if _, skip := stop[bg]; skip {
			continue
		}
		out[bg] = struct{}{}
	}
	return out
}

func sharedBigramCount(a, b map[[2]rune]struct{}) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	hits := 0
	for bg := range a {
		if _, ok := b[bg]; ok {
			hits++
		}
	}
	return hits
}

// 仅在启动阶段共享一次有界查询，避免向场景注入历史事件或重复投递。
func (a *App) warmAcknowledged(ctx context.Context) error {
	reader, ok := a.Stores.Actions.(interface {
		RecentAcknowledged(context.Context, time.Time, time.Time, int) ([]action.Action, error)
	})
	if !ok {
		return nil
	}
	timeout := a.warmAckTimeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	now := a.Now().UTC()
	actions, err := reader.RecentAcknowledged(ctx, now.Add(-10*time.Minute), now, 512)
	if err != nil {
		a.startupActions = nil
		return err
	}
	if a.Room != nil {
		a.Room.WarmActions(actions)
	}
	if a.Config.SilenceGate.Enabled {
		a.startupActions = actions
	}
	return nil
}
