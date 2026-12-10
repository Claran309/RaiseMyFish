// Package app 负责进程级依赖装配与运行生命周期；命令入口不承载业务逻辑。
package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/social"
	"RaiseMyFish/internal/core/viewer"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/jobs"
	"RaiseMyFish/internal/runtime/room"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/runtime/worker"
	webv2 "RaiseMyFish/internal/web"
)

// Stores 是 app 组装所需的持久化端口集合。
type Stores struct {
	Events       event.Log
	Scenes       scene.Store
	Self         self.Repository
	Memory       memory.Repository
	Actions      action.Ledger
	Attention    attention.Store
	Contexts     corecontext.Store
	Injections   corecontext.InjectionStore
	Operator     operator.Store
	Audit        obs.AuditStore
	Usage        obs.UsageStore
	Social       social.Store
	Viewer       viewer.Store
	Perception   perception.Store
	Jobs         jobs.Store
	ChannelModes channel.ModeStore
	Continuity   channel.ContinuityStore
}

// App 是模块化单体的运行装配。
type App struct {
	Stores             Stores
	Persona            persona.Pack
	State              *self.StateService
	Presence           *self.PresenceService
	Room               *room.Manager
	Workers            *worker.Pool
	Dispatcher         *action.Dispatcher
	Sender             action.Sender
	Reasoner           reasoner.Reasoner
	Operator           *operator.Service
	Tools              *operator.ToolGateway
	FactGuard          *operator.FactGuard
	Jobs               *jobs.Runner
	ToolLoop           *toolruntime.Loop
	WatchSource        perception.Source
	watch              *watchRuntime
	Embedder           memory.Embedder
	LLMEnabled         bool
	Channels           []channel.Channel
	Metrics            *obs.Metrics
	Usage              *obs.UsageRecorder
	Config             configv2.Config
	Web                *webv2.Server
	Ready              func(context.Context) error
	StartupGap         *self.Gap
	Now                func() time.Time
	WarmOptions        room.WarmOptions
	WarmTimeout        time.Duration
	ReadyEvery         time.Duration
	ChannelRetryMin    time.Duration
	ChannelRetryMax    time.Duration
	ChannelHealthEvery time.Duration
	closeOnce          sync.Once
	closeErr           error
	closers            []func() error
	jobMu              sync.Mutex
	queuedJobs         map[string]struct{}
	lastJobKey         map[string]string
	background         sync.WaitGroup
	channelRuntime     *channelRuntime
	channelModes       *channelModeController
	instanceID         string
	channelMu          sync.Mutex
	channelCtrlMu      sync.Mutex
	channelParentCtx   context.Context
	channelSupers      map[event.Channel]*channelSupervisor
	channelStopping    map[event.Channel]chan struct{}
	channelGens        map[event.Channel]uint64
	channelSupSeq      map[event.Channel]int64
	watchCtrlMu        sync.Mutex
	watchParentCtx     context.Context
	watchCancel        context.CancelFunc
	watchDone          chan struct{}
	watchGen           uint64
	shutdownMu         sync.Mutex
	shutdownCancel     context.CancelFunc
	shutdownRequested  atomic.Bool
	warmDone           chan struct{}
	warmOnce           sync.Once
	startedDone        chan struct{}
	startedOnce        sync.Once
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

// Ingest 把事件写入事件日志并交给线程场景 actor。
// 对私信/评论入站，严格按「事件落库 → 登记回复处理账本 → 投递场景与注意力」顺序执行，
// 确保账本写入阻塞或失败时，事件不会提前暴露给注意力/生成/发送，进程恢复重采后可无缝接续。
func (a *App) Ingest(ctx context.Context, e event.Event) (event.AppendResult, error) {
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
		return res, nil
	}
	return a.Room.Ingest(ctx, prepared)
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
		resumed, err := a.Dispatcher.Resume(runCtx)
		if err != nil {
			return fmt.Errorf("恢复发送账本：%w", err)
		}
		for _, act := range resumed {
			if a.Metrics != nil {
				a.Metrics.IncActionResumed()
			}
			if act.OpportunityID != "" && a.Stores.Attention != nil {
				status := attention.StatusClaimed
				switch act.Status {
				case action.StatusAcked:
					status = attention.StatusCompleted
				case action.StatusDead, action.StatusUnknown:
					status = attention.StatusDead
				case action.StatusRejected:
					status = attention.StatusRejected
				case action.StatusRetryWait:
					status = attention.StatusRetryWait
				}
				_ = a.Stores.Attention.MarkOpportunity(runCtx, act.OpportunityID, status)
			}
			if act.Status == action.StatusAcked {
				if act.Channel == event.ChannelDM || act.Channel == event.ChannelComment {
					a.markInboundRepliedForWorker(runCtx, act.ReplyToEventID, act.ID, a.Now().UTC())
				}
				_ = recordActionEvent(runCtx, a.Room, a.Config.Identity.SelfID,
					a.Config.Identity.SelfName, act, a.Now().UTC())
			} else if act.Status == action.StatusUnknown && (act.Channel == event.ChannelDM || act.Channel == event.ChannelComment) {
				a.markInboundUnknownForWorker(runCtx, act.ReplyToEventID, act.ID, "重启恢复时无法确认平台投递结果。", a.Now().UTC())
			}
		}
		a.sweepStaleDMApprovals(runCtx)
	}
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
	warmErr := make(chan error, 1)
	if a.Room != nil {
		a.background.Add(1)
		go func() {
			defer a.background.Done()
			warmCtx := runCtx
			if a.WarmTimeout > 0 {
				var cancel context.CancelFunc
				warmCtx, cancel = context.WithTimeout(runCtx, a.WarmTimeout)
				defer cancel()
			}
			warmStart := a.Now().UTC()
			if _, err := a.Room.WarmRecent(warmCtx, warmOptions); err != nil {
				warmErr <- err
				return
			}
			a.warmOnce.Do(func() {
				if a.warmDone != nil {
					close(a.warmDone)
				}
			})
			if a.Metrics != nil {
				a.Metrics.Observe("room_warm", a.Now().UTC().Sub(warmStart))
			}
		}()
	}
	a.startWatchLoop(runCtx)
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
		case err := <-warmErr:
			if runCtx.Err() == nil {
				return fmt.Errorf("恢复活跃场景失败：%w", err)
			}
		case err := <-webErr:
			if err != nil {
				return fmt.Errorf("web 服务失败：%w", err)
			}
		case err := <-jobErr:
			if err != nil {
				return err
			}
		case <-heartbeat.C:
			if a.Presence != nil {
				if err := a.Presence.Heartbeat(runCtx); err != nil {
					return fmt.Errorf("在场心跳失败：%w", err)
				}
			}
		case <-ready.C:
			if a.Ready != nil {
				check, cancel := context.WithTimeout(runCtx, 3*time.Second)
				err := a.Ready(check)
				cancel()
				if err != nil {
					return fmt.Errorf("数据库/依赖健康检查失败：%w", err)
				}
			}
		case <-narrative.C:
			_ = a.RefreshNarrative(runCtx)
		case <-ticker.C:
			if _, err := a.Evaluate(runCtx); err != nil {
				return fmt.Errorf("注意力评估失败：%w", err)
			}
		}
	}
}

// RequestShutdown 触发 fishd 优雅停机：先写审计并暂停新回复，稍作延迟以便 HTTP 响应落袋后再取消 Run 上下文。
func (a *App) RequestShutdown(ctx context.Context, actor, reason string) error {
	if a == nil {
		return errors.New("应用实例未初始化")
	}
	if a.shutdownRequested.Swap(true) {
		return nil
	}
	if a.Operator != nil {
		_ = a.Operator.Pause(ctx, actor, "shutdown:"+reason)
	}
	a.appendControlAudit(ctx, actor, "fishd_shutdown", "fishd", "requested", reason)
	a.shutdownMu.Lock()
	cancel := a.shutdownCancel
	a.shutdownMu.Unlock()
	if cancel != nil {
		time.AfterFunc(250*time.Millisecond, cancel)
	}
	return nil
}

// ShutdownRequested 返回是否已触发一键关闭。
func (a *App) ShutdownRequested() bool {
	return a != nil && a.shutdownRequested.Load()
}

// LiveRoomProactive 返回直播主动接话独立开关当前状态（默认关闭）。
func (a *App) LiveRoomProactive() bool {
	if a == nil || a.Room == nil {
		return false
	}
	return a.Room.LiveRoomProactive()
}

// SetLiveRoomProactive 即时切换直播主动接话独立开关并写入审计；不影响点名回复与房间专用私信禁用。
func (a *App) SetLiveRoomProactive(ctx context.Context, enabled bool, actor, reason string) (bool, error) {
	if a == nil || a.Room == nil {
		return false, errors.New("房间管理器未初始化")
	}
	a.Room.SetLiveRoomProactive(enabled)
	decision := "disabled"
	if enabled {
		decision = "enabled"
	}
	a.appendControlAudit(ctx, actor, "live_room_proactive_toggle", "live", decision, reason)
	return a.Room.LiveRoomProactive(), nil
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
