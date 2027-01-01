// Package worker 按回复机会并发生成，提交动作账本；同用户串行、跨用户并行。
package worker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/toolruntime"
	"go.uber.org/zap"
)

// Deps 是 worker pool 依赖。
type Deps struct {
	// 只在已认领的当前受众事件上执行。直出仍由 submitDraft 提交动作提案。
	PluginTurn func(context.Context, event.Event, event.Audience) (direct, fact string, silent bool)
	// OnBillingError 在装配时注入，同一池内串行通知，回调应快速返回。
	OnBillingError          func(statusCode int, err error)
	OwnerIDsFor             func(event.Channel) []string
	SelfState               self.StateStore
	SkillsCatalog           string
	StrongCalibrator        *corecontext.TokenCalibrator
	Audit                   obs.AuditStore
	Compactions             corecontext.CompactionStore
	Calibrator              *corecontext.TokenCalibrator
	MaxPromptTokens         int
	Zone2MaxTokens          int
	Zone3MaxTokens          int
	ToolFastMaxSteps        int
	ToolStrongMaxSteps      int
	CompactionSoftWatermark int
	CompactionTailTurns     int
	SummaryModel            reasoner.Reasoner
	Temporal                toolruntime.TemporalRuntime
	Persona                 persona.Pack
	Compiler                *corecontext.Compiler
	Contexts                corecontext.Store
	Events                  event.Log
	Perception              perception.Store
	MessageImages           MessageImageReader
	Attention               attention.Store
	Dispatcher              *action.Dispatcher
	Ingest                  event.Ingestor
	Reasoner                reasoner.Reasoner
	StrongReasoner          reasoner.Reasoner
	SelfID                  string
	ChannelSelfIDs          map[event.Channel]string
	SelfName                string
	OwnerIDs                []string
	Workers                 int
	Queue                   int
	MaxLiveRunes            int
	MaxDeepRunes            int
	MaxReplyTokens          int
	MaxPrivateReplyTokens   int
	ReplyTemperature        float64
	LockIdleTTL             time.Duration
	MaxAttempts             int
	RetryBase               time.Duration
	Metrics                 *obs.Metrics
	Usage                   *obs.UsageRecorder
	DefaultModel            string
	ProviderScope           string
	StrongModel             string
	StrongProviderScope     string
	Logger                  *zap.Logger
	Now                     func() time.Time
	ToolLoop                *toolruntime.Loop
	QQFastToolLoop          *toolruntime.Loop
	FastToolLoop            *toolruntime.Loop
	StrongToolLoop          *toolruntime.Loop
	AllowReply              func() bool
	CheckChannelReply       func(ctx context.Context, op attention.Opportunity, source *event.Event, now time.Time) (bool, string)
	AllowSelectedDM         func(context.Context, event.Event) bool
	CheckLiveProactive      func(op attention.Opportunity) (bool, string)
	ClaimInboundReply       func(ctx context.Context, eventID string, now time.Time) (bool, error)
	ReleaseInboundReply     func(ctx context.Context, eventID, nextStatus, reasonCode, reasonDetail string, now time.Time)
	OnInboundReplied        func(ctx context.Context, eventID, actionID string, now time.Time)
	OnInboundUnknown        func(ctx context.Context, eventID, actionID, reasonDetail string, now time.Time)
}

// ErrBusy 表示有界生成队列已满，机会应留待下一 tick。
var ErrBusy = errors.New("生成队列已满")

// Pool 是生成 worker 池。
type Pool struct {
	billingMu sync.Mutex
	compactor *compactor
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
	if deps.Calibrator == nil {
		deps.Calibrator = new(corecontext.TokenCalibrator)
	}
	if deps.StrongCalibrator == nil {
		deps.StrongCalibrator = corecontext.NewTokenCalibrator()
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
	p.startCompactor(ctx)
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
		if p.compactor != nil {
			p.compactor.cancel()
		}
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

func (p *Pool) notifyBillingError(err error) bool {
	status := reasoner.BillingOrAuthStatus(err)
	if status == 0 {
		return false
	}
	if cb := p.deps.OnBillingError; cb != nil {
		p.billingMu.Lock()
		defer p.billingMu.Unlock()
		cb(status, err)
	}
	return true
}

func classifyReasonerFailure(err error) (string, bool) {
	if reasoner.BillingOrAuthStatus(err) != 0 {
		return "llm_permanent", false
	}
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
