package context

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

const (
	// MaxDynamicSuffixTokens 是 Zone 4 动态尾注（时间 + M3.5 状态栏 + L5_STATE + Top-K 召回）的硬性 token 上限。
	MaxDynamicSuffixTokens = 900
	// HistoryEpochSize 是 Zone 3 固定窗口代次容量（48 条 = 24 轮完整对话，保证 >= 20 轮严格追加不换代）。
	HistoryEpochSize = 48
	// MaxAppendOnlyHistoryMessages 是 Zone 3 单代次追加历史消息上限，与 HistoryEpochSize 对齐。
	MaxAppendOnlyHistoryMessages = HistoryEpochSize
	// MaxZone3HistoryTokens 是 Zone 3 单代次结构化历史的 token 硬上限。
	MaxZone3HistoryTokens = 2400
	// DefaultSessionRelationCacheMaxEntries 是 Zone 2 会话冻结关系缓存的默认有界容量上限。
	DefaultSessionRelationCacheMaxEntries = 512
	// DefaultSessionRelationCacheTTL 是 Zone 2 会话冻结关系缓存的默认过期时长。
	DefaultSessionRelationCacheTTL = 30 * time.Minute

	// BreakpointStaticFrozen 标识 Zone 1 静态冻结区末尾的缓存断点名称。
	BreakpointStaticFrozen = "breakpoint_1_static_frozen"
	// BreakpointHistoryAppendOnly 标识 Zone 3 追加历史区末尾的缓存断点名称。
	BreakpointHistoryAppendOnly = "breakpoint_2_history_append_only"
)

// GrowthPromptQuery 描述 4-Zone 组装所需查询的当前受众与作用域参数。
type GrowthPromptQuery struct {
	Channel  event.Channel
	ThreadID string
	ActorID  string
	Private  bool
	Now      time.Time
}

// GrowthStaticSnapshot 描述当前全局不可变静态人格快照（persona_snapshots）。
type GrowthStaticSnapshot struct {
	SnapshotID          string    `json:"snapshot_id,omitempty"`
	ContentSHA256       string    `json:"content_sha256,omitempty"`
	RenderedStaticBlock string    `json:"rendered_static_block,omitempty"`
	CreatedAt           time.Time `json:"created_at,omitempty"`
}

// GrowthScopeState 描述经仓储与数据库 FORCE RLS 复核后的当前会话受众作用域与失效版本指纹。
// 隐私撤权、身份绑定版本变更、作用域变化或关系账本/快照变更均必须反映于此，以立即使 Zone 2 失效。
type GrowthScopeState struct {
	VerifiedScope     event.Scope `json:"verified_scope,omitempty"`
	PersonID          string      `json:"person_id,omitempty"`
	BindingVersion    uint64      `json:"binding_version,omitempty"`
	PrivateVerified   bool        `json:"private_verified,omitempty"`
	PrivateSnapshotID string      `json:"private_snapshot_id,omitempty"`
	RelationVersion   string      `json:"relation_version,omitempty"`
}

// GrowthRelationItem 描述当前受众可见的单条活跃 L3_RELATION 关系认知。
type GrowthRelationItem struct {
	ID             string      `json:"id"`
	Scope          event.Scope `json:"scope"`
	CanonicalKey   string      `json:"canonical_key"`
	TargetPersonID string      `json:"target_person_id,omitempty"`
	Statement      string      `json:"statement"`
	Stance         float32     `json:"stance,omitempty"`
	Confidence     float32     `json:"confidence,omitempty"`
	Version        int         `json:"version,omitempty"`
}

// GrowthL5StateItem 描述当前活跃的 L5_STATE 瞬时状态。
type GrowthL5StateItem struct {
	ID           string    `json:"id"`
	CanonicalKey string    `json:"canonical_key"`
	Statement    string    `json:"statement"`
	Stance       float32   `json:"stance,omitempty"`
	Confidence   float32   `json:"confidence,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
}

// GrowthPromptState 汇总一次 4-Zone 上下文编译所需的成长快照、作用域与关系/状态数据。
type GrowthPromptState struct {
	StaticSnapshot GrowthStaticSnapshot
	Scope          GrowthScopeState
	Relations      []GrowthRelationItem
	L5States       []GrowthL5StateItem
}

// GrowthPromptSource 是读取当前静态人格快照、受众作用域、L3_RELATION 与 L5_STATE 的只读端口。
type GrowthPromptSource interface {
	ReadGrowthPromptState(ctx context.Context, query GrowthPromptQuery) (GrowthPromptState, error)
}

// SessionRelationPayload 是 SectionSessionRelation 的结构化载荷。
type SessionRelationPayload struct {
	Active    bool
	Scope     GrowthScopeState
	CacheHit  bool
	Relations []GrowthRelationItem
}

// SessionRelationCacheOptions 配置 Zone 2 会话冻结关系缓存的有界容量与过期时长。
type SessionRelationCacheOptions struct {
	MaxEntries int
	TTL        time.Duration
}

// DefaultSessionRelationCacheOptions 返回默认的 Zone 2 有界缓存配置。
func DefaultSessionRelationCacheOptions() SessionRelationCacheOptions {
	return SessionRelationCacheOptions{
		MaxEntries: DefaultSessionRelationCacheMaxEntries,
		TTL:        DefaultSessionRelationCacheTTL,
	}
}

// SessionRelationKey 按通道、线程、发言者与私聊标记严格分区，杜绝跨用户/跨作用域缓存串读。
type SessionRelationKey struct {
	Channel  event.Channel
	ThreadID string
	ActorID  string
	Private  bool
}

// SessionRelationFingerprint 捕获会话关系有效性的全部安全与版本维度；任一变化立即触发失效。
type SessionRelationFingerprint struct {
	VerifiedScope     event.Scope
	PersonID          string
	BindingVersion    uint64
	PrivateVerified   bool
	PrivateSnapshotID string
	RelationVersion   string
	RelationsDigest   string
}

// ComputeRelationsDigest 对当前可见 L3_RELATION 集合计算确定性内容摘要，
// 确保关系删除、墓碑驳回或内容修改即使未显式更新外部版本号也能立即触发缓存失效。
func ComputeRelationsDigest(relations []GrowthRelationItem) string {
	if len(relations) == 0 {
		return ""
	}
	h := sha256.New()
	for _, r := range relations {
		fmt.Fprintf(h, "%s|%s|%s|%s|%s|%.4f|%.4f|%d\n",
			strings.TrimSpace(r.ID),
			string(r.Scope),
			strings.TrimSpace(r.CanonicalKey),
			strings.TrimSpace(r.TargetPersonID),
			strings.TrimSpace(r.Statement),
			r.Stance,
			r.Confidence,
			r.Version,
		)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// FingerprintFromScope 从 GrowthScopeState 构造 Zone 2 失效指纹。
func FingerprintFromScope(s GrowthScopeState) SessionRelationFingerprint {
	return FingerprintFromState(s, nil)
}

// FingerprintFromState 综合受众作用域版本与实际可见关系集合摘要构造 Zone 2 失效指纹。
func FingerprintFromState(s GrowthScopeState, relations []GrowthRelationItem) SessionRelationFingerprint {
	return SessionRelationFingerprint{
		VerifiedScope:     s.VerifiedScope,
		PersonID:          strings.TrimSpace(s.PersonID),
		BindingVersion:    s.BindingVersion,
		PrivateVerified:   s.PrivateVerified,
		PrivateSnapshotID: strings.TrimSpace(s.PrivateSnapshotID),
		RelationVersion:   strings.TrimSpace(s.RelationVersion),
		RelationsDigest:   ComputeRelationsDigest(relations),
	}
}

type sessionRelationEntry struct {
	key         SessionRelationKey
	fingerprint SessionRelationFingerprint
	text        string
	items       []ItemRef
	relations   []GrowthRelationItem
	frozenAt    time.Time
}

// SessionRelationCache 是 Zone 2 会话冻结关系的有界并发安全 LRU+TTL 缓存。
type SessionRelationCache struct {
	mu         sync.Mutex
	maxEntries int
	ttl        time.Duration
	entries    map[SessionRelationKey]*list.Element
	lru        *list.List
}

// NewSessionRelationCache 构造严格有界的 Zone 2 会话关系缓存。
func NewSessionRelationCache(opts SessionRelationCacheOptions) *SessionRelationCache {
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = DefaultSessionRelationCacheMaxEntries
	}
	if opts.TTL <= 0 {
		opts.TTL = DefaultSessionRelationCacheTTL
	}
	return &SessionRelationCache{
		maxEntries: opts.MaxEntries,
		ttl:        opts.TTL,
		entries:    make(map[SessionRelationKey]*list.Element, min(opts.MaxEntries, 64)),
		lru:        list.New(),
	}
}

// Resolve 读取或冻结会话关系摘要；当指纹变化（隐私撤权/绑定版本变更/作用域或关系版本变更）或过期时立即失效并重建。
func (c *SessionRelationCache) Resolve(
	key SessionRelationKey,
	fp SessionRelationFingerprint,
	now time.Time,
	build func() (string, []ItemRef, []GrowthRelationItem),
) (text string, items []ItemRef, relations []GrowthRelationItem, hit bool) {
	key = normalizeSessionRelationKey(key)
	if c == nil {
		text, items, relations = build()
		return text, items, relations, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	// 若本次复核表明该账号已不具备私聊权限，主动清除该账号在同通道下全部私聊会话缓存，防止跨线程残留重放。
	if !fp.PrivateVerified && key.ActorID != "" {
		c.evictPrivateForActorLocked(key.Channel, key.ActorID)
	}

	if elem, ok := c.entries[key]; ok {
		entry := elem.Value.(*sessionRelationEntry)
		expired := c.ttl > 0 && !now.IsZero() && !entry.frozenAt.IsZero() && now.Sub(entry.frozenAt) > c.ttl
		if !expired && entry.fingerprint == fp {
			c.lru.MoveToFront(elem)
			return entry.text, slices.Clone(entry.items), slices.Clone(entry.relations), true
		}
		// 隐私撤权、删除/墓碑、版本变更或过期：立即删除旧条目，防止过期私密内容滞留内存。
		c.lru.Remove(elem)
		delete(c.entries, key)
	}

	text, items, relations = build()
	if strings.TrimSpace(text) == "" {
		return "", nil, nil, false
	}
	entry := &sessionRelationEntry{
		key:         key,
		fingerprint: fp,
		text:        text,
		items:       slices.Clone(items),
		relations:   slices.Clone(relations),
		frozenAt:    now,
	}
	elem := c.lru.PushFront(entry)
	c.entries[key] = elem
	for c.lru.Len() > c.maxEntries {
		oldest := c.lru.Back()
		if oldest == nil {
			break
		}
		c.lru.Remove(oldest)
		delete(c.entries, oldest.Value.(*sessionRelationEntry).key)
	}
	return text, slices.Clone(items), slices.Clone(relations), false
}

func (c *SessionRelationCache) evictPrivateForActorLocked(channel event.Channel, actorID string) {
	for k, elem := range c.entries {
		if k.Private && (channel == "" || k.Channel == channel) && k.ActorID == actorID {
			c.lru.Remove(elem)
			delete(c.entries, k)
		}
	}
}

// Invalidate 立即移除指定会话键的冻结关系缓存。
func (c *SessionRelationCache) Invalidate(key SessionRelationKey) {
	if c == nil {
		return
	}
	key = normalizeSessionRelationKey(key)
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.lru.Remove(elem)
		delete(c.entries, key)
	}
}

// InvalidateActor 立即移除指定通道与账号关联的全部会话冻结缓存（如撤权或解绑时显式触发）。
func (c *SessionRelationCache) InvalidateActor(channel event.Channel, actorID string) {
	if c == nil {
		return
	}
	actorID = strings.TrimSpace(actorID)
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, elem := range c.entries {
		if (channel == "" || key.Channel == channel) && (actorID == "" || key.ActorID == actorID) {
			c.lru.Remove(elem)
			delete(c.entries, key)
		}
	}
}

// Len 返回当前缓存驻留条目数。
func (c *SessionRelationCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// MaxEntries 返回缓存容量硬上限。
func (c *SessionRelationCache) MaxEntries() int {
	if c == nil {
		return 0
	}
	return c.maxEntries
}

func normalizeSessionRelationKey(k SessionRelationKey) SessionRelationKey {
	k.ThreadID = strings.TrimSpace(k.ThreadID)
	k.ActorID = strings.TrimSpace(k.ActorID)
	return k
}

type growthMemoKey struct{}

type growthCompileMemo struct {
	mu     sync.Mutex
	loaded bool
	state  GrowthPromptState
	err    error
}

// WithGrowthCompileMemo 在单次 Compiler.Compile 生命周期内挂载临时结果复用器，不跨请求缓存。
func WithGrowthCompileMemo(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(growthMemoKey{}).(*growthCompileMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, growthMemoKey{}, &growthCompileMemo{})
}

// ReadGrowthPromptStateOnce 在单次编译内至多调用一次 source.ReadGrowthPromptState；编译外直接透传查询。
func ReadGrowthPromptStateOnce(ctx context.Context, source GrowthPromptSource, query GrowthPromptQuery) (GrowthPromptState, error) {
	if source == nil {
		return GrowthPromptState{}, nil
	}
	if ctx != nil {
		if memo, ok := ctx.Value(growthMemoKey{}).(*growthCompileMemo); ok && memo != nil {
			memo.mu.Lock()
			defer memo.mu.Unlock()
			if memo.loaded {
				return memo.state, memo.err
			}
			memo.state, memo.err = source.ReadGrowthPromptState(ctx, query)
			memo.loaded = true
			return memo.state, memo.err
		}
	}
	return source.ReadGrowthPromptState(ctx, query)
}

// HistoryMessage 是 Zone 3 严格追加对话历史中的单条不可变消息。
type HistoryMessage struct {
	EventID string `json:"event_id,omitempty"`
	Role    string `json:"role"`
	Content string `json:"content"`
}

// CacheBreakpoint 描述四区布局中的显式 Prompt Cache 断点位置与前缀校验摘要。
type CacheBreakpoint struct {
	Name         string `json:"name"`
	MessageIndex int    `json:"message_index"`
	PrefixSHA256 string `json:"prefix_sha256"`
}

// FourZoneAuthState 表示独立于段文本与预算裁剪的 4-Zone 受众复核结果。
// 启用 4-Zone 时仅当 ScopeChecked && PrivateVerified 同时为 true 才允许读取私聊历史；
// 查询失败、未复核或预算剔除均严格 fail-closed 拒绝私聊历史。
type FourZoneAuthState struct {
	Active          bool
	ScopeChecked    bool
	PrivateVerified bool
	Scope           GrowthScopeState
	CacheHit        bool
}

// FourZonePrompt 表示 V4-M4 §4 四区 Prompt Cache 的完整结构化编排结果。
type FourZonePrompt struct {
	Active               bool              `json:"active,omitempty"`
	Zone1Static          string            `json:"zone1_static"`
	Zone2Session         string            `json:"zone2_session,omitempty"`
	Zone3History         []HistoryMessage  `json:"zone3_history,omitempty"`
	Zone3Epoch           int               `json:"zone3_epoch,omitempty"`
	Zone3Tokens          int               `json:"zone3_tokens,omitempty"`
	Zone3Budget          int               `json:"zone3_budget,omitempty"`
	Zone4Dynamic         string            `json:"zone4_dynamic,omitempty"`
	Zone4Tokens          int               `json:"zone4_tokens"`
	Zone4Budget          int               `json:"zone4_budget"`
	Zone4Truncated       bool              `json:"zone4_truncated,omitempty"`
	MandatoryGuard       string            `json:"mandatory_guard,omitempty"`
	CurrentUserRequest   string            `json:"current_user_request,omitempty"`
	StaticSnapshotID     string            `json:"static_snapshot_id,omitempty"`
	StaticSnapshotSHA256 string            `json:"static_snapshot_sha256,omitempty"`
	SessionScope         GrowthScopeState  `json:"session_scope"`
	Zone2CacheHit        bool              `json:"zone2_cache_hit,omitempty"`
	Breakpoints          []CacheBreakpoint `json:"breakpoints,omitempty"`

	hasPersonaSection bool
}

// HasStaticZone 返回 Zone 1 是否包含静态段内容。
func (p *FourZonePrompt) HasStaticZone() bool {
	return p != nil && strings.TrimSpace(p.Zone1Static) != ""
}

// UseFourZone 判断是否启用真实 4-Zone 推理路径；未装配 GrowthPrompt 且无成长段时保持旧路径完全兼容。
func (p *FourZonePrompt) UseFourZone() bool {
	return p != nil && p.Active
}

// RenderCanonical 输出与真实模型请求一致的四区规范文本，供 Snapshot.Rendered 与可解释面板统一留证。
func (p *FourZonePrompt) RenderCanonical() string {
	if p == nil {
		return ""
	}
	parts := make([]string, 0, 2)
	if z1 := strings.TrimSpace(p.Zone1Static); z1 != "" {
		parts = append(parts, z1)
	}
	if rest := strings.TrimSpace(p.BuildFlatUserPrompt("")); rest != "" {
		parts = append(parts, rest)
	}
	return strings.Join(parts, "\n\n")
}

// Zone1System 返回用于推理 System 槽位的 Zone 1 静态冻结文本；避免重复拼接人格核心。
func (p *FourZonePrompt) Zone1System(fallbackSystem string) string {
	fallbackSystem = strings.TrimSpace(fallbackSystem)
	if p == nil || strings.TrimSpace(p.Zone1Static) == "" {
		return fallbackSystem
	}
	if p.hasPersonaSection || fallbackSystem == "" {
		return p.Zone1Static
	}
	return fallbackSystem + "\n\n" + p.Zone1Static
}

// PrefixBytesBeforeBreakpoint1 返回截至 Breakpoint 1（Zone 1 末尾）的规范字节流。
func (p *FourZonePrompt) PrefixBytesBeforeBreakpoint1(fallbackSystem string) []byte {
	return []byte("Z1\x00" + p.Zone1System(fallbackSystem) + "\x00")
}

// PrefixBytesBeforeBreakpoint2 返回截至 Breakpoint 2（Zone 1 + Zone 2 + Zone 3 末尾）的规范字节流。
// 同一会话内推进时间与变动 Zone 4 动态尾注时，第 k 轮字节流必为第 k+1 轮的精确前缀。
func (p *FourZonePrompt) PrefixBytesBeforeBreakpoint2(fallbackSystem string) []byte {
	var b strings.Builder
	b.WriteString("Z1\x00")
	b.WriteString(p.Zone1System(fallbackSystem))
	b.WriteString("\x00Z2\x00")
	if p != nil {
		b.WriteString(p.Zone2Session)
	}
	b.WriteString("\x00Z3\x00")
	if p != nil {
		for _, h := range p.Zone3History {
			b.WriteString(h.Role)
			b.WriteByte(0x1f)
			b.WriteString(h.Content)
			b.WriteByte(0x1e)
		}
	}
	return []byte(b.String())
}

// RenderDynamicTurn 拼接 Breakpoint 2 之后的动态尾注（<= 900 tokens）、关键安全护栏与当前用户请求。
func (p *FourZonePrompt) RenderDynamicTurn(taskSuffix string) string {
	parts := make([]string, 0, 4)
	if p != nil {
		if z4 := strings.TrimSpace(p.Zone4Dynamic); z4 != "" {
			parts = append(parts, z4)
		}
		if guard := strings.TrimSpace(p.MandatoryGuard); guard != "" {
			parts = append(parts, guard)
		}
		if req := strings.TrimSpace(p.CurrentUserRequest); req != "" {
			parts = append(parts, req)
		}
	}
	if suffix := strings.TrimSpace(taskSuffix); suffix != "" {
		parts = append(parts, suffix)
	}
	return strings.Join(parts, "\n\n")
}

// BuildMessages 生成按四区布局与双缓存断点排列的 OpenAI 兼容消息序列。
func (p *FourZonePrompt) BuildMessages(fallbackSystem, taskSuffix string) ([]reasoner.Message, []int) {
	if p == nil {
		return []reasoner.Message{
			{Role: "system", Content: strings.TrimSpace(fallbackSystem)},
			{Role: "user", Content: strings.TrimSpace(taskSuffix)},
		}, []int{0, 0}
	}
	msgs := make([]reasoner.Message, 0, len(p.Zone3History)+3)
	msgs = append(msgs, reasoner.Message{Role: "system", Content: p.Zone1System(fallbackSystem)})
	bp1 := 0
	if z2 := strings.TrimSpace(p.Zone2Session); z2 != "" {
		msgs = append(msgs, reasoner.Message{Role: "system", Content: z2})
	}
	for _, h := range p.Zone3History {
		msgs = append(msgs, reasoner.Message{Role: h.Role, Content: h.Content})
	}
	bp2 := len(msgs) - 1
	msgs = append(msgs, reasoner.Message{Role: "user", Content: p.RenderDynamicTurn(taskSuffix)})
	return msgs, []int{bp1, bp2}
}

// BuildFlatUserPrompt 为单轮文本 Reasoner / JSON ReAct 生成保持 Zone 2 -> Zone 3 -> Zone 4 -> 当前请求顺序的 User 文本。
func (p *FourZonePrompt) BuildFlatUserPrompt(taskSuffix string) string {
	if p == nil {
		return strings.TrimSpace(taskSuffix)
	}
	parts := make([]string, 0, 4)
	if z2 := strings.TrimSpace(p.Zone2Session); z2 != "" {
		parts = append(parts, z2)
	}
	if len(p.Zone3History) > 0 {
		lines := make([]string, 0, len(p.Zone3History))
		for _, h := range p.Zone3History {
			prefix := "用户"
			if h.Role == "assistant" {
				prefix = "我"
			}
			lines = append(lines, prefix+"："+h.Content)
		}
		parts = append(parts, "## 对话历史\n"+strings.Join(lines, "\n"))
	}
	if dyn := p.RenderDynamicTurn(taskSuffix); dyn != "" {
		parts = append(parts, dyn)
	}
	return strings.Join(parts, "\n\n")
}

// BuildFourZonePrompt 严格基于编译器预算与过滤后的 included 段及独立授权状态构建 V4-M4 §4 四区布局。
// 严禁读取绕过编译器预算/裁剪/过滤的原始段数据；
// 保证：
// 1. 授权复核独立于段文本与预算裁剪：启用 4-Zone 时未复核或查询失败一律 fail-closed 拒绝私聊历史；
// 2. Zone 1 静态冻结（Safety/Constitution/Persona/PersonaSnapshot/ChannelRules/ToolSchemas）不含时间戳与动态状态；
// 3. Zone 2 会话冻结关系（L3_RELATION）经受众与版本指纹校验；
// 4. Zone 3 仅消费受编译器预算控制的 SectionRecent 结构化历史，按显式窗口换代（HistoryEpochSize）与 token 预算控制且跨用户严格隔离；
// 5. Zone 4 动态尾注（当前时间 + M3.5 自状态栏 + L5_STATE + Top-K 召回）总计硬上限 <= 900 tokens，程序性经验逐条重包装或整段舍弃；
// 6. 关键安全段（Safety/Constitution/Pinned/Policy）与当前用户请求（Trigger）永不因 Zone 4 900 token 裁剪而被截断。
func BuildFourZonePrompt(req Request, included []SectionData, auth FourZoneAuthState) *FourZonePrompt {
	includedBySection := make(map[Section]SectionData, len(included))
	for _, d := range included {
		includedBySection[d.Section] = d
	}

	plan := &FourZonePrompt{
		Active:        auth.Active,
		Zone3Budget:   MaxZone3HistoryTokens,
		Zone4Budget:   MaxDynamicSuffixTokens,
		SessionScope:  auth.Scope,
		Zone2CacheHit: auth.CacheHit,
	}

	if d, ok := includedBySection[SectionPersonaSnapshot]; ok && strings.TrimSpace(d.Text) != "" {
		plan.Active = true
	}
	if relData, ok := includedBySection[SectionSessionRelation]; ok {
		if payload, ok := relData.Payload.(SessionRelationPayload); ok {
			if !auth.ScopeChecked && (payload.Active || strings.TrimSpace(relData.Text) != "") {
				auth.ScopeChecked = true
				auth.Scope = payload.Scope
				auth.PrivateVerified = payload.Scope.PrivateVerified
				auth.CacheHit = payload.CacheHit
				plan.SessionScope = payload.Scope
				plan.Zone2CacheHit = payload.CacheHit
			}
			if payload.Active {
				plan.Active = true
			}
		}
		if strings.TrimSpace(relData.Text) != "" {
			plan.Active = true
			plan.Zone2Session = formatPromptSection(SectionSessionRelation, relData.Text)
		}
	}
	if l5Data, ok := includedBySection[SectionL5State]; ok && strings.TrimSpace(l5Data.Text) != "" {
		plan.Active = true
	}

	// Zone 1: Static Frozen（仅消费编译器纳入的 included 段）
	var z1Parts []string
	zone1Sections := []Section{
		SectionSafety,
		SectionConstitution,
		SectionPersona,
		SectionPersonaSnapshot,
		SectionChannelRules,
		SectionToolSchemas,
	}
	for _, sec := range zone1Sections {
		data, ok := includedBySection[sec]
		if !ok || strings.TrimSpace(data.Text) == "" {
			continue
		}
		if sec == SectionPersona {
			plan.hasPersonaSection = true
		}
		if sec == SectionPersonaSnapshot {
			if snap, ok := data.Payload.(GrowthStaticSnapshot); ok {
				plan.StaticSnapshotID = snap.SnapshotID
				plan.StaticSnapshotSHA256 = snap.ContentSHA256
			}
		}
		z1Parts = append(z1Parts, formatPromptSection(sec, data.Text))
	}
	plan.Zone1Static = strings.Join(z1Parts, "\n\n")

	// Zone 3: 受编译器预算与过滤控制的结构化历史（独立授权 fail-closed + 显式窗口换代 + 跨用户隔离）
	allowPrivateHistory := !plan.Active || (auth.ScopeChecked && auth.PrivateVerified)
	var budgetedTurns []RecentTurn
	if recentData, ok := includedBySection[SectionRecent]; ok {
		if turns, ok := recentData.Payload.([]RecentTurn); ok {
			budgetedTurns = turns
		}
	}
	plan.Zone3History, plan.Zone3Epoch, plan.Zone3Tokens = buildAppendOnlyHistory(req, budgetedTurns, allowPrivateHistory, MaxZone3HistoryTokens)

	// Zone 4: Dynamic Suffix（严格基于 included 段组装，时间 + M3.5 状态栏 + L5_STATE + 召回总计 <= 900 tokens）
	plan.Zone4Dynamic, plan.Zone4Tokens, plan.Zone4Truncated = buildZone4Dynamic(req, includedBySection, MaxDynamicSuffixTokens)

	// Current Turn Mandatory Safety Guard（Pinned + Policy，独立于 Zone 4 900 token 裁剪上限）
	var guardParts []string
	for _, sec := range []Section{SectionPinned, SectionPolicy} {
		data, ok := includedBySection[sec]
		if !ok || strings.TrimSpace(data.Text) == "" {
			continue
		}
		guardParts = append(guardParts, formatPromptSection(sec, data.Text))
	}
	plan.MandatoryGuard = strings.Join(guardParts, "\n\n")

	// Current User Request（Trigger，独立于 Zone 4 900 token 裁剪上限）
	if trig, ok := includedBySection[SectionTrigger]; ok && strings.TrimSpace(trig.Text) != "" {
		plan.CurrentUserRequest = formatPromptSection(SectionTrigger, trig.Text)
	}

	// 记录显式缓存断点与对应前缀摘要
	bp2Index := 0
	if strings.TrimSpace(plan.Zone2Session) != "" {
		bp2Index++
	}
	bp2Index += len(plan.Zone3History)
	plan.Breakpoints = []CacheBreakpoint{
		{
			Name:         BreakpointStaticFrozen,
			MessageIndex: 0,
			PrefixSHA256: sha256Hex(plan.PrefixBytesBeforeBreakpoint1("")),
		},
		{
			Name:         BreakpointHistoryAppendOnly,
			MessageIndex: bp2Index,
			PrefixSHA256: sha256Hex(plan.PrefixBytesBeforeBreakpoint2("")),
		},
	}
	return plan
}

func formatPromptSection(sec Section, text string) string {
	return "## " + sectionTitle(sec) + "\n" + strings.TrimSpace(text)
}

func buildAppendOnlyHistory(req Request, turns []RecentTurn, allowPrivate bool, tokenBudget int) ([]HistoryMessage, int, int) {
	if len(turns) == 0 {
		return nil, 0, 0
	}
	aud := req.Audience
	if !allowPrivate {
		aud.Private = false
	}
	triggerIDs := make(map[string]struct{})
	if req.Opportunity != nil {
		for _, id := range req.Opportunity.EventIDs {
			if id = strings.TrimSpace(id); id != "" {
				triggerIDs[id] = struct{}{}
			}
		}
		for _, tr := range req.Opportunity.Triggers {
			if id := strings.TrimSpace(tr.EventID); id != "" {
				triggerIDs[id] = struct{}{}
			}
		}
	}
	eligible := make([]HistoryMessage, 0, len(turns))
	for _, turn := range turns {
		if turn.EventID != "" {
			if _, isTrigger := triggerIDs[turn.EventID]; isTrigger {
				continue
			}
		}
		text := strings.TrimSpace(turn.Text)
		if text == "" {
			continue
		}
		if turn.Kind != "" && turn.Kind != event.KindMessage && turn.Kind != event.KindActionSent {
			continue
		}
		isSelf := turn.Self || (req.SelfID != "" && turn.ActorID == req.SelfID) || turn.Kind == event.KindActionSent
		scope := turn.Scope
		if scope == "" {
			if req.Audience.Private {
				scope = event.ScopeUserPrivate
			} else {
				scope = event.ScopeRoom
			}
		}
		ownerID := turn.ActorID
		if isSelf && scope == event.ScopeUserPrivate {
			ownerID = turn.AddresseeID
		}
		if !event.Visible(scope, ownerID, aud) {
			continue
		}
		// 私聊会话跨用户严格隔离：仅允许当前受众本人消息与明确发给当前受众的自发回复进入 Zone 3。
		if aud.Private && aud.ActorID != "" {
			if isSelf {
				if turn.AddresseeID != aud.ActorID {
					continue
				}
			} else if turn.ActorID != aud.ActorID {
				continue
			}
		}
		if isSelf {
			eligible = append(eligible, HistoryMessage{
				EventID: turn.EventID,
				Role:    "assistant",
				Content: text,
			})
			continue
		}
		name := strings.TrimSpace(turn.ActorName)
		if name == "" {
			name = strings.TrimSpace(turn.ActorID)
		}
		content := text
		if name != "" {
			content = name + "：" + text
		}
		eligible = append(eligible, HistoryMessage{
			EventID: turn.EventID,
			Role:    "user",
			Content: content,
		})
	}
	if len(eligible) == 0 {
		return nil, 0, 0
	}

	// 显式固定窗口换代（HistoryEpochSize）：同代次内严格追加不发生逐轮前移漂移，超上限整代次切换。
	epoch := 0
	if len(eligible) > HistoryEpochSize {
		epoch = (len(eligible) - 1) / HistoryEpochSize
		eligible = eligible[epoch*HistoryEpochSize:]
	}
	if tokenBudget <= 0 {
		tokenBudget = MaxZone3HistoryTokens
	}
	tokens := historyMessagesTokens(eligible)
	if tokens > tokenBudget {
		// 若单代次总 token 仍超出上限，整批换代至可容纳的最新后缀，避免单条截断破坏语义。
		epoch++
		kept := make([]HistoryMessage, 0, len(eligible))
		used := 0
		for i := len(eligible) - 1; i >= 0; i-- {
			cost := EstimateTokens(eligible[i].Content) + 2
			if used+cost > tokenBudget {
				break
			}
			kept = append(kept, eligible[i])
			used += cost
		}
		for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
			kept[i], kept[j] = kept[j], kept[i]
		}
		eligible = kept
		tokens = historyMessagesTokens(eligible)
	}
	return eligible, epoch, tokens
}

func historyMessagesTokens(msgs []HistoryMessage) int {
	total := 0
	for _, m := range msgs {
		total += EstimateTokens(m.Content) + 2
	}
	return total
}

var utc8Location = time.FixedZone("UTC+8", 8*3600)

func buildZone4Dynamic(req Request, includedBySection map[Section]SectionData, budget int) (string, int, bool) {
	if budget <= 0 {
		budget = MaxDynamicSuffixTokens
	}
	var b strings.Builder
	anyTruncated := false

	// 1. 当前时间与环境节律（严格限定在 Zone 4，防止时间变化扰动 Zone 1-3）
	var timeLines []string
	if !req.Now.IsZero() {
		timeLines = append(timeLines, fmt.Sprintf("当前时间：%s", req.Now.In(utc8Location).Format("2006-01-02 15:04:05 -0700")))
	}
	var temporalRecallLines []string
	if td, ok := includedBySection[SectionTemporal]; ok && strings.TrimSpace(td.Text) != "" {
		rawLines := td.Lines
		if len(rawLines) == 0 {
			rawLines = strings.Split(strings.TrimSpace(td.Text), "\n")
		}
		for _, line := range rawLines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if strings.HasPrefix(trimmed, "当前时间节律：") {
				timeLines = append(timeLines, trimmed)
			} else {
				temporalRecallLines = append(temporalRecallLines, trimmed)
			}
		}
	}
	if len(timeLines) > 0 {
		if _, trunc := appendZone4Block(&b, "当前时间与环境", strings.Join(timeLines, "\n"), timeLines, budget); trunc {
			anyTruncated = true
		}
	}

	// 2. M3.5 2-3 行固定槽位自状态栏（BL-04）与 L5_STATE 瞬时状态
	for _, sec := range []Section{SectionSelf, SectionL5State} {
		if d, ok := includedBySection[sec]; ok && strings.TrimSpace(d.Text) != "" {
			if _, trunc := appendZone4Block(&b, sectionTitle(sec), d.Text, d.Lines, budget); trunc {
				anyTruncated = true
			}
		}
	}

	// 3. 本轮活跃动态上下文（临时注入、工具证据、场景摘要、附图、感知）
	for _, sec := range []Section{SectionInjection, SectionTools, SectionScene, SectionAttachments, SectionPerception} {
		if d, ok := includedBySection[sec]; ok && strings.TrimSpace(d.Text) != "" {
			if _, trunc := appendZone4Block(&b, sectionTitle(sec), d.Text, d.Lines, budget); trunc {
				anyTruncated = true
			}
		}
	}

	// 4. 本轮 Top-K 记忆与经验召回（严格按剩余预算裁剪，确保 Zone 4 总计 <= 900 tokens）
	if d, ok := includedBySection[SectionMemory]; ok && strings.TrimSpace(d.Text) != "" {
		if _, trunc := appendZone4Block(&b, sectionTitle(SectionMemory), d.Text, d.Lines, budget); trunc {
			anyTruncated = true
		}
	}
	if len(temporalRecallLines) > 0 {
		if _, trunc := appendZone4Block(&b, sectionTitle(SectionTemporal), strings.Join(temporalRecallLines, "\n"), temporalRecallLines, budget); trunc {
			anyTruncated = true
		}
	}
	if d, ok := includedBySection[SectionProceduralLessons]; ok && strings.TrimSpace(d.Text) != "" {
		if _, trunc := appendZone4ProceduralLessons(&b, d, budget); trunc {
			anyTruncated = true
		}
	}
	for _, sec := range []Section{SectionHistory, SectionParticipants, SectionKnowledge} {
		if d, ok := includedBySection[sec]; ok && strings.TrimSpace(d.Text) != "" {
			if _, trunc := appendZone4Block(&b, sectionTitle(sec), d.Text, d.Lines, budget); trunc {
				anyTruncated = true
			}
		}
	}

	out := b.String()
	tokens := EstimateTokens(out)
	if tokens > budget {
		out = truncateToTokens(out, budget)
		tokens = EstimateTokens(out)
		anyTruncated = true
	}
	return out, tokens, anyTruncated
}

// appendZone4ProceduralLessons 在 Zone 4 剩余预算内逐条以完整 <procedural_lessons> 标签与 L0 优先声明重新包装；
// 若连完整包装后的第 1 条也放不下，则整段舍弃，严禁输出裸 Lines 或截断参考指引。
func appendZone4ProceduralLessons(b *strings.Builder, d SectionData, budget int) (added bool, truncated bool) {
	if budget <= 0 {
		return false, true
	}
	prefix := "## " + sectionTitle(SectionProceduralLessons) + "\n"
	if b.Len() > 0 {
		prefix = "\n\n" + prefix
	}
	base := b.String()

	lines := d.Lines
	if len(lines) == 0 {
		if views, ok := d.Payload.([]ProceduralLessonView); ok && len(views) > 0 {
			_, lines, _, _ = FormatProceduralLessons(views)
		}
	}
	if len(lines) == 0 {
		body := strings.TrimSpace(d.Text)
		if body == "" {
			return false, false
		}
		if EstimateTokens(base+prefix+body) <= budget {
			b.WriteString(prefix)
			b.WriteString(body)
			return true, false
		}
		return false, true
	}

	var best string
	keptCount := 0
	for k := 1; k <= len(lines); k++ {
		wrapped := wrapProceduralLessonsBlock(lines[:k])
		if EstimateTokens(base+prefix+wrapped) > budget {
			break
		}
		best = wrapped
		keptCount = k
	}
	if keptCount == 0 {
		return false, true
	}
	b.WriteString(prefix)
	b.WriteString(best)
	return true, keptCount < len(lines)
}

func appendZone4Block(b *strings.Builder, title, text string, lines []string, budget int) (added bool, truncated bool) {
	body := strings.TrimSpace(text)
	if body == "" || budget <= 0 {
		return false, false
	}
	prefix := "## " + title + "\n"
	if b.Len() > 0 {
		prefix = "\n\n" + prefix
	}
	base := b.String()
	if EstimateTokens(base+prefix+body) <= budget {
		b.WriteString(prefix)
		b.WriteString(body)
		return true, false
	}
	if len(lines) > 0 {
		kept := make([]string, 0, len(lines))
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			cand := strings.Join(append(kept, line), "\n")
			if EstimateTokens(base+prefix+cand) > budget {
				break
			}
			kept = append(kept, line)
		}
		if len(kept) > 0 {
			b.WriteString(prefix)
			b.WriteString(strings.Join(kept, "\n"))
			return true, true
		}
		body = strings.TrimSpace(lines[0])
	}
	runes := []rune(body)
	low, high := 0, len(runes)
	for low < high {
		mid := (low + high + 1) / 2
		if EstimateTokens(base+prefix+string(runes[:mid])) <= budget {
			low = mid
		} else {
			high = mid - 1
		}
	}
	if low <= 0 {
		return false, true
	}
	snippet := strings.TrimSpace(string(runes[:low]))
	if snippet == "" || EstimateTokens(base+prefix+snippet) > budget {
		return false, true
	}
	b.WriteString(prefix)
	b.WriteString(snippet)
	return true, true
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
