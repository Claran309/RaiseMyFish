package app

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/adapters/bilibili"
	perceptionadapter "RaiseMyFish/internal/adapters/perception"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/account"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/selfperception"
	"RaiseMyFish/internal/runtime/worker"
)

const (
	defaultSelfPerceptionTick      = 30 * time.Second
	defaultSelfPerceptionRetryBase = 200 * time.Millisecond
	maxSelfPerceptionRetryBackoff  = 5 * time.Second
)

func buildSelfPerceptionService(cfg configv2.Config, stores Stores, now func() time.Time) (*selfperception.Service, error) {
	if !cfg.SelfPerception.Enabled {
		return nil, nil
	}
	snapshots, _ := stores.Experiences.(self.StateSnapshotStore)
	queue, _ := stores.Experiences.(event.SelfQueue)
	expSvc, _ := stores.Experiences.(cognition.ExperienceService)
	if snapshots == nil || queue == nil {
		return nil, nil
	}
	opts := selfperception.Options{
		OwnerID:             person.OwnerID,
		TimeZone:            cfg.SelfPerception.TimeZone,
		HeartbeatInterval:   time.Duration(cfg.SelfPerception.HeartbeatSeconds) * time.Second,
		RestartMinDowntime:  time.Duration(cfg.SelfPerception.RestartMinDowntimeSeconds) * time.Second,
		ChannelDebounce:     time.Duration(cfg.SelfPerception.ChannelDebounceSeconds) * time.Second,
		ChannelSustainedMin: time.Duration(cfg.SelfPerception.ChannelSustainedSeconds) * time.Second,
		RoutingWindow:       time.Duration(cfg.SelfPerception.RoutingWindowSeconds) * time.Second,
		RoutingSustainedMin: time.Duration(cfg.SelfPerception.RoutingSustainedSeconds) * time.Second,
		Now:                 now,
	}
	return selfperception.NewService(selfperception.Deps{
		Events:      stores.Events,
		Queue:       queue,
		Snapshots:   snapshots,
		Experiences: expSvc,
		Options:     opts,
	})
}

func (a *App) buildCapabilityManifest() selfperception.CapabilityManifest {
	toolSeen := make(map[string]struct{})
	var tools []string
	collectLoop := func(loop interface {
		ToolDefinitions() []reasoner.ToolDefinition
	}) {
		if loop == nil {
			return
		}
		for _, def := range loop.ToolDefinitions() {
			name := strings.TrimSpace(def.Name)
			if name == "" {
				continue
			}
			if _, ok := toolSeen[name]; !ok {
				toolSeen[name] = struct{}{}
				tools = append(tools, name)
			}
		}
	}
	collectLoop(a.ToolLoop)
	collectLoop(a.FastToolLoop)
	collectLoop(a.StrongToolLoop)

	var channels []string
	if a.Config.Channels.Live.Enabled {
		channels = append(channels, string(event.ChannelLive))
	}
	if a.Config.Channels.Comment.Enabled {
		channels = append(channels, string(event.ChannelComment))
	}
	if a.Config.Channels.DM.Enabled {
		channels = append(channels, string(event.ChannelDM))
	}
	if a.Config.Channels.QQ.Enabled {
		channels = append(channels, string(event.ChannelQQ))
	}

	var features []string
	if a.Config.Channels.QQ.Enabled && !qqVisionEnabled(a.Config.LLM.Enabled, a.Config.Channels.QQ) {
		features = append(features, "qq_text_only")
	}
	if a.Config.Channels.Live.Enabled && a.Config.Watch.Enabled {
		features = append(features, "watch")
		if a.Config.Watch.VisionEnabled {
			features = append(features, "watch_vision")
		}
		if a.Config.Watch.AudioEnabled {
			features = append(features, "audio")
		}
	}
	if a.Config.Knowledge.Enabled {
		features = append(features, "knowledge")
	}
	if a.Config.Memory.EmbeddingEnabled {
		features = append(features, "embedding")
	}
	if strings.TrimSpace(a.Config.Tools.WebSearchURL) != "" && strings.TrimSpace(os.Getenv(a.Config.Tools.WebSearchKeyEnv)) != "" {
		features = append(features, "web_search")
	}
	if a.Config.SilenceGate.Enabled {
		features = append(features, "silence_gate")
	}
	if a.Config.EffectiveShadowMemoryEnabled() {
		features = append(features, "shadow_memory")
	}
	if a.Config.Attention.LiveRoomProactive {
		features = append(features, "live_proactive")
	}

	return selfperception.CapabilityManifest{
		Tools:    tools,
		Channels: channels,
		Features: features,
	}.Normalized()
}

// configureAccountPoller 仅生产装配调用，复用已启用通道的身份与凭据来源。
func (a *App) configureAccountPoller() {
	if a.SelfPerception == nil {
		return
	}
	c := a.Config.Channels
	var mid, room, env, file string
	var feed account.LiveFeed
	switch {
	case c.Live.Enabled:
		mid, room, env, file = c.Live.SelfID, c.Live.RoomID, c.Live.CookieEnv, c.Live.CookieFileEnv
		for _, ch := range a.Channels {
			if f, ok := ch.(account.LiveFeed); ok {
				feed = f
				break
			}
		}
	case c.Comment.Enabled:
		mid, env, file = c.Comment.SelfID, c.Comment.CookieEnv, c.Comment.CookieFileEnv
	case c.DM.Enabled:
		mid, env, file = c.DM.SelfID, c.DM.CookieEnv, c.DM.CookieFileEnv
	default:
		return
	}
	a.selfPoller = a.SelfPerception.NewSelfPoller(bilibili.NewSelfSource(mid, room, env, file), mid, room, feed)
}

// startSelfPerception 启动 V4-M3.5 自身与时间感知：
// 1. 启动自省（停机恢复、能力清单 Diff、时间段与运行时上下文预热）；
// 2. 启动独立 SelfExperienceIngestor 后台消费循环（仅消费 system/account/environment 独立游标）；
// 3. 启动周期心跳与时间/断连/降级/静默阶梯检查循环。
func (a *App) startSelfPerception(ctx context.Context) error {
	if !a.Config.SelfPerception.Enabled || a.SelfPerception == nil {
		return nil
	}
	startupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := a.SelfPerception.Startup(startupCtx, a.buildCapabilityManifest())
	cancel()
	if err != nil {
		return err
	}

	if a.LLMEnabled && a.Config.LLM.BaseURL != "" {
		probe := perceptionadapter.NewBalanceProbe(a.Config.LLM.BaseURL, a.Config.LLMKey)
		a.background.Add(1)
		go func() { defer a.background.Done(); a.SelfPerception.RunBalanceProbe(ctx, probe) }()
	}
	if a.selfPoller != nil {
		a.background.Add(1)
		go func() {
			defer a.background.Done()
			a.selfPoller.Run(ctx, func() {
				if a.Metrics != nil {
					a.Metrics.IncFailed()
				}
			})
		}()
	}

	// 1. SelfExperienceIngestor 独立消费循环（遇可恢复错误退避重启，ctx 取消即退出）。
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		backoff := defaultSelfPerceptionRetryBase
		for ctx.Err() == nil {
			started := time.Now()
			runErr := a.SelfPerception.Ingestor.Run(ctx)
			if runErr == nil || ctx.Err() != nil {
				return
			}
			if a.Metrics != nil {
				a.Metrics.IncFailed()
			}
			if time.Since(started) >= maxSelfPerceptionRetryBackoff {
				backoff = defaultSelfPerceptionRetryBase
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(maxSelfPerceptionRetryBackoff, backoff*2)
		}
	}()

	// 2. 周期心跳与时间节律/健康晋升检查。
	hbEvery := time.Duration(a.Config.SelfPerception.HeartbeatSeconds) * time.Second
	if hbEvery <= 0 {
		hbEvery = selfperception.DefaultHeartbeatInterval
	}
	tickEvery := a.selfPerceptionTick
	if tickEvery <= 0 {
		tickEvery = defaultSelfPerceptionTick
	}
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		hbTicker := time.NewTicker(hbEvery)
		defer hbTicker.Stop()
		periodicTicker := time.NewTicker(tickEvery)
		defer periodicTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-hbTicker.C:
				beatCtx, stop := context.WithTimeout(ctx, 3*time.Second)
				_ = a.SelfPerception.Heartbeat.Beat(beatCtx)
				stop()
			case <-periodicTicker.C:
				pCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				_ = a.SelfPerception.TickPeriodic(pCtx)
				stop()
			}
		}
	}()
	return nil
}

func (a *App) recordSelfPerceptionInteraction(ctx context.Context, res event.AppendResult) {
	if a == nil || a.SelfPerception == nil || !res.Inserted || res.Event.Kind != event.KindMessage {
		return
	}
	// 回填与已人工回复的历史仍留在入站账本，但不创建或重置互动计时。
	if res.Event.Channel == event.ChannelDM && event.HasTag(res.Event.Tags, event.TagDMHistoryOnly) {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = a.SelfPerception.RecordInteractionWithActor(opCtx, res.Event.Channel, res.Event.ThreadID, res.Event.ActorID, res.Event.OccurredAt)
}

func (a *App) notifySelfPerceptionChannelDisconnected(ctx context.Context, ch event.Channel, rawDetail string) {
	if a == nil || a.SelfPerception == nil {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = a.SelfPerception.OnChannelDisconnected(opCtx, ch, rawDetail)
}

func (a *App) notifySelfPerceptionChannelReconnected(ctx context.Context, ch event.Channel) {
	if a == nil || a.SelfPerception == nil {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = a.SelfPerception.OnChannelReconnected(opCtx, ch)
}

type routingObservedReasoner struct {
	base     reasoner.Reasoner
	tier     string
	svc      *selfperception.Service
	degraded atomic.Bool
}

type routingObservedToolReasoner struct {
	*routingObservedReasoner
	toolBase reasoner.ToolReasoner
}

func wrapRoutingObservedReasoner(base reasoner.Reasoner, tier string, svc *selfperception.Service) reasoner.Reasoner {
	if base == nil || svc == nil {
		return base
	}
	obs := &routingObservedReasoner{base: base, tier: tier, svc: svc}
	if tr, ok := base.(reasoner.ToolReasoner); ok {
		return &routingObservedToolReasoner{routingObservedReasoner: obs, toolBase: tr}
	}
	return obs
}

func (r *routingObservedReasoner) HasPromptUsageCallback() bool {
	v, ok := r.base.(interface{ HasPromptUsageCallback() bool })
	return ok && v.HasPromptUsageCallback()
}

func (r *routingObservedReasoner) Generate(ctx context.Context, req reasoner.Request) (reasoner.Response, error) {
	resp, err := r.base.Generate(ctx, req)
	r.observe(ctx, err)
	return resp, err
}

func (r *routingObservedToolReasoner) GenerateTools(ctx context.Context, req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	resp, err := r.toolBase.GenerateTools(ctx, req)
	r.observe(ctx, err)
	return resp, err
}

func (r *routingObservedReasoner) observe(ctx context.Context, err error) {
	if r.svc == nil {
		return
	}
	if err != nil {
		if worker.ShouldDegradeStrongToFast(err) {
			r.degraded.Store(true)
			opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_ = r.svc.OnRoutingDegraded(opCtx, r.tier, map[string]any{"error": err.Error()})
			cancel()
		}
		return
	}
	if r.degraded.Swap(false) {
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = r.svc.OnRoutingRecovered(opCtx, r.tier)
		cancel()
	}
}
