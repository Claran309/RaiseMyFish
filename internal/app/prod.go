package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/adapters/bilibili"
	"RaiseMyFish/internal/adapters/dryrun"
	embeddingadapter "RaiseMyFish/internal/adapters/embedding"
	"RaiseMyFish/internal/adapters/knowledgefile"
	"RaiseMyFish/internal/adapters/llm"
	perceptionadapter "RaiseMyFish/internal/adapters/perception"
	"RaiseMyFish/internal/adapters/postgres"
	adapterqq "RaiseMyFish/internal/adapters/qq"
	collectordm "RaiseMyFish/internal/collector/dm"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	coreembedding "RaiseMyFish/internal/embedding"
	"RaiseMyFish/internal/knowledge"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/room"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/runtime/worker"
	"RaiseMyFish/internal/skills"
	webv2 "RaiseMyFish/internal/web"
	"RaiseMyFish/internal/webtools"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// New 从 v2 配置装配生产运行实例。
func New(ctx context.Context, cfg configv2.Config) (*App, error) {
	if err := checkConsolidation(cfg); err != nil {
		return nil, err
	}
	dsn, err := cfg.DSN()
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(cfg.DB.TimeoutSeconds) * time.Second
	store, err := postgres.Open(ctx, dsn, timeout, postgres.PoolOptions{
		MaxOpen: cfg.DB.MaxOpen, MaxIdle: cfg.DB.MaxIdle,
		MaxLifetime: time.Duration(cfg.DB.ConnMaxLifetimeSeconds) * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if cfg.DB.MigrateOnStart {
		if err := postgres.Migrate(ctx, store.DB); err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("应用 baseline 迁移：%w", err)
		}
	}
	if err := postgres.Ready(ctx, store.DB); err != nil {
		_ = store.Close()
		return nil, err
	}
	runtimeStore := postgres.NewRuntimeStore(store.DB)
	return newWithStores(ctx, cfg, Stores{Retention: store,
		PluginStore: postgres.NewPluginStore(store.DB),
		Artifacts:   runtimeStore, Compactions: runtimeStore,
		Events: store.Events, Scenes: store.Scenes, Self: store.Self, Memory: store.Memory,
		Actions: store.Actions, Attention: store.Attention, Contexts: store.Contexts,
		Injections: store.Injections,
		Operator:   store.Operator, Audit: store.Audit, Usage: store.Usage, Social: store.Social, Jobs: store.Jobs,
		Viewer:            store.Viewer,
		Perception:        store.Perception,
		ChannelModes:      store.ChannelModes,
		Continuity:        store.Continuity,
		Experiences:       postgres.NewShadowStore(store.DB),
		GrowthPrompt:      store.Growth,
		Growth:            store.Growth,
		GrowthTriggerFeed: store.Growth,
		GrowthMaintenance: store.Growth,
	}, store.Close, store.Ping)
}

func newWithStores(ctx context.Context, cfg configv2.Config, stores Stores, closer func() error, ready func(context.Context) error) (*App, error) {
	// 生产事件仓储支持影子投影，离线成长夹具可独立注入成长存储。
	if _, ok := stores.Events.(*postgres.EventStore); ok {
		cfg.ShadowMemory.Enabled = cfg.EffectiveShadowMemoryEnabled()
	}
	if closer == nil {
		closer = func() error { return nil }
	}
	pack, err := persona.Load(ctx, cfg.Persona.Dir)
	if err != nil {
		_ = closer()
		return nil, fmt.Errorf("加载人格包：%w", err)
	}
	metrics := obs.NewMetrics(4096)
	now := time.Now
	usageRecorder := &obs.UsageRecorder{Store: stores.Usage, Metrics: metrics, Now: now}
	stateService, err := self.NewStateService(stores.Self, now)
	if err != nil {
		_ = closer()
		return nil, err
	}
	heartbeat := time.Duration(cfg.Runtime.HeartbeatSeconds) * time.Second
	if heartbeat <= 0 {
		heartbeat = 15 * time.Second
	}
	presenceService, err := self.NewPresenceService(stores.Self, now, "fishd", heartbeat*3)
	if err != nil {
		_ = closer()
		return nil, err
	}
	var appRef atomic.Pointer[App]
	onSelfOutbounds := func(ctx context.Context, selfID string, outbounds []collectordm.OutboundObservation) {
		if cur := appRef.Load(); cur != nil {
			cur.RecordPlatformOutbounds(ctx, selfID, outbounds)
		}
	}
	channels, err := buildChannels(cfg, stores.Continuity, onSelfOutbounds)
	if err != nil {
		_ = closer()
		return nil, err
	}
	closeChannels := func() {
		for _, ch := range channels {
			_ = ch.Close()
		}
	}
	cleanupChannels := true
	defer func() {
		if cleanupChannels {
			closeChannels()
		}
	}()
	expectedDMSelfID := strings.TrimSpace(cfg.Channels.DM.SelfID)
	if expectedDMSelfID == "" {
		expectedDMSelfID = strings.TrimSpace(cfg.Identity.SelfID)
	}
	channelModes, err := newChannelModeController(ctx, cfg, channels, stores.ChannelModes, now, false)
	if err != nil {
		_ = closer()
		return nil, err
	}
	channelModes.continuity = stores.Continuity
	var opRef atomic.Pointer[operator.Service]
	var roomRef atomic.Pointer[room.Manager]
	allowGlobal := func() bool {
		if svc := opRef.Load(); svc != nil {
			return svc.AllowReply()
		}
		return true
	}
	checkLiveProactiveAct := makeLiveProactiveActionCheckWithStart(&roomRef, func() time.Time {
		if cur := appRef.Load(); cur != nil {
			return cur.silenceLiveStartWatermark()
		}
		return time.Time{}
	})
	checkLiveProactiveOpp := makeLiveProactiveOpportunityCheck(&roomRef)
	var sender action.Sender
	testAllowed := testScope(cfg.Channels.QQ, strings.TrimSpace(cfg.Channels.QQ.SelfID))
	if cfg.Action.DryRun {
		guard := newDMSendGuard(dryrun.New(), stores.Events, stores.Actions, expectedDMSelfID, now)
		guard.ownerIDsFor = cfg.OwnerIDsFor
		guard.testAllowed = testAllowed
		guard.qqSelfID = strings.TrimSpace(cfg.Channels.QQ.SelfID)
		guard.allowGlobal = allowGlobal
		guard.experiences = stores.Experiences
		guard.channelModes = channelModes
		guard.continuity = stores.Continuity
		guard.checkLiveProactive = checkLiveProactiveAct
		guard.verifyRemoteDM = inboundVerifier(channels, event.ChannelDM)
		sender = guard
	} else {
		if len(channels) == 0 {
			closeChannels()
			_ = closer()
			return nil, errors.New("未启用任何通道，无法装配真实发送器")
		}
		router := newChannelRouterWithLedger(channels, stores.Events, stores.Actions, expectedDMSelfID, now)
		router.guard.ownerIDsFor = cfg.OwnerIDsFor
		router.guard.testAllowed = testAllowed
		router.guard.qqSelfID = strings.TrimSpace(cfg.Channels.QQ.SelfID)
		router.guard.allowGlobal = allowGlobal
		router.guard.experiences = stores.Experiences
		router.guard.channelModes = channelModes
		router.guard.continuity = stores.Continuity
		router.guard.checkLiveProactive = checkLiveProactiveAct
		sender = router
	}
	actionPolicy := policy.DefaultActionPolicy()
	actionPolicy.AutoApproveLive = cfg.Action.AutoApproveLive
	actionPolicy.AutoApproveComment = cfg.Action.AutoApproveComment
	actionPolicy.AutoApproveDM = cfg.Action.AutoApproveDM
	actionPolicy.BlockedWords = append([]string(nil), cfg.Policy.BlockedWords...)
	dispatcher, err := action.NewDispatcher(stores.Actions, sender, scopedPolicy{actionPolicy, testAllowed}, now)
	if err != nil {
		_ = closer()
		return nil, err
	}
	factGuard := &operator.FactGuard{SelfID: cfg.Identity.SelfID, Presence: stores.Self, Events: stores.Events, Now: now}
	var knowledgeProvider contextproviders.KnowledgeProvider
	var knowledgeManager webv2.KnowledgeManager
	knowledgeLive := false
	if cfg.Knowledge.Enabled {
		kp, kerr := knowledgefile.New(ctx, cfg.Knowledge.Dir)
		if kerr != nil {
			_ = closer()
			return nil, fmt.Errorf("加载知识包：%w", kerr)
		}
		knowledgeProvider = kp
		knowledgeManager = kp.Reader()
		knowledgeLive = true
	} else if dir := strings.TrimSpace(cfg.Knowledge.Dir); dir != "" {
		if fr, kerr := knowledge.NewFileReader(ctx, dir); kerr == nil {
			knowledgeManager = fr
		}
	}
	var embedder memory.Embedder
	if cfg.Memory.EmbeddingEnabled {
		endpoint := strings.TrimRight(strings.TrimSpace(cfg.Memory.EmbeddingBaseURL), "/")
		if !strings.HasSuffix(endpoint, "/embeddings") {
			endpoint += "/embeddings"
		}
		embedder, err = embeddingadapter.New(coreembedding.Options{
			URL: endpoint, Model: cfg.Memory.EmbeddingModel, APIKey: cfg.EmbeddingKey(),
			Dimension: cfg.Memory.EmbeddingDimension, BatchSize: cfg.Memory.EmbeddingBatchSize,
			Timeout: time.Duration(cfg.Memory.EmbeddingTimeoutSeconds) * time.Second,
			OnUsage: embeddingUsageSink(usageRecorder, cfg.Memory.EmbeddingModel, endpoint),
		})
		if err != nil {
			_ = closer()
			return nil, fmt.Errorf("装配记忆向量客户端：%w", err)
		}
	}
	watchSource, watchModalities := buildWatchSourceWithUsage(cfg, zap.NewNop(), usageRecorder)
	watchInitState := "starting"
	if !cfg.Watch.Enabled {
		watchInitState = "disabled"
	} else if watchSource == nil {
		watchInitState = "degraded"
	} else if !cfg.Watch.AutoStart {
		watchInitState = "stopped"
	}
	watchState := newWatchRuntime(WatchStatus{
		RoomID:    watchStreamID(cfg),
		Enabled:   cfg.Watch.Enabled,
		CanStart:  watchSource != nil,
		AutoStart: cfg.Watch.AutoStart,
		State:     watchInitState, Modalities: watchModalities,
		LastError: func() string {
			if watchSource == nil {
				return watchModalities
			}
			return ""
		}(),
	})
	visionReason, audioReason := watchModalityReasons(cfg, watchState.status)
	preferences, _ := stores.Perception.(perception.ModalityPreferences)
	if err := watchState.configureModalities(ctx, preferences, visionReason, audioReason); err != nil {
		_ = closer()
		return nil, err
	}
	if stores.Perception != nil {
		stores.Perception = watchPerceptionReader{Store: stores.Perception, runtime: watchState}
	}
	source, _ := stores.Experiences.(contextproviders.TemporalSource)
	lessonSource, _ := stores.Experiences.(cognition.LessonRetriever)
	if lessonGov, ok := stores.Experiences.(interface {
		SetLessonGovernance(cognition.LessonGovernanceOptions)
	}); ok {
		lessonGov.SetLessonGovernance(cognition.LessonGovernanceOptions{Constitution: pack.Constitution})
	}
	temporal, _ := stores.Experiences.(toolruntime.TemporalRuntime)
	if binder, ok := stores.Experiences.(person.OwnerBinder); ok {
		var ownerChannels []event.Channel
		if cfg.Channels.QQ.Enabled {
			ownerChannels = append(ownerChannels, event.ChannelQQ)
		}
		if cfg.Channels.DM.Enabled {
			ownerChannels = append(ownerChannels, event.ChannelDM)
		}
		if cfg.Channels.Live.Enabled {
			ownerChannels = append(ownerChannels, event.ChannelLive)
		}
		if cfg.Channels.Comment.Enabled {
			ownerChannels = append(ownerChannels, event.ChannelComment)
		}
		for _, ch := range ownerChannels {
			ids := cfg.OwnerIDsFor(ch)
			if len(ids) == 0 {
				continue
			}
			if err := binder.BindOwnerIdentities(ctx, ch, ids); err != nil {
				_ = closer()
				return nil, fmt.Errorf("初始化主人规范身份绑定(%s)：%w", ch, err)
			}
		}
	} else if trust, ok := stores.Experiences.(person.OwnerPrivateTrust); ok {
		var ownerChannels []event.Channel
		if cfg.Channels.QQ.Enabled {
			ownerChannels = append(ownerChannels, event.ChannelQQ)
		}
		if cfg.Channels.DM.Enabled {
			ownerChannels = append(ownerChannels, event.ChannelDM)
		}
		for _, ch := range ownerChannels {
			ids := cfg.OwnerIDsFor(ch)
			if len(ids) == 0 {
				continue
			}
			if err := trust.EnsureOwnerPrivateTrust(ctx, ch, ids); err != nil {
				_ = closer()
				return nil, fmt.Errorf("初始化主人私聊信任绑定(%s)：%w", ch, err)
			}
		}
	}
	selfPerceptionSvc, err := buildSelfPerceptionService(cfg, stores, now)
	if err != nil {
		_ = closer()
		return nil, fmt.Errorf("装配自身与时间感知服务：%w", err)
	}
	growthSvc, growthLLMDegraded, growthDegradeReason, err := buildGrowthService(cfg, stores, metrics, now)
	if err != nil {
		_ = closer()
		return nil, fmt.Errorf("装配成长服务：%w", err)
	}
	var selfPerceptionReader self.RuntimePerceptionReader
	if selfPerceptionSvc != nil {
		selfPerceptionReader = selfPerceptionSvc
	}
	var registry *skills.Registry
	var catalog string
	if cfg.Skills.Enabled {
		registry, err = skills.New(skills.Options{Dir: cfg.Skills.Dir, Allowed: cfg.Skills.Allowed, AllowScripts: cfg.Skills.AllowScripts})
		if err == nil {
			err = registry.Reload()
		}
		if err != nil {
			_ = closer()
			return nil, fmt.Errorf("加载技能: %w", err)
		}
		catalog = registry.RenderCatalog(cfg.Context.MaxPromptTokens)
	}
	if db, ok := stores.Experiences.(*postgres.ShadowStore); ok {
		syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := db.SyncTrustedOwnerRooms(syncCtx, cfg.Channels.QQ.TrustedOwnerRooms)
		cancel()
		if err != nil {
			_ = closer()
			return nil, fmt.Errorf("同步可信群: %w", err)
		}
	}
	if modeSetter, ok := stores.Experiences.(interface{ SetCrossChannelMode(string) }); ok {
		modeSetter.SetCrossChannelMode(cfg.Memory.CrossChannelMode)
	}
	coreSource, _ := stores.Experiences.(contextproviders.CoreMemorySource)
	if !cfg.EffectiveShadowMemoryEnabled() {
		coreSource = nil
	}
	relationCache := corecontext.NewSessionRelationCache(corecontext.DefaultSessionRelationCacheOptions())
	nativeVision := qqVisionEnabled(cfg.LLM.Enabled, cfg.Channels.QQ)
	workerLogger := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.Lock(os.Stderr), zap.WarnLevel))
	namesakes, _ := stores.Events.(contextproviders.Namesakes)
	providers := contextproviders.All(contextproviders.Deps{
		Namesakes:      namesakes,
		Logger:         workerLogger,
		QQNativeVision: nativeVision,
		CoreMemory:     coreSource, Temporal: source, Lessons: lessonSource, LessonIdentity: source,
		GrowthPrompt: stores.GrowthPrompt, RelationCache: relationCache,
		Persona: pack, SelfID: cfg.Identity.SelfID, Self: stores.Self, SelfPerception: selfPerceptionReader, Memory: stores.Memory,
		Embedder: embedder, Profiles: stores.Viewer, Perception: stores.Perception,
		PerceptionTTL: time.Duration(cfg.Watch.ObservationTTLSeconds) * time.Second,
		Knowledge:     knowledgeProvider, Injections: stores.Injections, FactGuard: factGuard, TimeZone: cfg.SelfPerception.TimeZone, Now: now,
	})
	compiler, err := corecontext.NewCompiler(providers, nil, cfg.Context.MaxPromptTokens, now)
	if err != nil {
		_ = closer()
		return nil, err
	}
	calibrator, strongCalibrator := corecontext.NewTokenCalibrator(), corecontext.NewTokenCalibrator()
	var model reasoner.Reasoner
	var strongModel reasoner.Reasoner
	if cfg.LLM.Enabled {
		openai, err := llm.NewOpenAI(llm.OpenAIOptions{
			OnPromptUsage: calibrator.Observe,
			BaseURL:       cfg.LLM.BaseURL, APIKey: cfg.LLMKey(), Model: cfg.LLM.Model,
			StructuredThinking: cfg.EffectiveStructuredThinking(),
			Timeout:            time.Duration(cfg.LLM.TimeoutSeconds) * time.Second,
		})
		if err != nil {
			_ = closer()
			return nil, err
		}
		model = openai
		sBaseURL, sModel, sAPIKey, sTimeout := cfg.EffectiveStrongLLM()
		strongOpenAI, err := llm.NewOpenAI(llm.OpenAIOptions{
			OnPromptUsage: strongCalibrator.Observe,
			BaseURL:       sBaseURL, APIKey: sAPIKey, Model: sModel,
			StructuredThinking: cfg.EffectiveStructuredThinking(),
			Timeout:            sTimeout,
		})
		if err != nil {
			_ = closer()
			return nil, err
		}
		strongModel = strongOpenAI
	} else {
		model = llm.NewFake(llm.RuleReplier(nil, "嗯，我在。"))
		strongModel = model
	}
	strongModel = wrapRoutingObservedReasoner(strongModel, "strong", selfPerceptionSvc)
	webSearch, err := webtools.NewHTTP(webtools.Options{
		URL: cfg.Tools.WebSearchURL, Fallbacks: cfg.Tools.WebSearchFallbacks,
		Key: os.Getenv(cfg.Tools.WebSearchKeyEnv), Protocol: cfg.Tools.WebSearchProtocol,
		AllowedDomains: cfg.Tools.WebSearchAllowedDomains,
		Timeout:        time.Duration(cfg.Tools.WebSearchTimeoutSeconds) * time.Second,
	})
	if err != nil {
		_ = closer()
		return nil, err
	}
	defaultModel := "fake"
	if cfg.LLM.Enabled && strings.TrimSpace(cfg.LLM.Model) != "" {
		defaultModel = strings.TrimSpace(cfg.LLM.Model)
	}
	strongModelName := defaultModel
	strongBaseURL := cfg.LLM.BaseURL
	if cfg.LLM.Enabled && cfg.HasStrongLLM() {
		sBaseURL, sModel, _, _ := cfg.EffectiveStrongLLM()
		if strings.TrimSpace(sModel) != "" {
			strongModelName = strings.TrimSpace(sModel)
		}
		if strings.TrimSpace(sBaseURL) != "" {
			strongBaseURL = strings.TrimSpace(sBaseURL)
		}
	}
	llmProviderScope := reasonerProviderScope(model, cfg.LLM.BaseURL)
	strongProviderScope := reasonerProviderScope(strongModel, strongBaseURL)
	watchToolTimeout := time.Duration(cfg.Watch.Seconds+cfg.Watch.VisionTimeoutSeconds+
		cfg.Watch.ASRTimeoutSeconds+15) * time.Second
	toolPolicy := policy.DefaultToolPolicy()
	for _, name := range cfg.Policy.ToolWhitelist {
		toolPolicy.Whitelist[strings.TrimSpace(name)] = true
	}
	tools := operator.NewToolGateway(toolPolicy, stores.Operator, stores.Audit, now)
	toolConfig := toolDeps{Skills: registry, Gateway: tools, SpillStore: toolruntime.NewRuntimeSpill(stores.Artifacts, temporal),
		Config: &cfg,
		Model:  model, Stores: stores, Embedder: embedder, Knowledge: knowledgeProvider,
		Watch: watchSource, WatchRuntime: watchState, WatchStreamID: watchStreamID(cfg),
		WatchTimeout: watchToolTimeout, WebSearch: webSearch,
		SelfID: cfg.Identity.SelfID, Now: now,
		Usage: usageRecorder, DefaultModel: defaultModel, ProviderScope: llmProviderScope,
	}
	qqFastLoop, err := buildQQFastLoop(toolConfig)
	if err != nil {
		_ = closer()
		return nil, fmt.Errorf("装配 QQ 检索工具：%w", err)
	}
	fastToolLoop, strongToolLoop, err := buildTieredToolLoops(toolConfig, strongModel, strongModelName, strongProviderScope)
	if err != nil {
		_ = closer()
		return nil, fmt.Errorf("装配工具循环：%w", err)
	}
	toolLoop := strongToolLoop
	sink := &lateSink{}
	manager, err := room.NewManager(room.Deps{
		Events: stores.Events, Scenes: stores.Scenes, Self: stores.Self, Memory: stores.Memory, State: stateService,
		PrepareProjection: func(ctx context.Context, e event.Event) (event.Event, bool, error) {
			return appRef.Load().prepareInboundProjection(ctx, e)
		},
		Perception: stores.Perception,
		Attention:  stores.Attention, Sink: sink, Metrics: metrics, Logger: zap.NewNop(), Clock: now,
		Options: room.Options{
			ChannelSelfIDs: map[event.Channel]string{
				event.ChannelLive: cfg.Channels.Live.SelfID, event.ChannelComment: cfg.Channels.Comment.SelfID,
				event.ChannelDM: cfg.Channels.DM.SelfID, event.ChannelQQ: cfg.Channels.QQ.SelfID},
			SelfID: cfg.Identity.SelfID, SelfName: cfg.Identity.SelfName, OwnerIDsFor: cfg.OwnerIDsFor,
			AttentionMax: cfg.Attention.MaxPerTick, OverloadQueue: cfg.Attention.OverloadQueue,
			LiveDirectOnly:    cfg.Attention.LiveDirectOnly,
			LiveRoomProactive: cfg.Attention.LiveRoomProactive,
		},
		ChannelGate: channelModes.roomGate,
		SilenceGateOwns: func(sc scene.Scene) bool {
			if cur := appRef.Load(); cur != nil {
				return cur.silenceGateOwnsScene(sc)
			}
			return false
		},
	})
	if err != nil {
		_ = closer()
		return nil, err
	}
	roomRef.Store(manager)
	ingestor := &lateIngestor{manager: manager}

	var messageImages worker.MessageImageReader
	if cfg.LLM.Enabled && cfg.Watch.VisionEnabled && (cfg.Channels.Comment.Enabled || cfg.Channels.DM.Enabled) {
		if imageModel, imageErr := buildVisionDescriber(cfg, usageRecorder); imageErr == nil {
			messageImages = perceptionadapter.NewMessageImages(imageModel)
		}
	}
	messageImages = messageVision(nativeVision, messageImages)
	pool, err := worker.New(ctx, worker.Deps{SelfState: stores.Self, SkillsCatalog: catalog, StrongCalibrator: strongCalibrator,
		PluginTurn: pluginHook(cfg.Plugins.Enabled, &appRef),
		Audit:      stores.Audit, Compactions: stores.Compactions, Calibrator: calibrator, SummaryModel: model,
		MaxPromptTokens: cfg.Context.MaxPromptTokens, Zone2MaxTokens: cfg.Context.Zone2MaxTokens, Zone3MaxTokens: cfg.Context.Zone3MaxTokens,
		CompactionSoftWatermark: cfg.Context.CompactionSoftWatermark, CompactionTailTurns: cfg.Context.CompactionTailTurns,
		ToolFastMaxSteps: cfg.Context.ToolFastMaxSteps, ToolStrongMaxSteps: cfg.Context.ToolStrongMaxSteps,
		Temporal: temporal, Persona: pack, Compiler: compiler, Contexts: stores.Contexts, Events: stores.Events,
		Perception: stores.Perception, MessageImages: messageImages,
		Attention: stores.Attention, Dispatcher: dispatcher, Ingest: ingestor, Reasoner: model, StrongReasoner: strongModel,
		SelfID: cfg.Identity.SelfID, SelfName: cfg.Identity.SelfName, OwnerIDsFor: cfg.OwnerIDsFor,
		ChannelSelfIDs: map[event.Channel]string{
			event.ChannelLive: cfg.Channels.Live.SelfID, event.ChannelComment: cfg.Channels.Comment.SelfID,
			event.ChannelDM: cfg.Channels.DM.SelfID, event.ChannelQQ: cfg.Channels.QQ.SelfID,
		},
		Workers: cfg.Worker.Count,
		Queue:   cfg.Worker.Queue, MaxLiveRunes: cfg.Worker.FastMaxRunes,
		MaxDeepRunes: cfg.Worker.DeepMaxRunes, Metrics: metrics, Usage: usageRecorder,
		MaxReplyTokens:        cfg.LLM.MaxTokens,
		MaxPrivateReplyTokens: cfg.EffectivePrivateMaxTokens(),
		ReplyTemperature:      cfg.LLM.Temperature,
		DefaultModel:          defaultModel, ProviderScope: llmProviderScope,
		StrongModel: strongModelName, StrongProviderScope: strongProviderScope,
		Logger: workerLogger, Now: now,
		ToolLoop:          toolLoop,
		QQFastToolLoop:    qqFastLoop,
		FastToolLoop:      fastToolLoop,
		StrongToolLoop:    strongToolLoop,
		AllowReply:        allowGlobal,
		CheckChannelReply: channelModes.checkOpportunity,
		AllowSelectedDM: func(ctx context.Context, source event.Event) bool {
			return selectedInboundReply(ctx, stores.Continuity, source.ID)
		},
		CheckLiveProactive: checkLiveProactiveOpp,
		ClaimInboundReply: func(ctx context.Context, eventID string, now time.Time) (bool, error) {
			if cur := appRef.Load(); cur != nil {
				return cur.claimInboundForWorker(ctx, eventID, now)
			}
			return true, nil
		},
		ReleaseInboundReply: func(ctx context.Context, eventID, nextStatus, reasonCode, reasonDetail string, now time.Time) {
			if cur := appRef.Load(); cur != nil {
				cur.releaseInboundForWorker(ctx, eventID, nextStatus, reasonCode, reasonDetail, now)
			}
		},
		OnInboundReplied: func(ctx context.Context, eventID, actionID string, now time.Time) {
			if cur := appRef.Load(); cur != nil {
				cur.markInboundRepliedForWorker(ctx, eventID, actionID, now)
			}
		},
		OnInboundUnknown: func(ctx context.Context, eventID, actionID, reasonDetail string, now time.Time) {
			if cur := appRef.Load(); cur != nil {
				cur.markInboundUnknownForWorker(ctx, eventID, actionID, reasonDetail, now)
			}
		},
		OnBillingError: func(code int, _ error) {
			if selfPerceptionSvc != nil {
				selfPerceptionSvc.RecordBillingError(code, now())
			}
		},
	})
	if err != nil {
		_ = closer()
		return nil, err
	}
	sink.set(pool)
	operatorService, err := operator.New(operator.Deps{
		SelfID: cfg.Identity.SelfID, Token: cfg.OperatorToken(), Store: stores.Operator,
		Presence: presenceService, Self: stores.Self, Growth: growthDecisionStore(stores.Self), Actions: stores.Actions,
		Attention: stores.Attention, Dispatcher: dispatcher, Contexts: stores.Contexts,
		Injections: stores.Injections, FactGuard: factGuard,
		Audit: stores.Audit, Metrics: metrics, Now: now,
		OnDeliveryFailure: func(ctx context.Context, act action.Action) error { return appRef.Load().closeFailedBinding(ctx, act) },
		OnAcked: func(ctx context.Context, act action.Action) error {
			appRef.Load().markInboundActionReplied(ctx, act)
			return recordActionEvent(ctx, ingestor, cfg.Identity.SelfName, act)
		},
	})
	if err != nil {
		_ = closer()
		return nil, err
	}
	opRef.Store(operatorService)
	channelRT := newChannelRuntime(channels)
	runtimeCtrl := &lateRuntimeControls{}
	var webServer *webv2.Server
	if cfg.Web.Enabled {
		var billingStatus func() self.Billing
		if selfPerceptionSvc != nil {
			billingStatus = selfPerceptionSvc.Billing
		}
		webServer, err = webv2.New(webv2.Deps{
			Addr: cfg.Web.Addr, Token: cfg.OperatorToken(), Operator: operatorService,
			DryRun: cfg.Action.DryRun,
			Events: stores.Events, Scenes: stores.Scenes, Contexts: stores.Contexts,
			Actions: stores.Actions, Attention: stores.Attention,
			Self: stores.Self, Memory: stores.Memory, Viewer: stores.Viewer,
			Knowledge: knowledgeManager, KnowledgeLive: knowledgeLive,
			Approvals: stores.Operator, Audit: stores.Audit, Usage: stores.Usage,
			Billing:       pricingCatalogFromConfig(cfg.Billing),
			BillingStatus: billingStatus,
			Metrics:       metrics, Accounts: channelAccounts{channels: channels, runtime: channelRT, modes: channelModes, operator: operatorService, cfg: cfg},
			ChannelControl:    runtimeCtrl,
			Continuity:        stores.Continuity,
			ContinuityControl: runtimeCtrl,
			Ready:             ready, Now: now, StartedAt: now().UTC(),
			WatchStatus:       func() any { return watchState.snapshot() },
			WatchControl:      runtimeCtrl,
			Shutdown:          runtimeCtrl,
			LiveDirectOnly:    cfg.Attention.LiveDirectOnly,
			LiveRoomProactive: runtimeCtrl,
		})
		if err != nil {
			_ = closer()
			return nil, err
		}
	}
	a := &App{
		Stores: stores, Persona: pack, State: stateService, Presence: presenceService,
		Room: manager, Workers: pool, Dispatcher: dispatcher, Sender: sender, Reasoner: model, StrongReasoner: strongModel,
		SelfPerception:      selfPerceptionSvc,
		Growth:              growthSvc,
		growthWake:          make(chan struct{}, 1),
		growthLLMDegraded:   growthLLMDegraded,
		growthDegradeReason: growthDegradeReason,
		Operator:            operatorService, Tools: tools, FactGuard: factGuard, Metrics: metrics, Usage: usageRecorder,
		Config: cfg, Web: webServer, Ready: ready, Now: now, Channels: channels,
		Embedder: embedder, LLMEnabled: cfg.LLM.Enabled,
		ToolLoop:       toolLoop,
		FastToolLoop:   fastToolLoop,
		StrongToolLoop: strongToolLoop,
		WatchSource:    watchSource,
		watch:          watchState,
		channelRuntime: channelRT,
		channelModes:   channelModes,
		instanceID:     id.New("inst"),
		warmDone:       make(chan struct{}),
		startedDone:    make(chan struct{}),
		closers:        []func() error{closer},
	}
	a.configureSilenceSubmit()
	a.configureAccountPoller()
	appRef.Store(a)
	runtimeCtrl.set(a)
	if err := a.initJobs(); err != nil {
		_ = closer()
		return nil, err
	}
	cleanupChannels = false
	if err := a.startPlugins(ctx, registry); err != nil {
		return nil, errors.Join(err, a.Close(ctx))
	}
	return a, nil
}

func qqVisionEnabled(enabled bool, qq configv2.QQ) bool {
	return enabled && qq.Enabled && (qq.NativeVisionEnabled == nil || *qq.NativeVisionEnabled)
}

func messageVision(enabled bool, fallback worker.MessageImageReader) worker.MessageImageReader {
	if enabled {
		return worker.MessageImageOptions{NativeVisionEnabled: true, Fallback: fallback}
	}
	return fallback
}

func growthDecisionStore(repo self.Repository) self.GrowthDecisionStore {
	store, _ := repo.(self.GrowthDecisionStore)
	return store
}

type lateRuntimeControls struct {
	mu  sync.RWMutex
	app *App
}

func (l *lateRuntimeControls) set(a *App) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.app = a
}

func (l *lateRuntimeControls) StartWatch(ctx context.Context, actor, reason string) (any, error) {
	l.mu.RLock()
	a := l.app
	l.mu.RUnlock()
	if a == nil {
		return nil, errors.New("运行实例尚未初始化")
	}
	return a.StartWatch(ctx, actor, reason)
}

func (l *lateRuntimeControls) StopWatch(ctx context.Context, actor, reason string) (any, error) {
	l.mu.RLock()
	a := l.app
	l.mu.RUnlock()
	if a == nil {
		return nil, errors.New("运行实例尚未初始化")
	}
	return a.StopWatch(ctx, actor, reason)
}

func (l *lateRuntimeControls) SetWatchModality(ctx context.Context, modality string, enabled bool) error {
	l.mu.RLock()
	a := l.app
	l.mu.RUnlock()
	return a.SetWatchModality(ctx, modality, enabled)
}

func (l *lateRuntimeControls) RequestShutdown(ctx context.Context, actor, reason string) error {
	l.mu.RLock()
	a := l.app
	l.mu.RUnlock()
	if a == nil {
		return errors.New("运行实例尚未初始化")
	}
	return a.RequestShutdown(ctx, actor, reason)
}

func (l *lateRuntimeControls) SetChannelMode(ctx context.Context, ch event.Channel, mode channel.RunMode, actor, reason string) (webv2.Account, error) {
	l.mu.RLock()
	a := l.app
	l.mu.RUnlock()
	if a == nil {
		return webv2.Account{}, errors.New("运行实例尚未初始化")
	}
	return a.SetChannelMode(ctx, ch, mode, actor, reason)
}

func (l *lateRuntimeControls) LiveRoomProactive() bool {
	l.mu.RLock()
	a := l.app
	l.mu.RUnlock()
	if a == nil {
		return false
	}
	return a.LiveRoomProactive()
}

func (l *lateRuntimeControls) SetLiveRoomProactive(ctx context.Context, enabled bool, actor, reason string) (bool, error) {
	l.mu.RLock()
	a := l.app
	l.mu.RUnlock()
	if a == nil {
		return false, errors.New("运行实例尚未初始化")
	}
	return a.SetLiveRoomProactive(ctx, enabled, actor, reason)
}

func (l *lateRuntimeControls) ResolveInboundReply(ctx context.Context, eventID string, decision channel.InboundResolveDecision, actor, reason string) (channel.InboundReplyRecord, error) {
	l.mu.RLock()
	a := l.app
	l.mu.RUnlock()
	if a == nil {
		return channel.InboundReplyRecord{}, errors.New("运行实例尚未初始化")
	}
	return a.ResolveInboundReply(ctx, eventID, decision, actor, reason)
}

func buildChannels(cfg configv2.Config, continuity channel.ContinuityStore, onSelfOutbounds func(context.Context, string, []collectordm.OutboundObservation)) ([]channel.Channel, error) {
	var out []channel.Channel
	if cfg.Channels.Live.Enabled {
		ch, err := bilibili.NewLive(bilibili.LiveOptions{
			RoomID: cfg.Channels.Live.RoomID, SelfID: cfg.Channels.Live.SelfID,
			SelfName:  cfg.Identity.SelfName,
			CookieEnv: cfg.Channels.Live.CookieEnv, CookieFileEnv: cfg.Channels.Live.CookieFileEnv,
			NodePath: cfg.Channels.Live.NodePath, AwaitScript: cfg.Channels.Live.ScriptPath,
			SendScript: cfg.Channels.Live.SendScriptPath,
		}, zap.NewNop())
		if err != nil {
			return nil, fmt.Errorf("装配直播通道：%w", err)
		}
		out = append(out, ch)
	}
	if cfg.Channels.Comment.Enabled {
		ch, err := bilibili.NewComment(bilibili.CommentOptions{
			SelfID: cfg.Channels.Comment.SelfID, SelfName: cfg.Identity.SelfName,
			CookieEnv:     cfg.Channels.Comment.CookieEnv,
			CookieFileEnv: cfg.Channels.Comment.CookieFileEnv,
			Interval:      time.Duration(cfg.Channels.Comment.IntervalSeconds) * time.Second,
			CursorPath:    cfg.Channels.Comment.CursorPath, APIRoot: cfg.Channels.Comment.APIRoot,
			Continuity: continuity, OwnedAssets: continuity != nil, IdentityID: cfg.Identity.SelfID,
		}, zap.NewNop())
		if err != nil {
			closeChannels(out)
			return nil, fmt.Errorf("装配评论通道：%w", err)
		}
		out = append(out, ch)
	}
	if cfg.Channels.DM.Enabled {
		ch, err := bilibili.NewDM(bilibili.DMOptions{
			SelfID: cfg.Channels.DM.SelfID, CookieEnv: cfg.Channels.DM.CookieEnv,
			CookieFileEnv:   cfg.Channels.DM.CookieFileEnv,
			Interval:        time.Duration(cfg.Channels.DM.IntervalSeconds) * time.Second,
			CursorPath:      cfg.Channels.DM.CursorPath,
			Continuity:      continuity,
			OnSelfOutbounds: onSelfOutbounds,
		}, zap.NewNop())
		if err != nil {
			closeChannels(out)
			return nil, fmt.Errorf("装配私信通道：%w", err)
		}
		out = append(out, ch)
	}
	if cfg.Channels.QQ.Enabled {
		var allowThread func(string) bool
		if cfg.Channels.QQ.TestThreads != nil {
			allowThread = cfg.Channels.QQ.AllowsTestThread
		}
		ch, err := adapterqq.New(adapterqq.Options{
			Endpoint: cfg.Channels.QQ.Endpoint, TokenEnv: cfg.Channels.QQ.TokenEnv,
			WebhookAddr: cfg.Channels.QQ.WebhookAddr, SelfID: cfg.Channels.QQ.SelfID,
			SelfName: cfg.Identity.SelfName, AllowThread: allowThread,
		})
		if err != nil {
			closeChannels(out)
			return nil, fmt.Errorf("装配 QQ 通道：%w", err)
		}
		out = append(out, ch)
	}
	return out, nil
}

func closeChannels(channels []channel.Channel) {
	for _, ch := range channels {
		if ch != nil {
			_ = ch.Close()
		}
	}
}
