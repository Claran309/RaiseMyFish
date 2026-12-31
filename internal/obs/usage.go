package obs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/url"
	"path"
	"strings"
	"time"
)

// LLMUsageRecord 是一次真实模型调用（含失败和缺少 usage 字段）的持久化账本记录。
// Token 字段使用指针以区分「供应商未返回（nil）」与「真实返回 0」。
type LLMUsageRecord struct {
	ID                 int64     `json:"id,omitempty"`
	TraceID            string    `json:"trace_id"`
	ContextID          string    `json:"context_id"`
	Model              string    `json:"model"`
	Purpose            string    `json:"purpose"`
	Category           string    `json:"category,omitempty"`
	ProviderScope      string    `json:"provider_scope,omitempty"`
	RequestID          string    `json:"request_id"`
	DedupeKey          string    `json:"dedupe_key,omitempty"`
	PromptTokens       *int      `json:"prompt_tokens"`
	CompletionTokens   *int      `json:"completion_tokens"`
	CachedPromptTokens *int      `json:"cached_prompt_tokens"`
	PromptKnown        bool      `json:"prompt_tokens_known"`
	CompletionKnown    bool      `json:"completion_tokens_known"`
	CachedKnown        bool      `json:"cached_known"`
	UsageKnown         bool      `json:"usage_known"`
	LatencyMS          int       `json:"latency_ms"`
	OK                 bool      `json:"ok"`
	ErrorCode          string    `json:"error_code"`
	CreatedAt          time.Time `json:"created_at"`
}

// UsageQuery 定义用量查询与聚合条件。
type UsageQuery struct {
	Since   *time.Time
	Until   *time.Time
	Purpose string
	Model   string
	Limit   int
}

// UsageBucket 是按维度汇总的用量桶；未知用量与缺失缓存明细均单独统计，不伪造为 0 或明确未命中。
type UsageBucket struct {
	Key                      string `json:"key,omitempty"`
	Calls                    int64  `json:"calls"`
	OKCalls                  int64  `json:"ok_calls"`
	FailedCalls              int64  `json:"failed_calls"`
	KnownUsageCalls          int64  `json:"known_usage_calls"`
	UnknownUsageCalls        int64  `json:"unknown_usage_calls"`
	PromptKnownCalls         int64  `json:"prompt_known_calls"`
	CachedKnownCalls         int64  `json:"cached_known_calls"`
	CompletionKnownCalls     int64  `json:"completion_known_calls"`
	CacheUnknownPromptCalls  int64  `json:"cache_unknown_prompt_calls"`
	PromptTokens             int64  `json:"prompt_tokens"`
	CachedPromptTokens       int64  `json:"cached_prompt_tokens"`
	UncachedPromptTokens     int64  `json:"uncached_prompt_tokens"`
	CacheUnknownPromptTokens int64  `json:"cache_unknown_prompt_tokens"`
	CompletionTokens         int64  `json:"completion_tokens"`
	TotalTokens              int64  `json:"total_tokens"`
}

// UsageSummary 是持久化用量汇总快照。
type UsageSummary struct {
	PeakByModel map[string]UsageBucket `json:"-"`
	Total       UsageBucket            `json:"total"`
	ByCategory  map[string]UsageBucket `json:"by_category"`
	ByPurpose   map[string]UsageBucket `json:"by_purpose"`
	ByModel     map[string]UsageBucket `json:"by_model"`
}

// UsageStore 是 llm_usage 账本的持久化端口。
type UsageStore interface {
	// RecordUsage 幂等写入一条调用记录；dedupe_key 冲突时返回 inserted=false, err=nil。
	RecordUsage(context.Context, LLMUsageRecord) (bool, error)
	SummarizeUsage(context.Context, UsageQuery) (UsageSummary, error)
	ListUsage(context.Context, UsageQuery) ([]LLMUsageRecord, error)
}

// UsageRecorder 协调持久化写入与进程内指标更新，避免重试去重命中时重复累加指标。
type UsageRecorder struct {
	Store   UsageStore
	Metrics *Metrics
	Now     func() time.Time
	OnError func(error)
}

// Record 脱离上游取消信号落账，返回是否作为新记录写入。
func (r *UsageRecorder) Record(ctx context.Context, rec LLMUsageRecord) (bool, error) {
	if r == nil {
		return false, nil
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	normalized := NormalizeUsageRecord(rec, now().UTC())
	inserted := true
	if r.Store != nil {
		base := context.Background()
		if ctx != nil {
			base = context.WithoutCancel(ctx)
		}
		writeCtx, cancel := context.WithTimeout(base, 3*time.Second)
		var err error
		inserted, err = r.Store.RecordUsage(writeCtx, normalized)
		cancel()
		if err != nil {
			if r.OnError != nil {
				r.OnError(err)
			}
			// 持久化失败时仍更新进程内存计数，不因存储瞬断丢弃当前可观测性，同时返回错误供调用方感知。
			r.recordMetrics(normalized)
			return false, err
		}
		if !inserted {
			return false, nil
		}
	}
	r.recordMetrics(normalized)
	return inserted, nil
}

func (r *UsageRecorder) recordMetrics(rec LLMUsageRecord) {
	if r.Metrics == nil {
		return
	}
	prompt, cached, completion := 0, 0, 0
	if rec.PromptTokens != nil {
		prompt = *rec.PromptTokens
	}
	if rec.CachedPromptTokens != nil {
		cached = *rec.CachedPromptTokens
	}
	if rec.CompletionTokens != nil {
		completion = *rec.CompletionTokens
	}
	r.Metrics.AddLLMUsage(MetricsPurpose(rec.Purpose), prompt, cached, completion, rec.UsageKnown)
}

// ProviderScopeFromEndpoint 从调用类型与连接端点构造稳定、脱敏的供应商去重命名空间。
// 同一供应商连接内相同 request_id 会生成相同命名空间以保持重放幂等；
// 不同供应商或不同端点即使复用相同 request_id 也不会相互覆盖。
func ProviderScopeFromEndpoint(kind, rawEndpoint string) string {
	kind = safeUsageToken(strings.ToLower(strings.TrimSpace(kind)), 24)
	if kind == "" {
		kind = "provider"
	}
	trimmed := strings.TrimSpace(rawEndpoint)
	if trimmed == "" {
		return kind
	}
	canonical := trimmed
	hostLabel := ""
	if parsed, err := url.Parse(trimmed); err == nil && parsed != nil && parsed.Host != "" {
		scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
		host := strings.ToLower(strings.TrimSpace(parsed.Host))
		cleanPath := strings.TrimRight(path.Clean("/"+strings.TrimSpace(parsed.Path)), "/")
		if cleanPath == "/" {
			cleanPath = ""
		}
		canonical = scheme + "://" + host + cleanPath
		hostLabel = safeUsageToken(host, 36)
	}
	sum := sha256.Sum256([]byte(canonical))
	digest := hex.EncodeToString(sum[:6])
	if hostLabel != "" {
		return kind + ":" + hostLabel + ":" + digest
	}
	return kind + ":" + digest
}

// UsageCategory 把细粒度 purpose 归类为面板展示的四大类别。
func UsageCategory(purpose string) string {
	switch strings.TrimSpace(purpose) {
	case "reply", "reply_fast", "reply_strong", "reply_degraded_fast", "reflection", "reply_reflection":
		return "reply"
	case "tool_loop", "tool_react", "tool_fallback",
		"tool_fast", "tool_strong",
		"tool_react_fast", "tool_react_strong",
		"tool_fallback_fast", "tool_fallback_strong":
		return "tool_loop"
	case "vision":
		return "vision"
	case "summary", "self_reflection", "embed_index", "embed_query", "memory_extract":
		return "background"
	default:
		return "other"
	}
}

// MetricsPurpose 把细粒度工具/反思用途映射到进程内指标既有键，保持向后兼容。
func MetricsPurpose(purpose string) string {
	switch strings.TrimSpace(purpose) {
	case "reply_fast", "reply_strong", "reply_degraded_fast":
		return "reply"
	case "tool_react", "tool_fallback",
		"tool_fast", "tool_strong",
		"tool_react_fast", "tool_react_strong",
		"tool_fallback_fast", "tool_fallback_strong":
		return "tool_loop"
	case "reply_reflection":
		return "reflection"
	case "":
		return "unknown"
	default:
		return strings.TrimSpace(purpose)
	}
}

// IsPromptOnlyPurpose 判断用途是否仅包含输入 token（如 embedding 无输出 token）。
func IsPromptOnlyPurpose(purpose string) bool {
	switch strings.TrimSpace(purpose) {
	case "embed_index", "embed_query":
		return true
	default:
		return false
	}
}

// IntPtr 复制非负有效 token 指针。
func IntPtr(v int) *int {
	if v < 0 || int64(v) > math.MaxInt32 {
		return nil
	}
	cp := v
	return &cp
}

// SanitizeTokenPtr 过滤负数与越界 token，非法值视为未知（nil）。
func SanitizeTokenPtr(v *int) *int {
	if v == nil || *v < 0 || int64(*v) > math.MaxInt32 {
		return nil
	}
	cp := *v
	return &cp
}

// NormalizeUsageRecord 清洗字段、补齐已知标志和带供应商命名空间的去重键，保证账本不含正文或脏数字。
func NormalizeUsageRecord(rec LLMUsageRecord, now time.Time) LLMUsageRecord {
	rec.TraceID = safeUsageToken(rec.TraceID, 128)
	rec.ContextID = safeUsageToken(rec.ContextID, 128)
	rec.Model = strings.TrimSpace(rec.Model)
	if len(rec.Model) > 128 {
		rec.Model = rec.Model[:128]
	}
	rec.Purpose = strings.TrimSpace(rec.Purpose)
	if rec.Purpose == "" {
		rec.Purpose = "unknown"
	}
	rec.Category = UsageCategory(rec.Purpose)
	rec.ProviderScope = safeUsageToken(rec.ProviderScope, 96)
	rec.RequestID = safeUsageToken(rec.RequestID, 128)
	rec.DedupeKey = safeUsageToken(rec.DedupeKey, 256)
	if rec.DedupeKey == "" && rec.RequestID != "" {
		scope := rec.ProviderScope
		if scope == "" {
			if modelToken := safeUsageToken(strings.ToLower(rec.Model), 64); modelToken != "" {
				scope = "model:" + modelToken
			} else {
				scope = "default"
			}
		}
		rec.DedupeKey = "req:" + scope + ":" + rec.RequestID
	}
	rec.ErrorCode = safeUsageToken(rec.ErrorCode, 64)
	if rec.LatencyMS < 0 {
		rec.LatencyMS = 0
	}
	if rec.CreatedAt.IsZero() {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		rec.CreatedAt = now.UTC()
	} else {
		rec.CreatedAt = rec.CreatedAt.UTC()
	}

	rec.PromptTokens = SanitizeTokenPtr(rec.PromptTokens)
	rec.CompletionTokens = SanitizeTokenPtr(rec.CompletionTokens)
	rec.CachedPromptTokens = SanitizeTokenPtr(rec.CachedPromptTokens)
	if rec.PromptTokens != nil && rec.CachedPromptTokens != nil && *rec.CachedPromptTokens > *rec.PromptTokens {
		// 缓存命中不可能大于总输入，脏数据按未知处理而不篡改输入 token。
		rec.CachedPromptTokens = nil
	}
	rec.PromptKnown = rec.PromptTokens != nil
	rec.CompletionKnown = rec.CompletionTokens != nil
	rec.CachedKnown = rec.CachedPromptTokens != nil
	switch {
	case rec.Purpose == "web_search":
		rec.UsageKnown = rec.OK
	case IsPromptOnlyPurpose(rec.Purpose):
		rec.UsageKnown = rec.PromptKnown
	default:
		rec.UsageKnown = rec.PromptKnown && rec.CompletionKnown
	}
	return rec
}

// UncachedPromptTokens 计算单条记录明确未命中的输入 token；缺少缓存明细时返回 0。
func (rec LLMUsageRecord) UncachedPromptTokens() int64 {
	if !rec.PromptKnown || rec.PromptTokens == nil || !rec.CachedKnown || rec.CachedPromptTokens == nil {
		return 0
	}
	prompt := int64(*rec.PromptTokens)
	cached := int64(*rec.CachedPromptTokens)
	if cached >= prompt {
		return 0
	}
	return prompt - cached
}

// CacheUnknownPromptTokens 返回输入 token 已知但缺少缓存命中明细的输入 token 数。
func (rec LLMUsageRecord) CacheUnknownPromptTokens() int64 {
	if !rec.PromptKnown || rec.PromptTokens == nil || rec.CachedKnown {
		return 0
	}
	return int64(*rec.PromptTokens)
}

// AddRecord 把单条已归一化记录累加到汇总桶。
func (b *UsageBucket) AddRecord(rec LLMUsageRecord) {
	b.Calls++
	if rec.OK {
		b.OKCalls++
	} else {
		b.FailedCalls++
	}
	if rec.UsageKnown {
		b.KnownUsageCalls++
	} else {
		b.UnknownUsageCalls++
	}
	if rec.PromptKnown && rec.PromptTokens != nil {
		b.PromptKnownCalls++
		prompt := int64(*rec.PromptTokens)
		b.PromptTokens += prompt
		b.TotalTokens += prompt
		if rec.CachedKnown && rec.CachedPromptTokens != nil {
			b.UncachedPromptTokens += rec.UncachedPromptTokens()
		} else {
			b.CacheUnknownPromptCalls++
			b.CacheUnknownPromptTokens += prompt
		}
	}
	if rec.CachedKnown && rec.CachedPromptTokens != nil {
		b.CachedKnownCalls++
		b.CachedPromptTokens += int64(*rec.CachedPromptTokens)
	}
	if rec.CompletionKnown && rec.CompletionTokens != nil {
		b.CompletionKnownCalls++
		completion := int64(*rec.CompletionTokens)
		b.CompletionTokens += completion
		b.TotalTokens += completion
	}
}

// NewUsageSummary 构造带空 map 的汇总结果，避免 JSON 序列化为 null。
func NewUsageSummary() UsageSummary {
	return UsageSummary{
		ByCategory:  map[string]UsageBucket{},
		ByPurpose:   map[string]UsageBucket{},
		PeakByModel: map[string]UsageBucket{},
		ByModel:     map[string]UsageBucket{},
	}
}

func safeUsageToken(raw string, maxLen int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if maxLen <= 0 {
		maxLen = 128
	}
	var b strings.Builder
	for _, r := range raw {
		if r < 0x21 || r > 0x7e {
			return ""
		}
		b.WriteRune(r)
		if b.Len() >= maxLen {
			break
		}
	}
	return b.String()
}
