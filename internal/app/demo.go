package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/room"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/runtime/worker"
	"RaiseMyFish/internal/webtools"
	"go.uber.org/zap"
)

// DemoOptions 构造 fake channel + fake LLM + dry-run sender 的完整运行链。
type DemoOptions struct {
	QQTestThreads       []string
	Plugins             configv2.Plugins
	Persona             persona.Pack
	SelfID              string
	SelfName            string
	OwnerIDs            []string
	Script              llm.Script
	Reasoner            reasoner.Reasoner
	Sender              *dryrun.Sender
	ActionSender        action.Sender
	Workers             int
	Queue               int
	MaxLiveRunes        int
	MaxTokens           int
	ReplyTemperature    float64
	AutoApproveLive     *bool
	AutoApproveComment  bool
	AutoApproveDM       bool
	Metrics             *obs.Metrics
	Now                 func() time.Time
	Backend             *inmem.Backend
	Memory              memory.Repository
	Logger              *zap.Logger
	OperatorToken       string
	Knowledge           contextproviders.KnowledgeProvider
	ToolEvidence        []corecontext.ToolEvidence
	ToolWhitelist       []string
	Embedder            memory.Embedder
	LLMEnabled          bool
	NativeVisionEnabled *bool
	WatchSource         perception.Source
	MessageImages       worker.MessageImageReader
	WatchStreamID       string
	WebSearcher         webtools.Searcher
	Contexts            corecontext.Store
	Compiler            *corecontext.Compiler
	GrowthPrompt        corecontext.GrowthPromptSource
	RelationCache       *corecontext.SessionRelationCache
	Channels            []channel.Channel
	LiveDirectOnly      bool
	LiveRoomProactive   bool
	SilenceGate         *configv2.SilenceGate
	SelfPerception      *configv2.SelfPerception
}

// NewDemo 构造一个完全内存、无真实外呼的运行实例。
func NewDemo(ctx context.Context, opts DemoOptions) (*App, error) {
	if ctx == nil {
		return nil, errors.New("ctx 不能为 nil")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.SelfID == "" {
		opts.SelfID = "fish"
	}
	if opts.SelfName == "" {
		opts.SelfName = "鱼"
	}
	if opts.Script == nil {
		opts.Script = llm.RuleReplier(nil, "嗯，我在。")
	}
	if opts.Sender == nil {
		opts.Sender = dryrun.NewWithClock(opts.Now)
	}
	sender := opts.ActionSender
	if sender == nil {
		sender = opts.Sender
	}
	if opts.Metrics == nil {
		opts.Metrics = obs.NewMetrics(4096)
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	if opts.MaxTokens <= 0 {
		opts.MaxTokens = configv2.Default().Context.MaxPromptTokens
	}
	if opts.MaxLiveRunes <= 0 {
		opts.MaxLiveRunes = 40
	}
	if strings.TrimSpace(opts.Persona.Meta.Name) == "" {
		opts.Persona = demoPersona()
	}
	backend := opts.Backend
	if backend == nil {
		backend = inmem.New()
	}
	backend.DB.SetNow(opts.Now)
	backend.Now = opts.Now
	memoryRepo := opts.Memory
	if memoryRepo == nil {
		memoryRepo = backend.Memory
	}
	contextStore := opts.Contexts
	if contextStore == nil {
		contextStore = backend.Contexts
	}
	stateService, err := self.NewStateService(backend.Self, opts.Now)
	if err != nil {
		return nil, err
	}
	presenceService, err := self.NewPresenceService(backend.Self, opts.Now, "demo", 90*time.Second)
	if err != nil {
		return nil, err
	}
	cfg := configv2.Default()
	cfg.Plugins = opts.Plugins
	cfg.Channels.QQ.TestThreads = opts.QQTestThreads
	cfg.LLM.Temperature = opts.ReplyTemperature
	cfg.Identity = configv2.Identity{SelfID: opts.SelfID, SelfName: opts.SelfName, OwnerIDs: opts.OwnerIDs}
	cfg.Attention.LiveDirectOnly = opts.LiveDirectOnly
	cfg.Attention.LiveRoomProactive = opts.LiveRoomProactive
	if opts.SilenceGate != nil {
		cfg.SilenceGate = *opts.SilenceGate
	}
	if opts.SelfPerception != nil {
		cfg.SelfPerception = *opts.SelfPerception
	}
	cfg.Web.Enabled = false
	channelModes, err := newChannelModeController(ctx, cfg, opts.Channels, backend.ChannelModes, opts.Now, true)
	if err != nil {
		return nil, err
	}
	channelModes.continuity = backend.Continuity
	var appRef atomic.Pointer[App]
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
	actionPolicy := policy.DefaultActionPolicy()
	if opts.AutoApproveLive != nil {
		actionPolicy.AutoApproveLive = *opts.AutoApproveLive
	}
	actionPolicy.AutoApproveComment = opts.AutoApproveComment
	actionPolicy.AutoApproveDM = opts.AutoApproveDM
	sendGuard := newDMSendGuard(sender, backend.EventLog, backend.Actions, opts.SelfID, opts.Now)
	sendGuard.ownerIDsFor = cfg.OwnerIDsFor
	sendGuard.qqSelfID = opts.SelfID
	sendGuard.testAllowed = testScope(cfg.Channels.QQ, opts.SelfID)
	sendGuard.allowGlobal = allowGlobal
	sendGuard.experiences = backend.Shadow()
	sendGuard.channelModes = channelModes
	sendGuard.continuity = backend.Continuity
	sendGuard.checkLiveProactive = checkLiveProactiveAct
	sendGuard.verifyRemoteDM = inboundVerifier(opts.Channels, event.ChannelDM)
	sendGuard.verifyRemoteComment = inboundVerifier(opts.Channels, event.ChannelComment)
	guardedSender := action.Sender(sendGuard)
	dispatcher, err := action.NewDispatcher(backend.Actions, guardedSender, scopedPolicy{actionPolicy, sendGuard.testAllowed}, opts.Now)
	if err != nil {
		return nil, err
	}
	factGuard := &operator.FactGuard{SelfID: opts.SelfID, Presence: backend.Self, Events: backend.EventLog, Now: opts.Now}
	shadow := backend.Shadow()
	shadow.SetLessonGovernance(cognition.LessonGovernanceOptions{Constitution: opts.Persona.Constitution})
	runtimeStore := inmem.NewRuntimeStore(backend.Shadow())
	demoStores := Stores{
		Artifacts: runtimeStore, Compactions: runtimeStore,
		Experiences:  shadow,
		Events:       backend.EventLog,
		Scenes:       backend.Scenes,
		Self:         backend.Self,
		Memory:       memoryRepo,
		Actions:      backend.Actions,
		Attention:    backend.Attention,
		Contexts:     contextStore,
		Injections:   backend.Injections,
		Operator:     backend.Operator,
		Audit:        backend.Audit,
		Usage:        backend.Usage,
		Social:       backend.Social,
		Jobs:         backend.Jobs,
		Viewer:       backend.Viewer,
		Perception:   backend.Perception,
		ChannelModes: backend.ChannelModes,
		Continuity:   backend.Continuity,
		GrowthPrompt: opts.GrowthPrompt,
	}
	selfPerceptionSvc, err := buildSelfPerceptionService(cfg, demoStores, opts.Now)
	if err != nil {
		return nil, err
	}
	var selfPerceptionReader self.RuntimePerceptionReader
	if selfPerceptionSvc != nil {
		selfPerceptionReader = selfPerceptionSvc
	}
	nativeVision := qqVisionEnabled(opts.LLMEnabled, configv2.QQ{Enabled: true, NativeVisionEnabled: opts.NativeVisionEnabled})
	compiler := opts.Compiler
	if compiler == nil {
		relationCache := opts.RelationCache
		if relationCache == nil {
			relationCache = corecontext.NewSessionRelationCache(corecontext.DefaultSessionRelationCacheOptions())
		}
		providers := contextproviders.All(contextproviders.Deps{
			Logger:         opts.Logger,
			QQNativeVision: nativeVision,
			CoreMemory:     shadow, Temporal: shadow, Lessons: shadow, LessonIdentity: shadow,
			GrowthPrompt: opts.GrowthPrompt, RelationCache: relationCache,
			Persona: opts.Persona, SelfID: opts.SelfID, Self: backend.Self, SelfPerception: selfPerceptionReader,
			Memory: memoryRepo, Embedder: opts.Embedder, Profiles: backend.Viewer, Perception: backend.Perception,
			PerceptionTTL: 2 * time.Hour,
			Knowledge:     opts.Knowledge, Injections: backend.Injections, ToolEvidence: opts.ToolEvidence,
			FactGuard: factGuard, TimeZone: cfg.SelfPerception.TimeZone, Now: opts.Now,
		})
		compiler, err = corecontext.NewCompiler(providers, nil, opts.MaxTokens, opts.Now)
		if err != nil {
			return nil, err
		}
	}
	sink := &lateSink{}
	manager, err := room.NewManager(room.Deps{
		Events: backend.EventLog, Scenes: backend.Scenes, Self: backend.Self, Memory: memoryRepo, State: stateService,
		PrepareProjection: func(ctx context.Context, e event.Event) (event.Event, bool, error) {
			return appRef.Load().prepareInboundProjection(ctx, e)
		},
		Perception: backend.Perception,
		Attention:  backend.Attention, Sink: sink, Metrics: opts.Metrics, Logger: opts.Logger,
		Clock: opts.Now,
		Options: room.Options{
			SelfID: opts.SelfID, SelfName: opts.SelfName, OwnerIDs: opts.OwnerIDs,
			LiveDirectOnly:    opts.LiveDirectOnly,
			LiveRoomProactive: opts.LiveRoomProactive,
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
		return nil, err
	}
	roomRef.Store(manager)
	ingestor := &lateIngestor{manager: manager}
	var model reasoner.Reasoner = opts.Reasoner
	if model == nil {
		model = llm.NewFake(opts.Script)
	}
	usageRecorder := &obs.UsageRecorder{Store: backend.Usage, Metrics: opts.Metrics, Now: opts.Now}
	llmProviderScope := reasonerProviderScope(model, "")
	searcher := opts.WebSearcher
	if searcher == nil {
		searcher, _ = webtools.NewHTTP(webtools.Options{})
	}
	toolPolicy := policy.DefaultToolPolicy()
	for _, name := range opts.ToolWhitelist {
		toolPolicy.Whitelist[name] = true
	}
	toolGateway := operator.NewToolGateway(toolPolicy, backend.Operator, backend.Audit, opts.Now)
	toolLoop, err := buildToolLoop(toolDeps{Gateway: toolGateway, SpillStore: toolruntime.NewRuntimeSpill(runtimeStore, backend.Shadow()),
		Model: model, Stores: Stores{Artifacts: runtimeStore, Compactions: runtimeStore, Experiences: backend.Shadow(),
			Events: backend.EventLog, Scenes: backend.Scenes, Self: backend.Self, Memory: memoryRepo,
			Actions: backend.Actions, Attention: backend.Attention, Contexts: backend.Contexts,
			Operator: backend.Operator, Audit: backend.Audit, Usage: backend.Usage, Social: backend.Social,
			Viewer: backend.Viewer, Perception: backend.Perception, Jobs: backend.Jobs,
		},
		Knowledge: opts.Knowledge, Watch: opts.WatchSource, WatchStreamID: opts.WatchStreamID,
		WatchTimeout: 90 * time.Second,
		WebSearch:    searcher,
		SelfID:       opts.SelfID, Now: opts.Now,
		Usage: usageRecorder, DefaultModel: "fake", ProviderScope: llmProviderScope,
	})
	if err != nil {
		return nil, err
	}
	pool, err := worker.New(ctx, worker.Deps{SelfState: backend.Self,
		PluginTurn: pluginHook(cfg.Plugins.Enabled, &appRef),
		Audit:      backend.Audit, Compactions: runtimeStore, Calibrator: new(corecontext.TokenCalibrator),
		MaxPromptTokens: cfg.Context.MaxPromptTokens, Zone2MaxTokens: cfg.Context.Zone2MaxTokens, Zone3MaxTokens: cfg.Context.Zone3MaxTokens,
		CompactionSoftWatermark: cfg.Context.CompactionSoftWatermark, CompactionTailTurns: cfg.Context.CompactionTailTurns,
		ToolFastMaxSteps: cfg.Context.ToolFastMaxSteps, ToolStrongMaxSteps: cfg.Context.ToolStrongMaxSteps,
		Temporal: backend.Shadow(), Persona: opts.Persona, Compiler: compiler, Contexts: contextStore, Events: backend.EventLog,
		Perception: backend.Perception, MessageImages: messageVision(nativeVision, opts.MessageImages),
		Attention: backend.Attention, Dispatcher: dispatcher, Ingest: ingestor, Reasoner: model,
		SelfID: opts.SelfID, SelfName: opts.SelfName, OwnerIDs: opts.OwnerIDs, Workers: opts.Workers, Queue: opts.Queue,
		MaxLiveRunes: opts.MaxLiveRunes, MaxPrivateReplyTokens: cfg.EffectivePrivateMaxTokens(), ReplyTemperature: opts.ReplyTemperature, Metrics: opts.Metrics, Usage: usageRecorder, DefaultModel: "fake",
		ProviderScope: llmProviderScope, Logger: opts.Logger, Now: opts.Now,
		ToolLoop:          toolLoop,
		AllowReply:        allowGlobal,
		CheckChannelReply: channelModes.checkOpportunity,
		AllowSelectedDM: func(ctx context.Context, source event.Event) bool {
			return selectedInboundReply(ctx, backend.Continuity, source.ID)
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
	})
	if err != nil {
		return nil, err
	}
	sink.set(pool)
	operatorService, err := operator.New(operator.Deps{
		SelfID: opts.SelfID, Token: opts.OperatorToken, Store: backend.Operator, Presence: presenceService,
		Self: backend.Self, Growth: growthDecisionStore(backend.Self), Actions: backend.Actions,
		Attention: backend.Attention, Dispatcher: dispatcher, Contexts: contextStore,
		Injections: backend.Injections,
		FactGuard:  factGuard, Audit: backend.Audit, Metrics: opts.Metrics, Now: opts.Now,
		OnDeliveryFailure: func(ctx context.Context, act action.Action) error { return appRef.Load().closeFailedBinding(ctx, act) },
		OnAcked: func(ctx context.Context, act action.Action) error {
			appRef.Load().markInboundActionReplied(ctx, act)
			return recordActionEvent(ctx, ingestor, opts.SelfName, act)
		},
	})
	if err != nil {
		return nil, err
	}
	opRef.Store(operatorService)
	a := &App{
		Stores: Stores{Retention: backend, Artifacts: runtimeStore, Compactions: runtimeStore, Experiences: backend.Shadow(),
			Events: backend.EventLog, Scenes: backend.Scenes, Self: backend.Self, Memory: memoryRepo,
			Actions: backend.Actions, Attention: backend.Attention, Contexts: contextStore,
			Injections: backend.Injections,
			Operator:   backend.Operator, Audit: backend.Audit, Usage: backend.Usage, Social: backend.Social,
			Jobs: backend.Jobs, Viewer: backend.Viewer,
			Perception:   backend.Perception,
			ChannelModes: backend.ChannelModes,
			Continuity:   backend.Continuity,
			GrowthPrompt: opts.GrowthPrompt,
		},
		Persona: opts.Persona, State: stateService, Presence: presenceService, Room: manager,
		Workers: pool, Dispatcher: dispatcher, Sender: sender, Reasoner: model,
		SelfPerception: selfPerceptionSvc,
		Operator:       operatorService, Tools: toolGateway, FactGuard: factGuard,
		Metrics: opts.Metrics, Usage: usageRecorder, Config: cfg, Now: opts.Now,
		Channels:       opts.Channels,
		channelRuntime: newChannelRuntime(opts.Channels),
		channelModes:   channelModes,
		instanceID:     id.New("inst"),
		Embedder:       opts.Embedder, LLMEnabled: opts.LLMEnabled,
		ToolLoop:    toolLoop,
		WatchSource: opts.WatchSource,
		watch: newWatchRuntime(WatchStatus{
			Enabled: cfg.Watch.Enabled, AutoStart: cfg.Watch.AutoStart,
			State: "starting", Modalities: "test",
			LastError: func() string {
				if opts.WatchSource == nil {
					return "未注入测试感知源"
				}
				return ""
			}(),
		}),
		warmDone:    make(chan struct{}),
		startedDone: make(chan struct{}),
	}
	a.configureSilenceSubmit()
	appRef.Store(a)
	if err := a.initJobs(); err != nil {
		return nil, err
	}
	if err := a.startPlugins(ctx, nil); err != nil {
		_ = a.Close(ctx)
		return nil, err
	}
	return a, nil
}

func demoPersona() persona.Pack {
	contexts := map[string]string{}
	for _, key := range persona.ContextKeys() {
		contexts[key] = "短句、自然、不编事实。"
	}
	return persona.Pack{
		Meta: persona.Meta{Name: "demo", Version: "v1", Channels: persona.ContextKeys()},
		Soul: "你是一条记事的鱼。", Rules: "事实高于人格；私密不外泄；不知道就说不知道。",
		Samples: "嗯，我在。", Contexts: contexts,
	}
}

type lateSink struct {
	mu   sync.RWMutex
	pool *worker.Pool
}

func (s *lateSink) set(pool *worker.Pool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pool = pool
}

func (s *lateSink) Submit(ctx context.Context, op attention.Opportunity, sc scene.Scene) error {
	s.mu.RLock()
	pool := s.pool
	s.mu.RUnlock()
	if pool == nil {
		return errors.New("worker pool 尚未装配")
	}
	return pool.Submit(ctx, op, sc)
}

type lateIngestor struct{ manager *room.Manager }

func (i *lateIngestor) Ingest(ctx context.Context, e event.Event) (event.AppendResult, error) {
	return i.manager.Ingest(ctx, e)
}

var _ memory.Repository = (*inmem.MemoryStore)(nil)
var _ reasoner.Reasoner = (*llm.Fake)(nil)
