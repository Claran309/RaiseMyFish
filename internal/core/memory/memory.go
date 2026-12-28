// Package memory 定义长期记忆、证据、摘要与统一 MemoryBrief 门面。
package memory

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

// Kind 是记忆类别。
type Kind string

const (
	KindFact         Kind = "fact"
	KindPreference   Kind = "preference"
	KindEpisode      Kind = "episode"
	KindRelationship Kind = "relationship"
	KindCommitment   Kind = "commitment"
	KindBoundary     Kind = "boundary"
	KindAlias        Kind = "alias"
	KindKnowledge    Kind = "knowledge"
	KindCore         Kind = "core"
	KindClaim        Kind = "claim"
)

// Authority 是读取权威层级，数值越小越优先。
type Authority string

const (
	AuthorityPersona    Authority = "persona"
	AuthoritySelfLedger Authority = "self_ledger"
	AuthorityFact       Authority = "structured_fact"
	AuthorityEpisode    Authority = "episodic"
	AuthorityClaim      Authority = "unverified_claim"
	AuthorityKnowledge  Authority = "knowledge"
)

// Rank 返回权威排序值。
func (a Authority) Rank() int {
	switch a {
	case AuthorityPersona:
		return 0
	case AuthoritySelfLedger:
		return 1
	case AuthorityFact:
		return 2
	case AuthorityEpisode:
		return 3
	case AuthorityClaim:
		return 4
	default:
		return 4
	}
}

// Valid 判断权威层级是否合法。
func (a Authority) Valid() bool {
	return a.Rank() <= 4
}

// Status 是记忆生命周期。
type Status string

const (
	StatusActive   Status = "active"
	StatusArchived Status = "archived"
	StatusRevoked  Status = "revoked"
)

// Item 是一条可追溯的长期记忆；Embedding 只是索引字段。
type Item struct {
	ID             string      `json:"id"`
	Kind           Kind        `json:"kind"`
	Scope          event.Scope `json:"scope"`
	OwnerID        string      `json:"owner_id"`
	ThreadID       string      `json:"thread_id"`
	Content        string      `json:"content"`
	ContentHash    string      `json:"content_hash"`
	Embedding      []float32   `json:"embedding,omitempty"`
	EmbeddingModel string      `json:"embedding_model"`
	Authority      Authority   `json:"authority"`
	Importance     float64     `json:"importance"`
	Confidence     float64     `json:"confidence"`
	Strength       float64     `json:"strength"`
	ValidFrom      time.Time   `json:"valid_from"`
	ValidTo        *time.Time  `json:"valid_to,omitempty"`
	Status         Status      `json:"status"`
	SourceEventIDs []string    `json:"source_event_ids"`
	AccessCount    int64       `json:"access_count"`
	LastAccessedAt *time.Time  `json:"last_accessed_at,omitempty"`
	CreatedAt      time.Time   `json:"created_at"`
	UpdatedAt      time.Time   `json:"updated_at"`
}

// Normalize 补齐默认值并限制数值区间。
func (i Item) Normalize(now time.Time) (Item, error) {
	i.OwnerID = strings.TrimSpace(i.OwnerID)
	i.ThreadID = strings.TrimSpace(i.ThreadID)
	i.Content = strings.TrimSpace(i.Content)
	i.ContentHash = strings.TrimSpace(i.ContentHash)
	if i.ID == "" {
		return Item{}, errors.New("记忆 ID 不能为空")
	}
	if i.Content == "" {
		return Item{}, errors.New("记忆内容不能为空")
	}
	// 旧导入记录可能没有线程，仅保留用于对账，检索层始终排除。
	if i.Scope == event.ScopeRoom && i.ThreadID == "" && !strings.HasPrefix(i.ID, "legacy-memory:") {
		return Item{}, errors.New("房间记忆缺少线程")
	}
	// 提炼器按用户和内容生成旧键。加入线程维度，防止同一句话覆盖另一房间的来源证据。
	if i.Scope == event.ScopeRoom && strings.HasPrefix(i.ID, "extract:room:") {
		digest := sha256.Sum256([]byte(i.ThreadID))
		suffix := fmt.Sprintf(":thread:%x", digest[:12])
		if !strings.HasSuffix(i.ID, suffix) {
			i.ID += suffix
		}
	}
	if !i.Scope.Valid() {
		return Item{}, errors.New("记忆 scope 无效")
	}
	if i.Kind == "" {
		i.Kind = KindFact
	}
	if !i.Authority.Valid() {
		i.Authority = AuthorityFact
	}
	if i.Status == "" {
		i.Status = StatusActive
	}
	if i.Importance <= 0 {
		i.Importance = 0.5
	}
	if i.Confidence <= 0 {
		i.Confidence = 0.6
	}
	if i.Strength <= 0 {
		i.Strength = 1
	}
	i.Importance = clamp01(i.Importance)
	i.Confidence = clamp01(i.Confidence)
	i.Strength = clamp01(i.Strength)
	if i.ValidFrom.IsZero() {
		i.ValidFrom = now
	}
	if i.CreatedAt.IsZero() {
		i.CreatedAt = now
	}
	i.UpdatedAt = now
	return i, nil
}

// Query 是受 scope 强制的记忆检索请求。
type Query struct {
	Audience  event.Audience
	OwnerID   string
	ThreadID  string
	Kinds     []Kind
	Text      string
	Embedding []float32
	Limit     int
	Now       time.Time
}

// PreferenceOwner 在 B 站目标明确的检索中限定偏好主体，房间级检索保留公开来源。
func (q Query) PreferenceOwner() string {
	switch q.Audience.Channel {
	case event.ChannelLive, event.ChannelComment, event.ChannelDM:
		return q.OwnerID
	default:
		return ""
	}
}

// Scored 是检索结果与可解释分项。
type Scored struct {
	Item         Item    `json:"item"`
	Score        float64 `json:"score"`
	Vector       float64 `json:"vector"`
	Text         float64 `json:"text"`
	Freshness    float64 `json:"freshness"`
	Importance   float64 `json:"importance"`
	Relationship float64 `json:"relationship"`
	ScopeMatch   float64 `json:"scope_match"`
	Access       float64 `json:"access"`
}

// HybridScore 计算混合分数；权重的和固定为 1。
func HybridScore(s Scored, now time.Time) float64 {
	fresh := Freshness(s.Item, now)
	access := AccessBoost(s.Item.AccessCount)
	return 0.40*s.Vector + 0.20*fresh + 0.15*s.Item.Importance +
		0.10*s.Relationship + 0.10*s.ScopeMatch + 0.05*access
}

// Freshness 返回指数时间新鲜度。
func Freshness(item Item, now time.Time) float64 {
	base := item.ValidFrom
	if base.IsZero() {
		base = item.CreatedAt
	}
	if base.IsZero() || now.Before(base) {
		return 1
	}
	days := now.Sub(base).Hours() / 24
	return math.Exp(-0.02 * days)
}

// AccessBoost 把访问强化映射到 [0,1]。
func AccessBoost(count int64) float64 {
	if count <= 0 {
		return 0
	}
	return 1 - math.Exp(-float64(count)/8)
}

// Decay 计算考虑重要性与时间衰减后的强度；importance 用于调节有效半衰期，
// 保证按小时重复执行 Sweep 与单次跨时段衰减等价，不会因调度频率导致误归档。
func Decay(strength, importance float64, elapsed, halfLife time.Duration) float64 {
	if halfLife <= 0 || elapsed <= 0 {
		return clamp01(strength)
	}
	effectiveHalfLife := float64(halfLife) * (0.4 + 0.6*clamp01(importance))
	if effectiveHalfLife <= 0 {
		return clamp01(strength)
	}
	factor := math.Pow(0.5, float64(elapsed)/effectiveHalfLife)
	return clamp01(clamp01(strength) * factor)
}

// NeverArchive 表示边界、承诺、核心记忆不归零。
func NeverArchive(kind Kind) bool {
	return kind == KindBoundary || kind == KindCommitment || kind == KindCore || kind == KindAlias
}

// Evidence 是记忆来源证据。
type Evidence struct {
	ID        string    `json:"id"`
	MemoryID  string    `json:"memory_id"`
	EventID   string    `json:"event_id"`
	Quote     string    `json:"quote"`
	Method    string    `json:"method"`
	CreatedAt time.Time `json:"created_at"`
}

// Link 是 Postgres 内一跳的实体关系。
type Link struct {
	ID       string  `json:"id"`
	FromID   string  `json:"from_id"`
	ToID     string  `json:"to_id"`
	Relation string  `json:"relation"`
	Weight   float64 `json:"weight"`
}

// Summary 是多分辨率摘要。
type Summary struct {
	ID         string      `json:"id"`
	Resolution string      `json:"resolution"`
	Scope      event.Scope `json:"scope"`
	OwnerID    string      `json:"owner_id"`
	ThreadID   string      `json:"thread_id"`
	Text       string      `json:"text"`
	SourceIDs  []string    `json:"source_ids"`
	From       time.Time   `json:"from"`
	To         time.Time   `json:"to"`
	CreatedAt  time.Time   `json:"created_at"`
}

// Repository 是记忆持久化与检索端口；实现必须在 SQL 层过滤 scope。
type Repository interface {
	Upsert(context.Context, Item) (Item, error)
	Get(context.Context, string) (Item, error)
	Search(context.Context, Query) ([]Scored, error)
	Archive(context.Context, string, time.Time) error
	Touch(context.Context, []string, time.Time) error
	SaveEvidence(context.Context, []Evidence) error
	Evidence(context.Context, string) ([]Evidence, error)
	SaveSummary(context.Context, Summary) error
	LatestSummaries(context.Context, string, string, int) ([]Summary, error)
	SaveLink(context.Context, Link) error
	Links(context.Context, string, int) ([]Link, error)
	Sweep(context.Context, time.Time, int) (int, error)
}

// ListFilter 是运营后台有界分页查询长期记忆的过滤条件。
// 公私隔离由后台查询层强制执行：除非 IncludePrivate 为 true，否则查询绝不返回 user_private。
type ListFilter struct {
	Query          string
	Kind           Kind
	Status         Status
	Scope          event.Scope
	IncludePrivate bool
	ThreadID       string
	OwnerID        string
	Limit          int
	Offset         int
}

// ListResult 是长期记忆的有界分页结果。
type ListResult struct {
	Items []Item `json:"items"`
	Total int    `json:"total"`
}

// OperatorStore 是运维管理长期记忆的可选列表端口。
type OperatorStore interface {
	ListItems(context.Context, ListFilter) (ListResult, error)
}

// Embedder 是可选的异步向量生成端口。
type Embedder interface {
	Embed(context.Context, []string) ([][]float32, error)
	Model() string
}

// EmbeddingPending 是一条等待向量化的记忆摘要。
type EmbeddingPending struct {
	ID          string
	Content     string
	ContentHash string
}

// EmbeddingStore 是记忆向量回填端口；不要求所有测试 fake 都实现。
type EmbeddingStore interface {
	PendingEmbeddings(context.Context, string, int) ([]EmbeddingPending, error)
	UpdateEmbedding(context.Context, string, string, string, []float32, time.Time) error
}

// HalfLife 返回不同记忆类别的半衰期；0 表示不衰减到零。
func HalfLife(kind Kind) time.Duration {
	switch kind {
	case KindAlias, KindBoundary, KindCommitment, KindCore:
		return 0
	case KindEpisode:
		return 7 * 24 * time.Hour
	case KindRelationship:
		return 180 * 24 * time.Hour
	default:
		return 30 * 24 * time.Hour
	}
}

// ApplyForgetting 对单条记忆做衰减/归档；边界、承诺、核心记忆只降强度不归零。
func ApplyForgetting(item Item, now time.Time) Item {
	halfLife := HalfLife(item.Kind)
	base := item.UpdatedAt
	if item.LastAccessedAt != nil && item.LastAccessedAt.After(base) {
		base = *item.LastAccessedAt
	}
	if base.IsZero() {
		base = item.CreatedAt
	}
	if halfLife > 0 && now.After(base) {
		item.Strength = Decay(item.Strength, item.Importance, now.Sub(base), halfLife)
	}
	if NeverArchive(item.Kind) {
		if item.Strength < 0.1 {
			item.Strength = 0.1
		}
		return item
	}
	if item.Strength < 0.05 {
		item.Status = StatusArchived
	}
	item.UpdatedAt = now
	return item
}

// MMR 按相关性与冗余度重排；embedding 缺失时用文本前缀去重。
func MMR(items []Scored, limit int, lambda float64) []Scored {
	if limit <= 0 || len(items) <= limit {
		return items
	}
	if lambda <= 0 || lambda > 1 {
		lambda = 0.7
	}
	remaining := append([]Scored(nil), items...)
	out := make([]Scored, 0, limit)
	for len(out) < limit && len(remaining) > 0 {
		best := 0
		bestScore := math.Inf(-1)
		for i, candidate := range remaining {
			redundancy := 0.0
			for _, picked := range out {
				redundancy = math.Max(redundancy, similarity(candidate.Item, picked.Item))
			}
			score := lambda*candidate.Score - (1-lambda)*redundancy
			if score > bestScore {
				bestScore = score
				best = i
			}
		}
		out = append(out, remaining[best])
		remaining = append(remaining[:best], remaining[best+1:]...)
	}
	return out
}

func similarity(a, b Item) float64 {
	if len(a.Embedding) > 0 && len(a.Embedding) == len(b.Embedding) {
		return cosine(a.Embedding, b.Embedding)
	}
	aText := []rune(strings.TrimSpace(a.Content))
	bText := []rune(strings.TrimSpace(b.Content))
	n := 24
	if len(aText) < n {
		n = len(aText)
	}
	if len(bText) < n {
		n = len(bText)
	}
	if n == 0 {
		return 0
	}
	if string(aText[:n]) == string(bText[:n]) {
		return 0.8
	}
	return 0
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// ValidateQuery 在调用 repository 前做快速校验。
func ValidateQuery(q Query) error {
	if q.Audience.ThreadID == "" && q.Audience.Channel == "" {
		return fmt.Errorf("记忆查询缺少受众")
	}
	if q.Audience.Private && q.Audience.ActorID == "" {
		return fmt.Errorf("私密记忆查询缺少受众用户")
	}
	return nil
}

// ErrNotFound 表示记忆不存在。
var ErrNotFound = errors.New("记忆不存在")
