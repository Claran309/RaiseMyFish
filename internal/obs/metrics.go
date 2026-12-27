// Package obs 提供最小指标、trace 上下文与审计端口。
package obs

import (
	"context"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Metrics 是进程内无锁计数与有界延迟样本。
type Metrics struct {
	eventsIn          atomic.Int64
	eventsDeduped     atomic.Int64
	opportunities     atomic.Int64
	actionsProposed   atomic.Int64
	actionsAcked      atomic.Int64
	actionsFailed     atomic.Int64
	actionsApproval   atomic.Int64
	actionsResumed    atomic.Int64
	duplicates        atomic.Int64
	dropped           atomic.Int64
	retries           atomic.Int64
	dead              atomic.Int64
	queueDepth        atomic.Int64
	vectorFailures    atomic.Int64
	factGuardFailures atomic.Int64
	memoryExtracted   atomic.Int64
	memoryBudgeted    atomic.Int64
	memorySkipped     atomic.Int64
	memoryEpisodes    atomic.Int64
	watchFailures     atomic.Int64

	mu                  sync.Mutex
	latency             map[string][]time.Duration
	tokens              map[string]TokenUsage
	routing             map[string]*routingCounters
	nonDelivery         map[string]int64
	recentNonDeliveries []NonDeliveryEvent
	maxSample           int
}

// NewMetrics 构造指标容器。
func NewMetrics(maxSample int) *Metrics {
	if maxSample <= 0 {
		maxSample = 2048
	}
	return &Metrics{
		latency:     map[string][]time.Duration{},
		tokens:      map[string]TokenUsage{},
		routing:     map[string]*routingCounters{},
		nonDelivery: map[string]int64{},
		maxSample:   maxSample,
	}
}

// IncEventsIn 记录入向事件。
func (m *Metrics) IncEventsIn() { m.eventsIn.Add(1) }

// IncDeduped 记录幂等重复事件。
func (m *Metrics) IncDeduped() { m.eventsDeduped.Add(1) }

// IncOpportunities 记录机会。
func (m *Metrics) IncOpportunities(n int) { m.opportunities.Add(int64(n)) }

// IncProposed 记录动作提案。
func (m *Metrics) IncProposed() { m.actionsProposed.Add(1) }

// IncAcked 记录已验证动作。
func (m *Metrics) IncAcked() { m.actionsAcked.Add(1) }

// IncFailed 记录动作失败。
func (m *Metrics) IncFailed() { m.actionsFailed.Add(1) }

// IncApproval 记录等待审批动作。
func (m *Metrics) IncApproval() { m.actionsApproval.Add(1) }

// IncActionResumed 记录启动恢复核验/续跑的动作数。
func (m *Metrics) IncActionResumed() { m.actionsResumed.Add(1) }

// IncDuplicateAction 记录重复动作被抑制。
func (m *Metrics) IncDuplicateAction() { m.duplicates.Add(1) }

// IncDropped 记录因过载丢弃/延后的语义处理。
func (m *Metrics) IncDropped(n int) { m.dropped.Add(int64(n)) }

// IncRetry 记录进入退避重试的机会/动作。
func (m *Metrics) IncRetry() { m.retries.Add(1) }

// IncDead 记录进入死信的机会/动作。
func (m *Metrics) IncDead() { m.dead.Add(1) }

// SetQueueDepth 设置当前队列深度。
func (m *Metrics) SetQueueDepth(n int) { m.queueDepth.Store(int64(n)) }

// IncVectorFailure 记录向量检索失败。
func (m *Metrics) IncVectorFailure() { m.vectorFailures.Add(1) }

// IncFactGuardFailure 记录事实检测失败。
func (m *Metrics) IncFactGuardFailure() { m.factGuardFailures.Add(1) }

// AddMemoryExtract 记录记忆提炼结果。
func (m *Metrics) AddMemoryExtract(inserted, budgeted, skipped, episodes int) {
	m.memoryExtracted.Add(int64(max(inserted, 0)))
	m.memoryBudgeted.Add(int64(max(budgeted, 0)))
	m.memorySkipped.Add(int64(max(skipped, 0)))
	m.memoryEpisodes.Add(int64(max(episodes, 0)))
}

// IncWatchFailure 记录一次后台看播失败。
func (m *Metrics) IncWatchFailure() { m.watchFailures.Add(1) }

// Observe 记录一次延迟样本。
func (m *Metrics) Observe(name string, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	values := m.latency[name]
	values = append(values, d)
	if len(values) > m.maxSample {
		values = values[len(values)-m.maxSample:]
	}
	m.latency[name] = values
}

// TokenUsage 是按用途累计的模型 token。
type TokenUsage struct {
	Prompt       int64 `json:"prompt"`
	CachedPrompt int64 `json:"cached_prompt,omitempty"`
	Completion   int64 `json:"completion"`
	Calls        int64 `json:"calls"`
	UnknownCalls int64 `json:"unknown_calls,omitempty"`
}

// AddLLMTokens 记录一次模型调用的服务端/适配器 token 数。
func (m *Metrics) AddLLMTokens(purpose string, prompt, completion int) {
	m.AddLLMUsage(purpose, prompt, 0, completion, true)
}

// AddLLMUsage 记录一次模型调用的 token、缓存命中与用量已知状态。
func (m *Metrics) AddLLMUsage(purpose string, prompt, cachedPrompt, completion int, usageKnown bool) {
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		purpose = "unknown"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	usage := m.tokens[purpose]
	usage.Prompt += int64(max(prompt, 0))
	usage.CachedPrompt += int64(max(cachedPrompt, 0))
	usage.Completion += int64(max(completion, 0))
	usage.Calls++
	if !usageKnown {
		usage.UnknownCalls++
	}
	m.tokens[purpose] = usage
}

// Snapshot 是指标快照。
type Snapshot struct {
	EventsIn            int64                          `json:"events_in"`
	EventsDeduped       int64                          `json:"events_deduped"`
	Opportunities       int64                          `json:"opportunities"`
	ActionsProposed     int64                          `json:"actions_proposed"`
	ActionsAcked        int64                          `json:"actions_acked"`
	ActionsFailed       int64                          `json:"actions_failed"`
	AwaitingApproval    int64                          `json:"awaiting_approval"`
	ActionsResumed      int64                          `json:"actions_resumed"`
	DuplicateActions    int64                          `json:"duplicate_actions"`
	Dropped             int64                          `json:"dropped"`
	Retries             int64                          `json:"retries"`
	Dead                int64                          `json:"dead"`
	QueueDepth          int64                          `json:"queue_depth"`
	VectorFailures      int64                          `json:"vector_failures"`
	FactGuardFailures   int64                          `json:"fact_guard_failures"`
	MemoryExtracted     int64                          `json:"memory_extracted"`
	MemoryBudgeted      int64                          `json:"memory_budgeted"`
	MemorySkipped       int64                          `json:"memory_skipped"`
	MemoryEpisodes      int64                          `json:"memory_episodes"`
	WatchFailures       int64                          `json:"watch_failures"`
	Latency             map[string]Latency             `json:"latency"`
	LLMTokens           map[string]TokenUsage          `json:"llm_tokens"`
	Routing             map[string]RoutingRuntimeStats `json:"routing,omitempty"`
	NonDeliveryReasons  map[string]int64               `json:"non_delivery_reasons,omitempty"`
	RecentNonDeliveries []NonDeliveryEvent             `json:"recent_non_deliveries,omitempty"`
}

// Latency 是 P50/P95/P99 与样本数。
type Latency struct {
	P50 time.Duration `json:"p50"`
	P95 time.Duration `json:"p95"`
	P99 time.Duration `json:"p99"`
	N   int           `json:"n"`
}

// Snapshot 返回当前指标。
func (m *Metrics) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	latency := map[string]Latency{}
	for name, values := range m.latency {
		cp := append([]time.Duration(nil), values...)
		sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
		latency[name] = Latency{P50: percentile(cp, 0.50), P95: percentile(cp, 0.95), P99: percentile(cp, 0.99), N: len(cp)}
	}
	tokens := make(map[string]TokenUsage, len(m.tokens))
	for name, usage := range m.tokens {
		tokens[name] = usage
	}
	routing := m.routingSnapshotLocked()
	nonDeliveryReasons, recentNonDeliveries := m.nonDeliverySnapshotLocked()
	return Snapshot{
		EventsIn: m.eventsIn.Load(), EventsDeduped: m.eventsDeduped.Load(),
		Opportunities: m.opportunities.Load(), ActionsProposed: m.actionsProposed.Load(),
		ActionsAcked: m.actionsAcked.Load(), ActionsFailed: m.actionsFailed.Load(),
		AwaitingApproval: m.actionsApproval.Load(), DuplicateActions: m.duplicates.Load(),
		ActionsResumed: m.actionsResumed.Load(),
		Dropped:        m.dropped.Load(), QueueDepth: m.queueDepth.Load(),
		Retries: m.retries.Load(), Dead: m.dead.Load(),
		VectorFailures: m.vectorFailures.Load(), FactGuardFailures: m.factGuardFailures.Load(),
		MemoryExtracted: m.memoryExtracted.Load(), MemoryBudgeted: m.memoryBudgeted.Load(),
		MemorySkipped: m.memorySkipped.Load(), MemoryEpisodes: m.memoryEpisodes.Load(),
		WatchFailures: m.watchFailures.Load(),
		Latency:       latency, LLMTokens: tokens, Routing: routing,
		NonDeliveryReasons: nonDeliveryReasons, RecentNonDeliveries: recentNonDeliveries,
	}
}

func percentile(values []time.Duration, p float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	index := int(float64(len(values)-1) * p)
	if index < 0 {
		index = 0
	}
	if index >= len(values) {
		index = len(values) - 1
	}
	return values[index]
}

type traceKey struct{}

// WithTraceID 把 trace id 放入上下文。
func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, traceKey{}, id)
}

// TraceID 读取 trace id。
func TraceID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(traceKey{}).(string)
	return value
}

// AuditEntry 是主人操作、工具外发与凭据访问的审计记录。
type AuditEntry struct {
	ID       string    `json:"id"`
	Actor    string    `json:"actor"`
	Action   string    `json:"action"`
	Subject  string    `json:"subject"`
	Decision string    `json:"decision"`
	Detail   string    `json:"detail"`
	At       time.Time `json:"at"`
}

// AuditStore 保存审计记录。
type AuditStore interface {
	AppendAudit(context.Context, AuditEntry) error
	ListAudit(context.Context, int) ([]AuditEntry, error)
}
