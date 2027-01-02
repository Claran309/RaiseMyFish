// Package app 负责进程级依赖装配与运行生命周期；命令入口不承载业务逻辑。
package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/postgres"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/social"
	"RaiseMyFish/internal/core/viewer"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/growth"
	"RaiseMyFish/internal/runtime/jobs"
	"RaiseMyFish/internal/runtime/room"
	"RaiseMyFish/internal/runtime/selfperception"
	"RaiseMyFish/internal/runtime/shadowcog"
	gatesilence "RaiseMyFish/internal/runtime/silence"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/runtime/worker"
	webv2 "RaiseMyFish/internal/web"
)

// Stores 是 app 组装所需的持久化端口集合。
type Stores struct {
	PluginStore pluginStore
	Retention   interface {
		CleanupBatch(context.Context, time.Time, time.Time, time.Time, int) (int, error)
	}
	Artifacts         corecontext.ArtifactStore
	Compactions       corecontext.CompactionStore
	Events            event.Log
	Scenes            scene.Store
	Self              self.Repository
	Memory            memory.Repository
	Actions           action.Ledger
	Attention         attention.Store
	Contexts          corecontext.Store
	Injections        corecontext.InjectionStore
	Operator          operator.Store
	Audit             obs.AuditStore
	Usage             obs.UsageStore
	Social            social.Store
	Viewer            viewer.Store
	Perception        perception.Store
	Jobs              jobs.Store
	ChannelModes      channel.ModeStore
	Continuity        channel.ContinuityStore
	Experiences       cognition.ExperienceRetriever
	GrowthPrompt      corecontext.GrowthPromptSource
	Growth            cognition.GrowthStore
	GrowthTriggerFeed cognition.GrowthTriggerFeed
	GrowthMaintenance cognition.GrowthMaintenanceRunner
}

// App 是模块化单体的运行装配。
type App struct {
	plugins                *pluginBridge
	startupActions         []action.Action
	warmAckTimeout         time.Duration
	micro                  microQueue
	Stores                 Stores
	Persona                persona.Pack
	State                  *self.StateService
	Presence               *self.PresenceService
	Room                   *room.Manager
	Workers                *worker.Pool
	Dispatcher             *action.Dispatcher
	Sender                 action.Sender
	Reasoner               reasoner.Reasoner
	StrongReasoner         reasoner.Reasoner
	Operator               *operator.Service
	Tools                  *operator.ToolGateway
	FactGuard              *operator.FactGuard
	Jobs                   *jobs.Runner
	ToolLoop               *toolruntime.Loop
	FastToolLoop           *toolruntime.Loop
	StrongToolLoop         *toolruntime.Loop
	WatchSource            perception.Source
	watch                  *watchRuntime
	Embedder               memory.Embedder
	LLMEnabled             bool
	Channels               []channel.Channel
	Metrics                *obs.Metrics
	Usage                  *obs.UsageRecorder
	Config                 configv2.Config
	Web                    *webv2.Server
	Ready                  func(context.Context) error
	StartupGap             *self.Gap
	Now                    func() time.Time
	WarmOptions            room.WarmOptions
	WarmTimeout            time.Duration
	ReadyEvery             time.Duration
	ChannelRetryMin        time.Duration
	ChannelRetryMax        time.Duration
	ChannelHealthEvery     time.Duration
	SilenceSubmit          func(context.Context, event.Delivery, gatesilence.Result) error
	silenceSubmitDefault   bool
	SelfPerception         *selfperception.Service
	selfPoller             *selfperception.SelfPoller
	selfPerceptionTick     time.Duration
	Growth                 *growth.Service
	growthWake             chan struct{}
	growthTick             time.Duration
	growthLLMDegraded      bool
	growthDegradeReason    string
	silenceMu              sync.RWMutex
	silenceEnqueueCh       chan silenceEnqueueItem
	silenceAudit           silenceAuditReader
	silenceLiveStartAt     time.Time
	silenceEnqueueOverride func(context.Context, string, event.Event) error
	silenceQueueCap        int
	silenceRetryBase       time.Duration
	closeOnce              sync.Once
	closeErr               error
	closers                []func() error
	jobMu                  sync.Mutex
	queuedJobs             map[string]time.Time
	lastJobKey             map[string]string
	background             sync.WaitGroup
	channelRuntime         *channelRuntime
	channelModes           *channelModeController
	instanceID             string
	qqHelpMu               sync.Mutex
	qqHelpThreads          map[string]qqHelpCooldown
	channelMu              sync.Mutex
	channelCtrlMu          sync.Mutex
	channelParentCtx       context.Context
	channelSupers          map[event.Channel]*channelSupervisor
	channelStopping        map[event.Channel]chan struct{}
	channelGens            map[event.Channel]uint64
	channelSupSeq          map[event.Channel]int64
	watchCtrlMu            sync.Mutex
	watchParentCtx         context.Context
	watchCancel            context.CancelFunc
	watchDone              chan struct{}
	watchGen               uint64
	shutdownMu             sync.Mutex
	shutdownCancel         context.CancelFunc
	shutdownRequested      atomic.Bool
	warmDone               chan struct{}
	warmOnce               sync.Once
	startedDone            chan struct{}
	startedOnce            sync.Once
}

// DryRunStats 返回模拟发送的统计快照。实际投递仍经 App 装配的发送器。
func (a *App) DryRunStats() (dryrun.Stats, bool) {
	sender := a.Sender
	if guard, ok := sender.(*dmSendGuard); ok {
		sender = guard.base
	}
	simulated, ok := sender.(*dryrun.Sender)
	if !ok {
		return dryrun.Stats{}, false
	}
	return simulated.Stats(), true
}

func (a *App) isSelfAccount(id string) bool {
	id = strings.TrimSpace(id)
	c := a.Config.Channels
	for _, v := range []string{a.Config.Identity.SelfID, c.QQ.SelfID, c.DM.SelfID, c.Live.SelfID, c.Comment.SelfID} {
		if id != "" && id == strings.TrimSpace(v) {
			return true
		}
	}
	return false
}

func (a *App) skipSpeaker(ch event.Channel, id string) bool {
	return !ch.Valid() || ch == event.ChannelSystem || strings.HasPrefix(strings.TrimSpace(id), "system:") || a.isSelfAccount(id)
}

// 影子消费者在解析账号前调用 Covered，补偿与历史回放同样跳过自身。
type speakerShadow struct {
	shadowcog.Store
	app *App
}

func (s speakerShadow) Covered(ctx context.Context, e event.Event) (bool, error) {
	id := e.ActorID
	if e.Private() && (e.Kind == event.KindActionSent || e.Kind == event.KindReceipt) {
		id = e.AddresseeID
	}
	if s.app.skipSpeaker(e.Channel, id) {
		return true, nil
	}
	return s.Store.Covered(ctx, e)
}

// ensureSpeaker 对已建档的高频入站只读查询，避免逐条占用影子写事务锁。
func (a *App) ensureSpeaker(ctx context.Context, account person.Account) error {
	if a.skipSpeaker(account.Channel, account.ExternalUserID) {
		return nil
	}
	ids, ok := a.Stores.Experiences.(person.Store)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if reader, ok := ids.(cognition.IdentityReader); ok {
		if _, found, err := reader.LookupIdentity(ctx, account); err != nil || found {
			return err
		}
	}
	_, err := ids.ResolveOrCreate(ctx, account)
	return err
}

// LookupQQReply 只向当前会话返回同一可见范围内的原消息。
func (a *App) LookupQQReply(ctx context.Context, e event.Event) (event.Event, error) {
	if a.Stores.Events == nil || e.Channel != event.ChannelQQ || e.ReplyTo == "" {
		return event.Event{}, event.ErrNotFound
	}
	orig, err := a.Stores.Events.Get(ctx, e.ReplyTo)
	if err != nil {
		return event.Event{}, err
	}
	if orig.ID != e.ReplyTo || orig.Channel != e.Channel || orig.ThreadID != e.ThreadID || orig.Scope != e.Scope || orig.Kind != event.KindMessage ||
		(orig.Scope != event.ScopeRoom && (orig.Scope != event.ScopeUserPrivate || orig.ActorID != e.ActorID)) {
		return event.Event{}, event.ErrNotFound
	}
	return orig, nil
}

// Ingest 把事件写入事件日志并交给线程场景 actor。
// 对私信/评论入站，严格按「事件落库 → 登记回复处理账本 → 投递场景与注意力」顺序执行，
// 确保账本写入阻塞或失败时，事件不会提前暴露给注意力/生成/发送，进程恢复重采后可无缝接续。
func (a *App) Ingest(ctx context.Context, e event.Event) (event.AppendResult, error) {
	if e.Channel == event.ChannelQQ && !a.Config.Channels.QQ.AllowsTestThread(e.ThreadID) {
		return event.AppendResult{}, nil
	}
	if handled, res, err := a.preparePluginEvent(ctx, &e); handled {
		return res, err
	}
	if e.Kind == event.KindMessage {
		if a.isSelfAccount(e.ActorID) || e.Channel == event.ChannelQQ && strings.HasPrefix(strings.TrimSpace(e.ActorID), "system:") {
			return event.AppendResult{}, nil
		}
		if result, handled, err := a.handleBinding(ctx, e); handled || err != nil {
			return result, err
		}

		if e.Channel == event.ChannelQQ && isQQHelp(e, a.channelSelfID(e.Channel)) {
			return a.handleCommand(ctx, e, "qqhelp:", a.qqHelpText(e))
		}
		if (e.Channel == event.ChannelQQ || e.Channel == event.ChannelDM && e.Private()) && addressedCommand(e, a.channelSelfID(e.Channel), "/ping") {
			loc, err := selfperception.LoadLocation(a.Config.SelfPerception.TimeZone)
			if err != nil {
				return event.AppendResult{}, err
			}
			return a.handleCommand(ctx, e, "ping:", "在线 · "+a.Now().In(loc).Format("2006-01-02 15:04:05"))
		}
		// QQ 已由绑定入口解析，其余平台在首次生成上下文前建立稳定账号映射。
		if e.ActorID != "" && (e.Channel == event.ChannelLive || e.Channel == event.ChannelDM || e.Channel == event.ChannelComment) {
			if err := a.ensureSpeaker(ctx, person.Account{Channel: e.Channel, ExternalUserID: e.ActorID}); err != nil {
				return event.AppendResult{}, fmt.Errorf("解析入站账号：%w", err)
			}
		}
	}
	if err := a.recordNicknameDenial(ctx, e); err != nil {
		return event.AppendResult{}, fmt.Errorf("记录同名排除：%w", err)
	}
	prepared, pendingRec := a.prepareInboundContinuity(ctx, e)
	if pendingRec != nil && a.Stores.Continuity != nil && a.Stores.Events != nil {
		prepared.Tags = append(slices.Clone(prepared.Tags), inboundLedgerRequiredTag)
		res, err := a.Stores.Events.Append(ctx, prepared)
		if err != nil {
			return event.AppendResult{}, err
		}
		pendingRec.EventID = res.Event.ID
		record, ledgerInserted, cerr := a.Stores.Continuity.UpsertInboundReply(ctx, *pendingRec)
		if cerr != nil {
			return res, fmt.Errorf("登记入站回复处理账本失败：%w", cerr)
		}
		// 若上一轮在记账后、投递场景前中断，同一采集批次重拉可再次交接。
		// 场景 actor 用持久化 seq 去重。
		if res.Inserted || ledgerInserted || record.Status == channel.InboundPendingReply {
			if err := a.Room.DispatchPersisted(ctx, res.Event); err != nil {
				return res, err
			}
		} else if a.Metrics != nil {
			a.Metrics.IncDeduped()
		}
		a.queueMicro(res)
		a.enqueueSilenceShadow(res)
		a.recordSelfPerceptionInteraction(ctx, res)
		return res, nil
	}
	res, err := a.Room.Ingest(ctx, prepared)
	if err == nil {
		a.queueMicro(res)
		a.enqueueSilenceShadow(res)
		a.recordSelfPerceptionInteraction(ctx, res)
	}
	return res, err
}

// Tick 执行一次注意力评估并等待本轮生成完成；生产循环可只调用 Evaluate。
func (a *App) Tick(ctx context.Context) (room.TickResult, error) {
	if a.Operator != nil && !a.Operator.AllowReply() {
		return room.TickResult{}, nil
	}
	result, err := a.Room.Evaluate(ctx, a.Now().UTC())
	if err != nil {
		return result, err
	}
	if err := a.Workers.Wait(ctx); err != nil {
		return result, err
	}
	return result, nil
}

// Evaluate 只产生机会，不等待 worker。
func (a *App) Evaluate(ctx context.Context) (room.TickResult, error) {
	if a.Operator != nil && !a.Operator.AllowReply() {
		return room.TickResult{}, nil
	}
	return a.Room.Evaluate(ctx, a.Now().UTC())
}

// WaitIdle 等待所有已提交生成完成。
func (a *App) WaitIdle(ctx context.Context) error {
	return a.Workers.Wait(ctx)
}

// StartPresence 关闭崩溃遗留区间并开启在线区间。
func (a *App) StartPresence(ctx context.Context) (self.Gap, error) {
	gap, err := a.Presence.Start(ctx)
	if err != nil {
		return gap, err
	}
	a.StartupGap = &gap
	return gap, nil
}

// Heartbeat 刷新在场。
func (a *App) Heartbeat(ctx context.Context) error {
	return a.Presence.Heartbeat(ctx)
}

// Status 返回控制面状态。
func (a *App) Status(ctx context.Context) (operator.Status, error) {
	return a.Operator.Status(ctx)
}

// Explain 返回可解释上下文。
func (a *App) Explain(ctx context.Context, snapshotID, actionID string) (operator.Explanation, error) {
	return a.Operator.Explain(ctx, snapshotID, actionID)
}

// Run 启动注意力 tick 与错误监控；调用方负责取消 ctx。
func (a *App) Run(ctx context.Context, tick time.Duration) error {
	if tick <= 0 {
		tick = time.Second
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	a.shutdownMu.Lock()
	a.shutdownCancel = cancelRun
	a.shutdownMu.Unlock()
	defer func() {
		a.shutdownMu.Lock()
		a.shutdownCancel = nil
		a.shutdownMu.Unlock()
		cancelRun()
		a.background.Wait()
	}()
	repairCtx, cancelRepair := context.WithTimeout(runCtx, inboundRepairTimeout)
	warmOptions := a.WarmOptions
	// OneBot 等平台时间精度为秒，保留启动当秒的实时消息。
	if start := a.Now().UTC().Truncate(time.Second); start.After(warmOptions.AutoReplySince) {
		warmOptions.AutoReplySince = start
	}
	if a.Room != nil && a.Stores.Events != nil {
		seq, err := a.Stores.Events.LastSeq(repairCtx)
		if err != nil {
			cancelRepair()
			if runCtx.Err() != nil {
				return nil
			}
			return fmt.Errorf("读取启动回放上界：%w", err)
		}
		warmOptions.ThroughSeq = &seq
	}
	err := a.repairUntrackedInbound(repairCtx)
	cancelRepair()
	if err != nil {
		if runCtx.Err() != nil {
			return nil
		}
		return fmt.Errorf("补录漏记入站回复账本：%w", err)
	}
	if a.Presence != nil {
		gap, err := a.StartPresence(runCtx)
		if err != nil {
			return fmt.Errorf("启动在场账本失败：%w", err)
		}
		if gap.Duration >= time.Minute && !gap.Known && a.Operator != nil {
			_, _ = a.Operator.RecordGapQuery(runCtx, gap)
		}
		_ = a.RefreshNarrative(runCtx)
	}
	if a.Stores.Attention != nil {
		recovered, err := a.Stores.Attention.RecoverPending(runCtx, time.Time{}, 500)
		if err != nil {
			return fmt.Errorf("恢复中断的回复机会：%w", err)
		}
		if recovered > 0 && a.Metrics != nil {
			for i := 0; i < recovered; i++ {
				a.Metrics.IncRetry()
			}
		}
	}
	if a.Dispatcher != nil {
		if err := a.restoreActions(runCtx); err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			return err
		}
		a.sweepStaleDMApprovals(runCtx)
	}
	if err := a.warmAcknowledged(runCtx); err != nil {
		if runCtx.Err() != nil {
			return nil
		}
		a.startupActions = nil
		if a.Stores.Audit != nil {
			reason := "query_error"
			if errors.Is(err, context.DeadlineExceeded) {
				reason = "timeout"
			}
			now := a.Now().UTC()
			auditCtx, auditCancel := context.WithTimeout(runCtx, time.Second)
			_ = a.Stores.Audit.AppendAudit(auditCtx, obs.AuditEntry{
				ID:       fmt.Sprintf("startup-warm-degraded-%d", now.UnixNano()),
				Actor:    "system",
				Action:   "startup.warm_actions_degraded",
				Subject:  "action_ledger",
				Decision: "degraded",
				Detail:   reason,
				At:       now,
			})
			auditCancel()
		}
	}
	// 在后台任务、Web 控制面和通道监督器启动前完成回放，避免新入站与预热争用场景。
	if a.Room != nil {
		warmCtx := runCtx
		cancel := func() {}
		if a.WarmTimeout > 0 {
			warmCtx, cancel = context.WithTimeout(runCtx, a.WarmTimeout)
		}
		start := a.Now()
		_, err := a.Room.WarmRecent(warmCtx, warmOptions)
		cancel()
		if runCtx.Err() != nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("恢复活跃场景失败：%w", err)
		}
		a.warmOnce.Do(func() {
			if a.warmDone != nil {
				close(a.warmDone)
			}
		})
		if a.Metrics != nil {
			a.Metrics.Observe("room_warm", a.Now().Sub(start))
		}
	}
	if err := a.startShadow(runCtx); err != nil {
		return err
	}
	a.startupActions = nil
	a.startReminders(runCtx)
	jobErr := make(chan error, 1)
	if a.Jobs != nil {
		a.background.Add(1)
		go func() {
			defer a.background.Done()
			if err := a.runJobs(runCtx); err != nil {
				select {
				case jobErr <- err:
				default:
				}
			}
		}()
	}
	webErr := make(chan error, 1)
	if a.Web != nil {
		a.background.Add(1)
		go func() {
			defer a.background.Done()
			webErr <- a.Web.Run(runCtx)
		}()
	}
	heartbeatEvery := 15 * time.Second
	if a.Config.Runtime.HeartbeatSeconds > 0 {
		heartbeatEvery = time.Duration(a.Config.Runtime.HeartbeatSeconds) * time.Second
	}
	heartbeat := time.NewTicker(heartbeatEvery)
	defer heartbeat.Stop()
	readyEvery := a.ReadyEvery
	if readyEvery <= 0 {
		readyEvery = 30 * time.Second
	}
	ready := time.NewTicker(readyEvery)
	defer ready.Stop()
	narrativeEvery := 10 * time.Minute
	narrative := time.NewTicker(narrativeEvery)
	defer narrative.Stop()
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	_ = a.runtime()
	a.channelCtrlMu.Lock()
	a.channelParentCtx = runCtx
	a.channelCtrlMu.Unlock()
	for _, ch := range a.Channels {
		if ch == nil {
			continue
		}
		if a.ChannelMode(ch.Name()) == channel.ModeOff {
			a.runtime().markStopped(ch.Name(), a.Now().UTC())
			continue
		}
		var rev int64
		if a.channelModes != nil {
			if st, ok := a.channelModes.get(ch.Name()); ok {
				rev = st.Revision
			}
		}
		a.startChannelSupervisor(ch, rev)
	}
	a.startWatchLoop(runCtx)
	if a.plugins != nil {
		a.plugins.setRunContext(runCtx)
	}
	a.startedOnce.Do(func() {
		if a.startedDone != nil {
			close(a.startedDone)
		}
	})
	for {
		select {
		case <-runCtx.Done():
			return nil
		case err := <-a.Room.Errors():
			return fmt.Errorf("场景 actor 失败：%w", err)
		case err := <-webErr:
			if err != nil {
				return fmt.Errorf("web 服务失败：%w", err)
			}
		case err := <-jobErr:
			if runCtx.Err() != nil && errors.Is(err, runCtx.Err()) {
				return nil
			}
			if err != nil {
				return err
			}
		case <-heartbeat.C:
			if a.Presence != nil {
				if err := retryRuntime(runCtx, func(runCtx context.Context) error { return a.Presence.Heartbeat(runCtx) }); err != nil {
					if runCtx.Err() != nil {
						return nil
					}
					return fmt.Errorf("在场心跳失败：%w", err)
				}
			}
		case <-ready.C:
			if a.Ready != nil {
				err := retryRuntime(runCtx, func(runCtx context.Context) error {
					check, cancel := context.WithTimeout(runCtx, 3*time.Second)
					defer cancel()
					return a.Ready(check)
				})
				if err != nil {
					if runCtx.Err() != nil {
						return nil
					}
					return fmt.Errorf("数据库/依赖健康检查失败：%w", err)
				}
			}
		case <-narrative.C:
			_ = a.RefreshNarrative(runCtx)
		case <-ticker.C:
			if _, err := a.Evaluate(runCtx); err != nil {
				// Tick 与退出信号可能同时就绪，运行上下文自身取消与 Done 分支一致。
				if runCtx.Err() != nil && errors.Is(err, runCtx.Err()) {
					return nil
				}
				return fmt.Errorf("注意力评估失败：%w", err)
			}
		}
	}
}

// WarmDone 在启动场景恢复完成后关闭；用于运维/测试确认 attention 已可安全开始。
func (a *App) WarmDone() <-chan struct{} { return a.warmDone }

// Started 在在场、任务循环与通道监督器完成启动后关闭。
func (a *App) Started() <-chan struct{} { return a.startedDone }

// Close 释放 worker、actor 与在场。
func (a *App) Close(ctx context.Context) error {
	a.closeOnce.Do(func() {
		if a.Presence != nil {
			a.closeErr = errors.Join(a.closeErr, a.Presence.Stop(ctx, "shutdown", "正常关闭"))
		}
		if a.Workers != nil {
			waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = a.Workers.Wait(waitCtx)
			cancel()
			a.Workers.Close()
		}
		if a.Room != nil {
			a.Room.Close()
		}
		for _, ch := range a.Channels {
			if ch != nil {
				a.closeErr = errors.Join(a.closeErr, ch.Close())
			}
		}
		for i := len(a.closers) - 1; i >= 0; i-- {
			if a.closers[i] != nil {
				a.closeErr = errors.Join(a.closeErr, a.closers[i]())
			}
		}
	})
	return a.closeErr
}

func (a *App) startShadow(ctx context.Context) error {
	var consumer *shadowcog.Consumer
	if a.Config.ShadowMemory.Enabled {
		events, ok := a.Stores.Events.(*postgres.EventStore)
		if !ok {
			return errors.New("影子消费需要 PostgreSQL 事件仓储")
		}
		consumer = shadowcog.New(speakerShadow{events.Shadow(), a}, a.Config.ShadowMemory, a.Metrics, nil).WithBudget(a.Config.Context.MaxPromptTokens)
	}
	// 即使关闭也要防止通用执行器误领上次遗留的影子任务。
	if store, ok := a.Stores.Jobs.(*postgres.JobStore); ok && a.Jobs != nil {
		a.Stores.Jobs = store.Regular()
		if err := a.initJobs(); err != nil {
			return err
		}
	}
	if a.Web != nil {
		a.Web.MountShadow(consumer)
	}
	if err := a.startConsolidation(ctx); err != nil {
		return err
	}
	if err := a.startSilenceGate(ctx); err != nil {
		return err
	}
	if err := a.startSelfPerception(ctx); err != nil {
		return err
	}
	if err := a.startGrowth(ctx); err != nil {
		return err
	}
	if a.microEnabled() {
		a.background.Add(1)
		go func() { defer a.background.Done(); a.runMicro(ctx, time.Second) }()
	}
	if consumer != nil {
		a.background.Add(1)
		go func() { defer a.background.Done(); consumer.Run(ctx) }()
	}
	return nil
}
