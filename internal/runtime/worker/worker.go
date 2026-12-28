// Package worker 按回复机会并发生成，提交动作账本；同用户串行、跨用户并行。
package worker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/toolruntime"
	"go.uber.org/zap"
)

// Deps 是 worker pool 依赖。
type Deps struct {
	Temporal              toolruntime.TemporalRuntime
	Persona               persona.Pack
	Compiler              *corecontext.Compiler
	Contexts              corecontext.Store
	Events                event.Log
	Perception            perception.Store
	MessageImages         MessageImageReader
	Attention             attention.Store
	Dispatcher            *action.Dispatcher
	Ingest                event.Ingestor
	Reasoner              reasoner.Reasoner
	StrongReasoner        reasoner.Reasoner
	SelfID                string
	ChannelSelfIDs        map[event.Channel]string
	SelfName              string
	OwnerIDs              []string
	Workers               int
	Queue                 int
	MaxLiveRunes          int
	MaxDeepRunes          int
	MaxReplyTokens        int
	MaxPrivateReplyTokens int
	ReplyTemperature      float64
	LockIdleTTL           time.Duration
	MaxAttempts           int
	RetryBase             time.Duration
	Metrics               *obs.Metrics
	Usage                 *obs.UsageRecorder
	DefaultModel          string
	ProviderScope         string
	StrongModel           string
	StrongProviderScope   string
	Logger                *zap.Logger
	Now                   func() time.Time
	ToolLoop              *toolruntime.Loop
	QQFastToolLoop        *toolruntime.Loop
	FastToolLoop          *toolruntime.Loop
	StrongToolLoop        *toolruntime.Loop
	AllowReply            func() bool
	CheckChannelReply     func(ctx context.Context, op attention.Opportunity, source *event.Event, now time.Time) (bool, string)
	AllowSelectedDM       func(context.Context, event.Event) bool
	CheckLiveProactive    func(op attention.Opportunity) (bool, string)
	ClaimInboundReply     func(ctx context.Context, eventID string, now time.Time) (bool, error)
	ReleaseInboundReply   func(ctx context.Context, eventID, nextStatus, reasonCode, reasonDetail string, now time.Time)
	OnInboundReplied      func(ctx context.Context, eventID, actionID string, now time.Time)
	OnInboundUnknown      func(ctx context.Context, eventID, actionID, reasonDetail string, now time.Time)
}

// ErrBusy 表示有界生成队列已满，机会应留待下一 tick。
var ErrBusy = errors.New("生成队列已满")

// Pool 是生成 worker 池。
type Pool struct {
	deps      Deps
	jobs      chan job
	mu        sync.Mutex
	locks     map[string]*userLock
	lockTTL   time.Duration
	inflight  atomic.Int64
	pending   atomic.Int64
	closed    chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

type job struct {
	opportunity attention.Opportunity
	scene       scene.Scene
	barrier     chan error
	submittedAt time.Time
}

type userLock struct {
	mu        sync.Mutex
	refs      int
	idleSince time.Time
}

// New 构造并启动 worker pool。
func New(ctx context.Context, deps Deps) (*Pool, error) {
	if deps.Compiler == nil || deps.Contexts == nil || deps.Events == nil || deps.Attention == nil ||
		deps.Dispatcher == nil || deps.Ingest == nil || deps.Reasoner == nil {
		return nil, errors.New("worker 依赖不完整")
	}
	if deps.Workers <= 0 {
		deps.Workers = 4
	}
	if deps.Queue <= 0 {
		deps.Queue = 256
	}
	if deps.MaxLiveRunes <= 0 {
		deps.MaxLiveRunes = 40
	}
	if deps.MaxDeepRunes <= 0 {
		deps.MaxDeepRunes = 500
	}
	if deps.MaxReplyTokens <= 0 {
		deps.MaxReplyTokens = 300
	}
	if deps.MaxPrivateReplyTokens <= 0 {
		deps.MaxPrivateReplyTokens = max(1024, deps.MaxReplyTokens)
	} else if deps.MaxPrivateReplyTokens < deps.MaxReplyTokens {
		deps.MaxPrivateReplyTokens = deps.MaxReplyTokens
	}
	if deps.Metrics == nil {
		deps.Metrics = obs.NewMetrics(0)
	}
	if deps.Logger == nil {
		deps.Logger = zap.NewNop()
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.LockIdleTTL <= 0 {
		deps.LockIdleTTL = 15 * time.Minute
	}
	if deps.MaxAttempts <= 0 {
		deps.MaxAttempts = 6
	}
	if deps.RetryBase <= 0 {
		deps.RetryBase = 2 * time.Second
	}
	p := &Pool{
		deps: deps, jobs: make(chan job, deps.Queue), locks: map[string]*userLock{},
		lockTTL: deps.LockIdleTTL, closed: make(chan struct{}),
	}
	for i := 0; i < deps.Workers; i++ {
		p.wg.Add(1)
		go p.run(ctx)
	}
	p.wg.Add(1)
	go p.janitor(ctx)
	return p, nil
}

// Submit 提交一个机会；队列满时明确返回 ErrBusy。
func (p *Pool) Submit(ctx context.Context, op attention.Opportunity, sc scene.Scene) error {
	if ctx == nil {
		return errors.New("ctx 不能为 nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-p.closed:
		return errors.New("worker pool 已关闭")
	default:
	}
	p.pending.Add(1)
	select {
	case p.jobs <- job{opportunity: op, scene: sc, submittedAt: p.deps.Now()}:
		p.deps.Metrics.SetQueueDepth(len(p.jobs))
		return nil
	default:
		p.pending.Add(-1)
		return ErrBusy
	}
}

// Wait 等待此前提交的任务全部处理完；用于测试与优雅退出。
func (p *Pool) Wait(ctx context.Context) error {
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		if p.pending.Load() == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.closed:
			return errors.New("worker pool 已关闭")
		case <-ticker.C:
		}
	}
}

// Close 停止接收新任务并等待 worker 退出。
func (p *Pool) Close() {
	p.closeOnce.Do(func() {
		close(p.closed)
		p.wg.Wait()
	})
}

// Inflight 返回正在生成的任务数。
func (p *Pool) Inflight() int64 { return p.inflight.Load() }

// QueueDepth 返回队列深度。
func (p *Pool) QueueDepth() int { return len(p.jobs) }

func (p *Pool) run(ctx context.Context) {
	defer p.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.closed:
			return
		case j := <-p.jobs:
			if j.barrier != nil {
				j.barrier <- nil
				continue
			}
			p.processSafely(ctx, j)
			p.deps.Metrics.SetQueueDepth(len(p.jobs))
		}
	}
}

func (p *Pool) processSafely(ctx context.Context, j job) {
	defer p.pending.Add(-1)
	defer func() {
		if recovered := recover(); recovered != nil {
			p.deps.Metrics.IncFailed()
			p.retry(context.WithoutCancel(ctx), j.opportunity, "panic", time.Time{})
			p.deps.Logger.Error("生成任务 panic，已隔离", zap.String("opportunity_id", j.opportunity.ID))
		}
	}()
	p.process(ctx, j)
}

func (p *Pool) process(ctx context.Context, j job) {
	p.inflight.Add(1)
	defer p.inflight.Add(-1)
	defer func() {
		if !j.submittedAt.IsZero() {
			if elapsed := p.deps.Now().Sub(j.submittedAt); elapsed >= 0 {
				p.deps.Metrics.Observe("reply_end_to_end", elapsed)
			}
		}
	}()
	key := j.opportunity.AddresseeID
	if key == "" {
		key = j.opportunity.ThreadID
	}
	lock := p.acquireUserLock(key)
	lock.mu.Lock()
	defer func() {
		lock.mu.Unlock()
		p.releaseUserLock(lock)
	}()

	start := p.deps.Now().UTC()
	expiration := ""
	var boundSource *event.Event
	if len(j.opportunity.EventIDs) > 0 && p.deps.Events != nil {
		boundID := j.opportunity.EventIDs[len(j.opportunity.EventIDs)-1]
		source, err := p.deps.Events.Get(ctx, boundID)
		if err == nil {
			boundSource = &source
		} else if !errors.Is(err, event.ErrNotFound) && j.opportunity.Channel == event.ChannelDM {
			p.fail(ctx, j, "dm_source_lookup_failed", true, time.Time{})
			return
		}
	}
	if p.deps.AllowReply != nil && !p.deps.AllowReply() {
		expiration = "global_paused_before_context"
	} else if j.opportunity.Kind == attention.KindLiveRoom && p.deps.CheckLiveProactive != nil {
		if ok, reason := p.deps.CheckLiveProactive(j.opportunity); !ok {
			expiration = reason
			if expiration == "" {
				expiration = "live_room_proactive_disabled"
			}
		}
	}
	if expiration == "" && p.deps.CheckChannelReply != nil {
		if ok, reason := p.deps.CheckChannelReply(ctx, j.opportunity, boundSource, start); !ok {
			expiration = reason
			if expiration == "" {
				expiration = "channel_mode_blocked"
			}
		}
	}
	isOfflineResumedDM := false
	selectedDM := false
	if j.opportunity.Channel == event.ChannelDM && boundSource != nil {
		if prov, ok := event.ParseDMProvenance(*boundSource); ok && prov.OfflineResumed == "true" && prov.RemoteReplied == "false" {
			isOfflineResumedDM = true
		}
		if expiration == "" && p.deps.AllowSelectedDM != nil {
			selectedDM = p.deps.AllowSelectedDM(ctx, *boundSource)
		}
	}
	if expiration != "" {
		// 已由全局暂停或通道模式门禁拦截
	} else if j.opportunity.ExpiredAt(start) {
		expiration = attention.ExpiredBeforeContext
	} else if !isOfflineResumedDM && !selectedDM && j.opportunity.StaleDMAt(start) {
		expiration = attention.StaleDMBeforeContext
	} else if j.opportunity.Channel == event.ChannelDM {
		if len(j.opportunity.EventIDs) == 0 {
			expiration = "dm_ineligible_before_context:dm_missing_reply_to"
		} else if boundSource == nil {
			expiration = "dm_ineligible_before_context:dm_source_unavailable"
		} else if ok, reason := event.CheckDMReplyEligibility(*boundSource, start, attention.DMReplyWindow); !ok && !selectedDM {
			if reason == "stale_dm" {
				expiration = attention.StaleDMBeforeContext
			} else {
				expiration = "dm_ineligible_before_context:" + reason
			}
		}
	}
	if expiration != "" {
		if err := p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusExpired, expiration); err != nil {
			p.deps.Logger.Error("保存机会过期状态失败", zap.String("opportunity_id", j.opportunity.ID))
			p.retry(ctx, j.opportunity, "opportunity_expire_failed", time.Time{})
			return
		}
		p.recordNonDelivery("pre_context", expiration, &j.opportunity, "")
		return
	}
	// 多端共享同一处理账本时，生成前原子抢占入站租约，防止两端为同一条私信或评论同时生成或发送。
	claimedEventID := ""
	claimSettled := false
	if boundSource != nil && (j.opportunity.Channel == event.ChannelDM || j.opportunity.Channel == event.ChannelComment) && p.deps.ClaimInboundReply != nil {
		claimed, err := p.deps.ClaimInboundReply(ctx, boundSource.ID, start)
		if err != nil {
			var busy *channel.InboundClaimBusy
			if errors.As(err, &busy) {
				p.retry(ctx, j.opportunity, "inbound_claim_busy", busy.RetryAt)
			} else {
				p.fail(ctx, j, "inbound_claim_failed", true, time.Time{})
			}
			return
		}
		if !claimed {
			_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusCompleted, "inbound_already_claimed_or_handled")
			p.recordNonDelivery("inbound_claim", "inbound_already_claimed_or_handled", &j.opportunity, "")
			return
		}
		claimedEventID = boundSource.ID
		defer func() {
			if claimedEventID != "" && !claimSettled && p.deps.ReleaseInboundReply != nil {
				p.deps.ReleaseInboundReply(context.WithoutCancel(ctx), claimedEventID, "pending_reply", "", "", p.deps.Now().UTC())
			}
		}()
	}
	_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusClaimed)
	// 接管可能沿用原 Attempts，快照标识独立于机会状态和进程生命周期。
	snapshotID := "ctx-" + rand.Text()
	sc := j.scene
	audience := event.Audience{
		Channel: j.opportunity.Channel, ThreadID: j.opportunity.ThreadID,
		ActorID: j.opportunity.AddresseeID,
		Private: j.opportunity.Channel == event.ChannelDM || sc.Kind == scene.KindDM || isPrivateQQThread(j.opportunity.Channel, j.opportunity.ThreadID, sc.Kind),
	}
	isPrivateChat := audience.Private || (boundSource != nil && boundSource.Private())
	replyMaxTokens := p.replyMaxTokens(isPrivateChat)
	route := SelectRouteTier(j.opportunity, sc.Kind, audience.Private)
	activeRT := p.runtimeForTier(route.Tier)
	if j.opportunity.Channel == event.ChannelQQ && route.Tier == toolruntime.TierFast && p.deps.QQFastToolLoop != nil {
		activeRT.toolLoop = p.deps.QQFastToolLoop
	}
	selfID := p.selfIDFor(j.opportunity.Channel)
	req := corecontext.Request{
		SnapshotID: snapshotID, ThreadID: j.opportunity.ThreadID, EventSeq: sc.LastSeq,
		Scene: sc, Audience: audience, SelfID: selfID, SelfNames: []string{p.deps.SelfName},
		OwnerIDs: append([]string(nil), p.deps.OwnerIDs...),
		Opportunity: &corecontext.Opportunity{
			ID: j.opportunity.ID, AddresseeID: j.opportunity.AddresseeID,
			AddresseeName: j.opportunity.AddresseeName, Topic: j.opportunity.Topic,
			EventIDs: j.opportunity.EventIDs, Salience: j.opportunity.Salience,
			Mode: j.opportunity.Mode, Reason: j.opportunity.Reason, Deadline: j.opportunity.Deadline,
			MergeReason: j.opportunity.MergeReason, Triggers: triggerProjection(j.opportunity.Triggers),
		},
		Now: start,
	}
	useTools := p.useToolsForRoute(j.opportunity, route, activeRT.toolLoop)
	if useTools {
		req.ToolSchemas = activeRT.toolLoop.SchemaText()
	}
	req.MessageImages = p.describeBoundImages(ctx, boundSource, audience, j.opportunity.ID)
	compileCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	// 路由取真实场景，历史读取另外核验账号。旧记忆与档案提供者也必须默认拒绝。
	if req.Audience.Private {
		req.PrivateMemoryAuthorized = qqHistoryAllowed(compileCtx, p.deps.Temporal, req)
	}
	if j.opportunity.Kind == attention.KindLiveRoom {
		var evidence []perception.Observation
		var err error
		if p.deps.Perception != nil && j.opportunity.ObservationID != "" {
			evidence, err = p.deps.Perception.PublicVisualObservations(compileCtx, perception.VisualQuery{
				ThreadID: j.opportunity.ThreadID, ID: j.opportunity.ObservationID, Limit: 1,
				Since: j.opportunity.CreatedAt.Add(-attention.LiveEvidenceWindow), Until: j.opportunity.CreatedAt,
			})
		}
		if err != nil || len(evidence) == 0 {
			cancel()
			p.fail(ctx, j, "visual_evidence_unavailable", true, time.Time{})
			return
		}
		req.Perception = evidence
	}
	trace, writeErr := toolruntime.ExecuteExplicit(compileCtx, p.deps.Temporal, p.deps.Events, req)
	req.ToolEvidence = toolEvidence(trace)
	if writeErr != nil {
		req.ToolEvidence = []corecontext.ToolEvidence{{Tool: "temporal", Summary: "写入未确认，不能宣称成功。"}}
	}
	snapshot, err := p.deps.Compiler.Compile(compileCtx, req)
	cancel()
	p.deps.Metrics.Observe("context_compile", p.deps.Now().UTC().Sub(start))
	if err != nil {
		p.fail(ctx, j, "context_failed", true, time.Time{})
		p.deps.Logger.Error("上下文编译失败", zap.String("action", "context_failed"), zap.String("thread_id", j.opportunity.ThreadID))
		return
	}
	if j.opportunity.Kind == attention.KindLiveRoom &&
		(len(snapshot.Perception) != 1 || snapshot.Perception[0].ID != j.opportunity.ObservationID) {
		p.fail(ctx, j, "visual_evidence_not_compiled", true, time.Time{})
		return
	}
	for _, section := range snapshot.Budget.Sections {
		if section.Section == corecontext.SectionPersona && section.Truncated {
			p.deps.Logger.Warn("人格提示被上下文预算裁剪", zap.Bool("persona.truncated", true))
		}
	}
	if err := p.saveSnapshot(ctx, snapshot); err != nil {
		p.fail(ctx, j, "snapshot_save_failed", true, time.Time{})
		return
	}
	var evidence []corecontext.ToolEvidence
	text := ""
	degradedToFast := false
	toolCalls := 0
	effectiveToolCalls := 0
	noProgressTripped := false
	recordTurn := func() {
		p.deps.Metrics.RecordRoutingTurn(obs.RoutingTurnOutcome{
			Tier:           string(route.Tier),
			Latency:        p.deps.Now().UTC().Sub(start),
			ToolsTriggered: toolCalls > 0,
			ToolCalls:      toolCalls,
			ToolEffective:  effectiveToolCalls,
			NoProgressTrip: noProgressTripped,
			Degraded:       degradedToFast,
		})
	}
	if useTools {
		// 若预算不足，JSON 回退仍需原有的简版工具清单。
		if !slices.ContainsFunc(snapshot.Budget.Sections, func(s corecontext.BudgetSection) bool {
			return s.Section == corecontext.SectionToolSchemas && s.Included
		}) {
			req.ToolSchemas = ""
		}
		toolStart := p.deps.Now().UTC()
		toolResult := activeRT.toolLoop.Run(ctx, toolruntime.Request{
			System: p.deps.Persona.SystemPrompt(), Context: snapshot.Rendered,
			Question: replyQuestion(j.opportunity, isPrivateChat), TraceID: j.opportunity.ID, ContextID: snapshot.ID,
			Tier: route.Tier, MaxSteps: route.MaxSteps, MaxTokens: replyMaxTokens,
			PromptPlan: snapshot.PromptPlan,
			Scope: toolruntime.Scope{
				ContextRequest: req, ThreadID: j.opportunity.ThreadID,
				ActorID: j.opportunity.AddresseeID, SelfID: selfID, Topic: j.opportunity.Topic,
			},
		})
		p.deps.Metrics.Observe("tool_loop", p.deps.Now().UTC().Sub(toolStart))
		if !activeRT.toolLoop.HasUsageCallback() {
			p.recordToolStepsWith(ctx, toolResult.StepUsages, activeRT.model, activeRT.providerScope)
		}
		toolCalls = toolResult.ToolCalls
		effectiveToolCalls = toolResult.EffectiveToolCalls
		noProgressTripped = toolResult.NoProgressTripped
		if route.Tier == toolruntime.TierFast && toolResult.Reason == "upstream_failure" {
			code, retryable := classifyReasonerFailure(toolResult.LastErr)
			recordTurn()
			p.fail(ctx, j, code, retryable, time.Time{})
			return
		}
		if (j.opportunity.Channel != event.ChannelLive && !isPrivateChat) || !toolResult.TextTruncated {
			text = toolResult.Text
		}
		if route.Tier == toolruntime.TierStrong && strings.TrimSpace(text) == "" && ShouldDegradeStrongToFast(toolResult.LastErr) {
			degradedToFast = true
		}
		trace = append(trace, toolResult.Evidence...)
		evidence = toolEvidence(trace)
		if len(evidence) > 0 {
			finalReq := req
			finalReq.SnapshotID = snapshotID + "-final"
			finalReq.ToolEvidence = evidence
			finalCtx, finalCancel := context.WithTimeout(ctx, 10*time.Second)
			finalSnapshot, compileErr := p.deps.Compiler.Compile(finalCtx, finalReq)
			finalCancel()
			if compileErr != nil {
				recordTurn()
				p.fail(ctx, j, "final_context_failed", true, time.Time{})
				return
			}
			if err := p.saveSnapshot(ctx, finalSnapshot); err != nil {
				recordTurn()
				p.fail(ctx, j, "final_snapshot_save_failed", true, time.Time{})
				return
			}
			snapshot = finalSnapshot
		}
	}
	if strings.TrimSpace(text) == "" {
		maxTokens := replyMaxTokens
		genRT := activeRT
		if degradedToFast {
			genRT = p.runtimeForTier(toolruntime.TierFast)
		}
		purpose := purposeForReply(route.Tier, degradedToFast)
		genReq := buildReplyReasonerRequest(
			p.deps.Persona.SystemPrompt(),
			snapshot,
			j.opportunity,
			maxTokens,
			p.deps.MaxLiveRunes, isPrivateChat,
			p.replyTemperature(),
			map[string]string{"tier": string(route.Tier), "usage_purpose": purpose},
		)
		generateStart := p.deps.Now().UTC()
		generateCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		resp, err := genRT.reasoner.Generate(generateCtx, genReq)
		cancel()
		nowAfter := p.deps.Now().UTC()
		p.deps.Metrics.Observe("generate", nowAfter.Sub(start))
		p.recordReasonerUsageWith(ctx, purpose, j.opportunity.ID, snapshot.ID, genRT.model, genRT.providerScope, resp, err, nowAfter.Sub(generateStart))
		if err != nil && route.Tier == toolruntime.TierStrong && !degradedToFast && ShouldDegradeStrongToFast(err) {
			degradedToFast = true
			fastRT := p.runtimeForTier(toolruntime.TierFast)
			fallbackPurpose := purposeForReply(route.Tier, true)
			fallbackReq := buildReplyReasonerRequest(
				p.deps.Persona.SystemPrompt(),
				snapshot,
				j.opportunity,
				maxTokens,
				p.deps.MaxLiveRunes, isPrivateChat,
				p.replyTemperature(),
				map[string]string{"tier": string(toolruntime.TierFast), "degraded_from": string(route.Tier), "usage_purpose": fallbackPurpose},
			)
			fallbackStart := p.deps.Now().UTC()
			fallbackCtx, fallbackCancel := context.WithTimeout(ctx, 45*time.Second)
			resp, err = fastRT.reasoner.Generate(fallbackCtx, fallbackReq)
			fallbackCancel()
			nowFallback := p.deps.Now().UTC()
			p.deps.Metrics.Observe("generate", nowFallback.Sub(start))
			p.recordReasonerUsageWith(ctx, fallbackPurpose, j.opportunity.ID, snapshot.ID, fastRT.model, fastRT.providerScope, resp, err, nowFallback.Sub(fallbackStart))
		}
		if err != nil {
			recordTurn()
			code, retryable := classifyReasonerFailure(err)
			p.fail(ctx, j, code, retryable, time.Time{})
			p.deps.Logger.Error("模型生成失败", zap.String("action", "generate_failed"), zap.String("opportunity_id", j.opportunity.ID))
			return
		}
		if reasoner.OutputTruncated(resp.FinishReason, resp.EffectiveUsage(), maxTokens) {
			if j.opportunity.Channel == event.ChannelLive {
				recordTurn()
				p.fail(ctx, j, "live_reply_truncated", j.opportunity.Attempts == 0, time.Time{})
				return
			}
			if isPrivateChat {
				recordTurn()
				p.fail(ctx, j, "private_reply_truncated", j.opportunity.Attempts == 0, time.Time{})
				return
			}
		}
		text = resp.Text
	}
	recordTurn()
	rawText := text
	switch {
	case j.opportunity.Channel == event.ChannelLive:
		text = fitLiveReply(text, p.deps.MaxLiveRunes)
	case isPrivateChat:
		text = normalizeReply(text)
		if utf8.RuneCountInString(text) > p.deps.MaxDeepRunes {
			p.fail(ctx, j, "private_reply_truncated", j.opportunity.Attempts == 0, time.Time{})
			return
		}
		if strings.Contains(text, "\x00") {
			text = ""
		}
	default:
		text = sanitizeReply(text, p.deps.MaxDeepRunes)
	}
	if text == "" {
		code := "empty_reply"
		if strings.TrimSpace(rawText) != "" {
			code = "invalid_reply_text"
		}
		p.fail(ctx, j, code, true, time.Time{})
		return
	}
	roomReply := j.opportunity.Kind == attention.KindLiveRoom
	if roomReply && p.deps.CheckLiveProactive != nil {
		if ok, reason := p.deps.CheckLiveProactive(j.opportunity); !ok {
			if reason == "" {
				reason = "live_room_proactive_disabled"
			}
			if err := p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusExpired, reason); err != nil {
				p.deps.Logger.Error("保存主动接话关闭过期状态失败", zap.String("opportunity_id", j.opportunity.ID))
			}
			p.recordNonDelivery("pre_submit", reason, &j.opportunity, "")
			return
		}
	}
	review := snapshot
	if img := req.MessageImages; img != nil && img.Read > 0 {
		review.ToolEvidence = append(slices.Clone(snapshot.ToolEvidence), corecontext.ToolEvidence{Tool: "message_image", SourceID: img.EventID, Summary: img.Description})
	}
	text = p.reflectReply(ctx, review, j.opportunity, isPrivateChat, text, len(evidence) > 0 || (!roomReply && len(j.opportunity.EventIDs) > 1))
	text = toolruntime.VerifyCommitmentReply(text, req.SnapshotID, trace)
	replyTo := ""
	actionKey := "reply:" + j.opportunity.ThreadID + ":" + strings.Join(j.opportunity.EventIDs, ",")
	var metadata json.RawMessage
	if roomReply {
		actionKey = "reply:" + j.opportunity.ID
		var err error
		metadata, err = json.Marshal(action.LiveRoomReplyMetadata{OpportunityCreatedAt: j.opportunity.CreatedAt})
		if err != nil {
			p.fail(ctx, j, "live_room_proactive_metadata_invalid", false, time.Time{})
			return
		}
	} else if len(j.opportunity.EventIDs) > 0 {
		replyTo = j.opportunity.EventIDs[len(j.opportunity.EventIDs)-1]
	}
	if replyTo != "" {
		if source, err := p.deps.Events.Get(ctx, replyTo); err == nil {
			if len(source.Payload) > 0 {
				metadata = append(json.RawMessage(nil), source.Payload...)
			}
			if j.opportunity.Channel == event.ChannelDM {
				if dmKey, ok := event.DMReplyIdempotencyKey(source); ok {
					actionKey = dmKey
				}
			} else if j.opportunity.Channel == event.ChannelComment {
				if commentKey, ok := event.CommentReplyIdempotencyKey(source, selfID); ok {
					actionKey = commentKey
				}
			}
		}
	}
	evidenceEvents := j.opportunity.EventIDs
	if len(evidenceEvents) > action.MaxEvidenceEvents {
		evidenceEvents = evidenceEvents[len(evidenceEvents)-action.MaxEvidenceEvents:]
	}
	proposal := action.Proposal{
		IdempotencyKey: actionKey,
		ThreadID:       j.opportunity.ThreadID,
		Channel:        j.opportunity.Channel, OpportunityID: j.opportunity.ID, ActorID: selfID,
		AddresseeID: j.opportunity.AddresseeID, ReplyToEventID: replyTo, Text: text,
		Mode: j.opportunity.Mode, ContextSnapshotID: snapshot.ID,
		EvidenceEventIDs: append([]string(nil), evidenceEvents...), Metadata: metadata,
	}
	p.deps.Metrics.IncProposed()
	act, err := p.deps.Dispatcher.Submit(ctx, proposal)
	if err != nil {
		if act.ID == "" {
			p.fail(ctx, j, "action_failed", true, time.Time{})
			return
		}
		p.deps.Metrics.IncFailed()
		p.deps.Logger.Error("投递账本写入失败", zap.String("action_id", act.ID),
			zap.String("status", string(act.Status)), zap.String("opportunity_id", j.opportunity.ID), zap.Error(err))
	}
	switch act.Status {
	case action.StatusAcked:
		p.deps.Metrics.IncAcked()
		if claimedEventID != "" && p.deps.OnInboundReplied != nil {
			p.deps.OnInboundReplied(ctx, claimedEventID, act.ID, p.deps.Now().UTC())
			claimSettled = true
		}
		if err := p.recordAcked(ctx, act, j.opportunity.ID); err != nil {
			p.deps.Metrics.IncFailed()
			p.deps.Logger.Error("确认动作待补账", zap.String("action_id", act.ID),
				zap.String("opportunity_id", j.opportunity.ID), zap.Error(err))
		}
	case action.StatusWaitingApproval:
		p.deps.Metrics.IncApproval()
		approvalCode := "waiting_approval"
		if policyCode := strings.TrimSpace(act.PolicyCode); policyCode != "" {
			approvalCode = "waiting_approval:" + policyCode
		}
		if claimedEventID != "" && p.deps.ReleaseInboundReply != nil {
			p.deps.ReleaseInboundReply(ctx, claimedEventID, "pending_reply", "waiting_approval", "已生成草稿等待审批（action="+act.ID+"）", p.deps.Now().UTC())
			claimSettled = true
		}
		_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusClaimed, approvalCode)
		p.recordNonDelivery("policy_approval", approvalCode, &j.opportunity, act.ID)
	case action.StatusRetryWait:
		next := time.Time{}
		if act.NextRetryAt != nil {
			next = *act.NextRetryAt
		}
		code := actionNonDeliveryCode(act, "action_retry")
		if claimedEventID != "" && p.deps.ReleaseInboundReply != nil {
			p.deps.ReleaseInboundReply(ctx, claimedEventID, "pending_reply", code, "发送失败等待重试（"+code+"）", p.deps.Now().UTC())
			claimSettled = true
		}
		p.fail(ctx, j, code, true, next)
	case action.StatusUnknown, action.StatusSending:
		p.deps.Metrics.IncFailed()
		code := actionNonDeliveryCode(act, "delivery_unknown")
		if claimedEventID != "" && p.deps.OnInboundUnknown != nil {
			p.deps.OnInboundUnknown(ctx, claimedEventID, act.ID, "发送结果未知，禁止自动重试，已转入待核对（action="+act.ID+"）", p.deps.Now().UTC())
			claimSettled = true
		}
		_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusDead, code)
		p.deps.Metrics.IncDead()
		p.recordNonDelivery("delivery", code, &j.opportunity, act.ID)
	case action.StatusDead, action.StatusRejected:
		p.deps.Metrics.IncFailed()
		stage := "delivery"
		fallback := "action_dead"
		if act.Status == action.StatusRejected {
			stage = "policy_rejected"
			fallback = "policy_rejected"
		}
		code := actionNonDeliveryCode(act, fallback)
		if claimedEventID != "" && p.deps.ReleaseInboundReply != nil {
			if code != "dm_already_replied" && code != "comment_already_replied" && code != "inbound_manual_replied" && code != "inbound_already_replied" {
				p.deps.ReleaseInboundReply(ctx, claimedEventID, "needs_review", code, "动作终止未发出（"+code+"），留在面板待核对", p.deps.Now().UTC())
			}
			claimSettled = true
		}
		_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusDead, code)
		p.deps.Metrics.IncDead()
		p.recordNonDelivery(stage, code, &j.opportunity, act.ID)
	}
}

func (p *Pool) saveSnapshot(ctx context.Context, snapshot corecontext.Snapshot) error {
	saveCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return p.deps.Contexts.SaveSnapshot(saveCtx, snapshot)
}

func (p *Pool) recordNonDelivery(stage, code string, op *attention.Opportunity, actionID string) {
	if op == nil {
		return
	}
	if p.deps.Metrics != nil {
		p.deps.Metrics.RecordNonDelivery(obs.NonDeliveryEvent{
			Stage:         stage,
			Reason:        code,
			Channel:       string(op.Channel),
			ThreadID:      op.ThreadID,
			OpportunityID: op.ID,
			ActionID:      actionID,
			At:            p.deps.Now().UTC(),
		})
	}
	if p.deps.Logger != nil {
		fields := []zap.Field{
			zap.String("stage", stage),
			zap.String("reason_code", code),
			zap.String("channel", string(op.Channel)),
		}
		if actionID != "" {
			fields = append(fields, zap.String("action_id", actionID))
		}
		p.deps.Logger.Warn("回复机会未发送", fields...)
	}
}

func (p *Pool) fail(ctx context.Context, j job, code string, retryable bool, next time.Time) {
	p.deps.Metrics.IncFailed()
	if retryable {
		p.retryOnly(ctx, j.opportunity, code, next)
	} else {
		_ = p.deps.Attention.MarkOpportunity(ctx, j.opportunity.ID, attention.StatusDead, code)
		p.deps.Metrics.IncDead()
	}
	p.recordNonDelivery("worker", code, &j.opportunity, "")
}

func (p *Pool) retry(ctx context.Context, op attention.Opportunity, code string, next time.Time) {
	p.retryOnly(ctx, op, code, next)
	p.recordNonDelivery("worker", code, &op, "")
}

func (p *Pool) retryOnly(ctx context.Context, op attention.Opportunity, code string, next time.Time) {
	if op.Attempts+1 >= p.deps.MaxAttempts {
		_ = p.deps.Attention.MarkOpportunity(ctx, op.ID, attention.StatusDead, code)
		p.deps.Metrics.IncDead()
		return
	}
	if next.IsZero() {
		next = p.deps.Now().UTC().Add(retryDelay(p.deps.RetryBase, op.Attempts+1))
	}
	_, _ = p.deps.Attention.RetryOpportunity(ctx, op.ID, code, next)
	p.deps.Metrics.IncRetry()
}

func retryDelay(base time.Duration, attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := base * time.Duration(1<<min(attempt-1, 6))
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	return delay
}

func classifyReasonerFailure(err error) (string, bool) {
	if errors.Is(err, reasoner.ErrNoOutput) {
		return "empty_reply", true
	}
	var modelErr *reasoner.Error
	if errors.As(err, &modelErr) {
		if modelErr.Code == "empty_output" || modelErr.Code == "no_choices" {
			return "empty_reply", true
		}
		if modelErr.Retryable {
			return "llm_retryable", true
		}
		return "llm_permanent", false
	}
	return "generate_failed", true
}

func actionNonDeliveryCode(act action.Action, fallback string) string {
	if code := strings.TrimSpace(act.LastError); code != "" {
		return code
	}
	if code := strings.TrimSpace(act.FailureCode); code != "" {
		return code
	}
	if code := strings.TrimSpace(act.PolicyCode); code != "" {
		return code
	}
	if fallback != "" {
		return fallback
	}
	return "action_retry"
}

func (p *Pool) recordAcked(ctx context.Context, act action.Action, opportunityID string) error {
	e, ok := act.AckedEvent(p.deps.SelfName)
	if !ok {
		return action.ErrInvalidTransition
	}
	if _, err := p.deps.Ingest.Ingest(ctx, e); err != nil {
		return &action.RecordError{ActionID: act.ID, Step: "action-acked", Err: err}
	}
	if err := p.deps.Attention.MarkOpportunity(ctx, opportunityID, attention.StatusCompleted); err != nil {
		return &action.RecordError{ActionID: act.ID, Step: "reply_opportunity", Err: err}
	}
	return nil
}

func (p *Pool) acquireUserLock(key string) *userLock {
	p.mu.Lock()
	defer p.mu.Unlock()
	lock := p.locks[key]
	if lock == nil {
		lock = &userLock{}
		p.locks[key] = lock
	}
	lock.refs++
	lock.idleSince = p.deps.Now().UTC()
	return lock
}

func (p *Pool) releaseUserLock(lock *userLock) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if lock.refs > 0 {
		lock.refs--
	}
	lock.idleSince = p.deps.Now().UTC()
	p.sweepLocksLocked(lock.idleSince)
}

func (p *Pool) janitor(ctx context.Context) {
	defer p.wg.Done()
	interval := p.lockTTL / 2
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	if interval > time.Minute {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.closed:
			return
		case <-ticker.C:
			p.mu.Lock()
			p.sweepLocksLocked(p.deps.Now().UTC())
			p.mu.Unlock()
		}
	}
}

func (p *Pool) sweepLocksLocked(now time.Time) {
	for key, lock := range p.locks {
		if lock.refs != 0 {
			continue
		}
		if now.Sub(lock.idleSince) < p.lockTTL {
			continue
		}
		delete(p.locks, key)
	}
}

// LockCount 返回当前驻留的用户锁数量，用于验证长期运行时有界。
func (p *Pool) LockCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.locks)
}

func (p *Pool) selfIDFor(ch event.Channel) string {
	if p != nil && p.deps.ChannelSelfIDs != nil {
		if id := strings.TrimSpace(p.deps.ChannelSelfIDs[ch]); id != "" {
			return id
		}
	}
	if p == nil {
		return ""
	}
	return p.deps.SelfID
}

func (p *Pool) replyTemperature() float64 {
	if p != nil && p.deps.ReplyTemperature > 0 {
		return p.deps.ReplyTemperature
	}
	return 0.8
}
