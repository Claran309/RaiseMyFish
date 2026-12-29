// Package context 定义唯一上下文快照、provider 端口、预算与渲染。
package context

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/social"
)

// Section 是固定上下文槽位，渲染顺序由 renderOrder 决定。
type Section string

const (
	SectionSafety            Section = "safety"
	SectionConstitution      Section = "constitution"
	SectionToolSchemas       Section = "tool_schemas"
	SectionChannelRules      Section = "channel_rules"
	SectionPersona           Section = "persona"
	SectionPersonaSnapshot   Section = "persona_snapshot"
	SectionTemporal          Section = "temporal"
	SectionSessionRelation   Section = "session_relation"
	SectionSelf              Section = "self"
	SectionL5State           Section = "l5_state"
	SectionScene             Section = "scene"
	SectionInjection         Section = "temporary_injection"
	SectionPinned            Section = "pinned"
	SectionTrigger           Section = "trigger"
	SectionAttachments       Section = "message_images"
	SectionParticipants      Section = "participants"
	SectionPerception        Section = "perception"
	SectionMemory            Section = "memory"
	SectionHistory           Section = "time_scoped_history"
	SectionKnowledge         Section = "knowledge"
	SectionRecent            Section = "recent"
	SectionTools             Section = "tools"
	SectionPolicy            Section = "policy"
	SectionProceduralLessons Section = "procedural_lessons"
)

// Priority 是预算顺序，独立于模型看到的段落顺序。
func Priority(s Section) int {
	switch s {
	case SectionPolicy:
		return 47
	case SectionTools:
		return 48
	case SectionKnowledge:
		return 85
	case SectionProceduralLessons:
		return 88
	default:
		return renderOrder(s)
	}
}

func renderOrder(s Section) int {
	switch s {
	case SectionSafety:
		return 0
	case SectionConstitution:
		return 5
	case SectionToolSchemas:
		return 15
	case SectionChannelRules:
		return 16
	case SectionPersona:
		return 10
	case SectionPersonaSnapshot:
		return 12
	case SectionTemporal:
		return 17
	case SectionSessionRelation:
		return 18
	case SectionSelf:
		return 20
	case SectionL5State:
		return 22
	case SectionScene:
		return 30
	case SectionInjection:
		return 35
	case SectionPinned:
		return 40
	case SectionTrigger:
		return 45
	case SectionAttachments:
		return 46
	case SectionParticipants:
		return 50
	case SectionPerception:
		return 55
	case SectionMemory:
		return 60
	case SectionHistory:
		return 58
	case SectionKnowledge:
		return 70
	case SectionRecent:
		return 80
	case SectionTools:
		return 90
	case SectionPolicy:
		return 100
	case SectionProceduralLessons:
		return 105
	default:
		return 110
	}
}

// Mandatory 表示预算再紧也不能丢的段。
func Mandatory(s Section) bool {
	switch s {
	case SectionSafety, SectionConstitution, SectionPersona, SectionScene, SectionPinned, SectionTrigger:
		return true
	default:
		return false
	}
}

// Request 是编译一次上下文所需的只读输入。
type Request struct {
	SkillsCatalog, AAnchor                          string
	MaxPromptTokens, Zone2MaxTokens, Zone3MaxTokens int
	Compaction                                      *CompactionSnapshot
	Calibrator                                      *TokenCalibrator
	// PrivateMemoryAuthorized 仅用于长期私密资料，当前会话属性由 Audience.Private 表达。
	PrivateMemoryAuthorized bool
	ToolSchemas             string
	ChannelRules            string
	SnapshotID              string
	ThreadID                string
	EventSeq                int64
	Scene                   scene.Scene
	Audience                event.Audience
	SelfID                  string
	SelfNames               []string
	OwnerIDs                []string
	Opportunity             *Opportunity
	Now                     time.Time
	ToolEvidence            []ToolEvidence
	Perception              []perception.Observation
	MessageImages           *MessageImageEvidence
}

// IsOwnerActor 判断 actorID 是否严格命中配置的主人 ID 列表（不做子串或模糊匹配）。
func IsOwnerActor(actorID string, ownerIDs []string) bool {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return false
	}
	for _, ownerID := range ownerIDs {
		if strings.TrimSpace(ownerID) == actorID {
			return true
		}
	}
	return false
}

// CanReadInternalPresence 判断本次上下文受众是否有权读取系统级内部离线原因。
// 仅授权控制面（operator）或已认证的主人私聊（dm/qq 且 Private=true 且 ActorID 严格命中 OwnerIDs）可见；
// 公开通道、普通私聊与后台共享（含 system 或空通道）一律不可见。
func (r Request) CanReadInternalPresence() bool {
	if r.Audience.Channel == event.ChannelOperator {
		return true
	}
	if !r.Audience.Private {
		return false
	}
	if r.Audience.Channel != event.ChannelDM && r.Audience.Channel != event.ChannelQQ {
		return false
	}
	return IsOwnerActor(r.Audience.ActorID, r.OwnerIDs)
}

// MessageImageEvidence 是只用于本轮回复的消息附件证据。
type MessageImageEvidence struct {
	EventID     string
	Description string
	Total       int
	Read        int
}

// Opportunity 是上下文编译所需的注意力投影，避免 core/context import attention。
type Opportunity struct {
	ID            string
	AddresseeID   string
	AddresseeName string
	Topic         string
	EventIDs      []string
	Salience      float64
	Mode          action.Mode
	Reason        string
	Deadline      time.Time
	MergeReason   string
	Triggers      []Trigger
}

// Trigger 是本轮必须回应的事件投影，不允许 worker 从 scene 最新消息猜测。
type Trigger struct {
	EventID    string    `json:"event_id"`
	Text       string    `json:"text"`
	ActorID    string    `json:"actor_id"`
	ActorName  string    `json:"actor_name"`
	OccurredAt time.Time `json:"occurred_at"`
}

// ItemRef 是 manifest 中可回查的来源。
type ItemRef struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
}

// SectionData 是 provider 输出。
type SectionData struct {
	Lines     []string // 与 Items 一一对应的完整条目，允许按条裁剪
	Section   Section
	Text      string
	Items     []ItemRef
	Payload   any
	Tokens    int
	Truncated bool
	Mandatory bool
}

// Provider 只聚合自己的领域数据，不写 SQL、不访问平台 SDK。
type Provider interface {
	Section() Section
	Provide(context.Context, Request) (SectionData, error)
}

// SelfCard 是自我层在本次上下文中的投影。
type SelfCard struct {
	Name          string
	State         self.State
	Presence      self.PresenceInterval
	Gap           *self.Gap
	Narrative     string
	RecentActions []scene.SelfAction
	Commitments   []self.Commitment
}

// ParticipantCard 是被点名者/高显著参与者的关系卡。
type ParticipantCard struct {
	ActorID      string
	DisplayName  string
	Alias        string
	Relationship self.Relationship
	Facts        []string
}

// RecentTurn 是本线程最近原文。
type RecentTurn struct {
	PersonID    string
	Alias       string
	Seq         int64
	Attempt     bool
	ToolCalls   []HistoryToolCall
	ToolCallID  string
	ThreadID    string
	EventID     string
	ActorID     string
	ActorName   string
	AddresseeID string
	Scope       event.Scope
	Kind        event.Kind
	Text        string
	At          time.Time
	Self        bool
}

// ToolEvidence 是本轮允许进入上下文的工具证据。
type ToolEvidence struct {
	Tool     string
	Summary  string
	SourceID string
	Verified bool
}

// BudgetSection 是每段预算与裁剪结果。
type BudgetSection struct {
	Section   Section `json:"section"`
	Priority  int     `json:"priority"`
	Estimated int     `json:"estimated_tokens"`
	Included  bool    `json:"included"`
	Truncated bool    `json:"truncated"`
}

// BudgetManifest 是上下文预算的可解释记录。
type BudgetManifest struct {
	MaxTokens  int             `json:"max_tokens"`
	UsedTokens int             `json:"used_tokens"`
	Sections   []BudgetSection `json:"sections"`
	Dropped    []Section       `json:"dropped,omitempty"`
}

// Manifest 是“为什么这样回复”的可回查清单。
type Manifest struct {
	SnapshotID        string            `json:"snapshot_id"`
	ThreadID          string            `json:"thread_id"`
	EventSeq          int64             `json:"event_seq"`
	SceneVersion      int64             `json:"scene_version"`
	Opportunity       string            `json:"opportunity_id"`
	Items             []ItemRef         `json:"items"`
	AppliedInjections []InjectionRef    `json:"applied_injections,omitempty"`
	PolicyHints       []string          `json:"policy_hints"`
	Budget            BudgetManifest    `json:"budget"`
	Degraded          []ProviderFailure `json:"degraded,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
}

// ProviderFailure 是非 mandatory provider 的可解释失败记录。
type ProviderFailure struct {
	Section Section `json:"section"`
	Code    string  `json:"code"`
}

// Snapshot 是每次生成唯一的意识快照；Rendered 不写日志。
type Snapshot struct {
	ID                string
	ThreadID          string
	EventSeq          int64
	SceneVersion      int64
	CreatedAt         time.Time
	SelfCard          SelfCard
	SceneDigest       string
	AppliedInjections []TemporaryInjection
	Participants      []ParticipantCard
	Perception        []perception.Observation
	PinnedFacts       []memory.PinnedFact
	Triggers          []Trigger
	MergeReason       string
	MemoryBrief       memory.Brief
	KnowledgeBrief    string
	RecentTurns       []RecentTurn
	ToolEvidence      []ToolEvidence
	PolicyHints       []string
	ProceduralLessons []ProceduralLessonView
	Social            []social.Observation
	Budget            BudgetManifest
	Manifest          Manifest
	Rendered          string
	PromptPlan        *FourZonePrompt
}

// Compiler 负责聚合、排序、预算与渲染，不持有 repository。
type Compiler struct {
	providers []Provider
	renderer  Renderer
	maxTokens int
	now       func() time.Time
}

// NewCompiler 构造上下文编译器。
func NewCompiler(providers []Provider, renderer Renderer, maxTokens int, now func() time.Time) (*Compiler, error) {
	if len(providers) == 0 {
		return nil, errors.New("上下文 provider 不能为空")
	}
	if renderer == nil {
		renderer = DefaultRenderer{}
	}
	if maxTokens <= 0 {
		maxTokens = 32768
	}
	if now == nil {
		now = time.Now
	}
	seen := map[Section]struct{}{}
	for _, p := range providers {
		if p == nil {
			return nil, errors.New("上下文 provider 不能为 nil")
		}
		if _, ok := seen[p.Section()]; ok {
			return nil, fmt.Errorf("上下文段重复：%s", p.Section())
		}
		seen[p.Section()] = struct{}{}
	}
	return &Compiler{providers: providers, renderer: renderer, maxTokens: maxTokens, now: now}, nil
}

// Compile 聚合全部 provider，按优先级与预算裁剪，并生成可解释快照。
func (c *Compiler) Compile(ctx context.Context, req Request) (Snapshot, error) {
	if req.Now.IsZero() {
		req.Now = c.now().UTC()
	}
	if req.ThreadID == "" {
		return Snapshot{}, errors.New("上下文线程不能为空")
	}
	if req.MaxPromptTokens <= 0 || req.MaxPromptTokens > c.maxTokens {
		req.MaxPromptTokens = c.maxTokens
	}
	ctx = WithGrowthCompileMemo(ctx)
	providerList := append([]Provider(nil), c.providers...)
	sort.SliceStable(providerList, func(i, j int) bool {
		return Priority(providerList[i].Section()) < Priority(providerList[j].Section())
	})
	datas := make([]SectionData, 0, len(providerList))
	var failures []ProviderFailure
	var growthAuth FourZoneAuthState
	for _, p := range providerList {
		data, err := p.Provide(ctx, req)
		if err != nil {
			if Mandatory(p.Section()) {
				return Snapshot{}, fmt.Errorf("必需上下文段 %s 失败：%w", p.Section(), err)
			}
			// 成长/关系段失败时标记 4-Zone 激活但授权未复核（fail-closed），仅保留来源核验通过的当前私聊滑窗。
			if p.Section() == SectionSessionRelation || p.Section() == SectionPersonaSnapshot || p.Section() == SectionL5State {
				growthAuth.Active = true
			}
			failures = append(failures, ProviderFailure{Section: p.Section(), Code: "provider_failed"})
			continue
		}
		if data.Section == "" {
			data.Section = p.Section()
		}
		if data.Section == SectionRecent {
			data = withoutDrafts(data)
		}
		if data.Tokens <= 0 {
			data.Tokens = EstimateTokens(data.Text)
		}
		if !data.Mandatory {
			data.Mandatory = Mandatory(data.Section)
		}
		// 授权复核结果与文本/预算完全解耦：在预算裁剪前捕获受众复核状态，避免被丢弃后回退为未复核放行。
		switch data.Section {
		case SectionSessionRelation:
			if payload, ok := data.Payload.(SessionRelationPayload); ok && (payload.Active || strings.TrimSpace(data.Text) != "") {
				growthAuth.Active = true
				growthAuth.ScopeChecked = true
				growthAuth.Scope = payload.Scope
				growthAuth.PrivateVerified = payload.Scope.PrivateVerified
				growthAuth.CacheHit = payload.CacheHit
			} else if strings.TrimSpace(data.Text) != "" {
				growthAuth.Active = true
			}
		case SectionPersonaSnapshot, SectionL5State:
			if strings.TrimSpace(data.Text) != "" {
				growthAuth.Active = true
			}
		}
		datas = append(datas, data)
	}
	if req.checkpoint(growthAuth) != nil {
		growthAuth.Active = true
	}
	if growthAuth.Active {
		for i := range datas {
			switch datas[i].Section {
			case SectionChannelRules, SectionPersonaSnapshot, SectionPolicy:
				datas[i].Mandatory = true
			}
		}
	}
	// 先保障所有必需段，再分配可选段。静态前缀的展示顺序由渲染器决定。
	sort.SliceStable(datas, func(i, j int) bool {
		if datas[i].Mandatory != datas[j].Mandatory {
			return datas[i].Mandatory
		}
		if growthAuth.Active && !datas[i].Mandatory {
			// 先预留稳定关系与历史，避免检索结果挤掉会话尾部。
			rank := func(s Section) int {
				switch s {
				case SectionSessionRelation:
					return 0
				case SectionRecent:
					return 1
				}
				return 2
			}
			if rank(datas[i].Section) != rank(datas[j].Section) {
				return rank(datas[i].Section) < rank(datas[j].Section)
			}
		}
		return Priority(datas[i].Section) < Priority(datas[j].Section)
	})
	included := make([]SectionData, 0, len(datas))
	used := 0
	budgetLimit := req.MaxPromptTokens
	if budgetLimit > 100 {
		budgetLimit -= budgetLimit / 10
	}
	budget := BudgetManifest{MaxTokens: req.MaxPromptTokens}
	for _, data := range datas {
		if growthAuth.Active && data.Section == SectionToolSchemas {
			budget.Dropped = append(budget.Dropped, data.Section)
			continue
		}
		remaining := budgetLimit - used
		if growthAuth.Active && data.Section == SectionRecent {
			cap := req.Zone2MaxTokens
			if cap <= 0 {
				cap = MaxZone3HistoryTokens
			}
			remaining = min(remaining, cap)
		}
		if growthAuth.Active && data.Mandatory && data.Section != SectionScene && (max(data.Tokens, EstimateTokens(data.Text)) > remaining || data.Truncated) {
			return Snapshot{}, fmt.Errorf("上下文预算无法完整保留 %s", data.Section)
		}
		if data.Section == SectionConstitution && (data.Truncated || (data.Text != "" && max(data.Tokens, EstimateTokens(data.Text)) > remaining)) {
			return Snapshot{}, errors.New("上下文预算无法完整保留宪法")
		}
		if !data.Mandatory && data.Tokens > remaining {
			data = trimEntries(data, remaining)
		}
		include := data.Mandatory || (data.Tokens <= remaining && (data.Text != "" || !data.Truncated))
		if include && data.Tokens > remaining {
			data.Text = truncateToTokens(data.Text, remaining)
			data.Tokens = EstimateTokens(data.Text)
			data.Truncated = true
			include = data.Mandatory || data.Text != ""
		}
		entry := BudgetSection{
			Section: data.Section, Priority: Priority(data.Section), Estimated: data.Tokens,
			Included: include, Truncated: data.Truncated,
		}
		budget.Sections = append(budget.Sections, entry)
		if !include {
			budget.Dropped = append(budget.Dropped, data.Section)
			continue
		}
		included = append(included, data)
		used += data.Tokens
	}
	budget.UsedTokens = used
	snap := Snapshot{
		ID: req.SnapshotID, ThreadID: req.ThreadID, EventSeq: req.EventSeq,
		SceneVersion: req.Scene.Version, CreatedAt: req.Now, Budget: budget,
	}
	if snap.ID == "" {
		snap.ID = fmt.Sprintf("ctx-%s-%d", req.ThreadID, req.Now.UnixNano())
	}
	manifest := Manifest{
		SnapshotID: snap.ID, ThreadID: req.ThreadID, EventSeq: req.EventSeq,
		SceneVersion: req.Scene.Version, CreatedAt: req.Now, Budget: budget,
		Degraded: failures,
	}
	if req.Opportunity != nil {
		manifest.Opportunity = req.Opportunity.ID
	}
	for _, data := range included {
		manifest.Items = append(manifest.Items, data.Items...)
	}
	snap.Manifest = manifest
	for _, data := range included {
		switch data.Section {
		case SectionScene:
			snap.SceneDigest = data.Text
			if payload, ok := data.Payload.(ScenePayload); ok {
				snap.Social = payload.Social
			}
		case SectionSelf:
			if payload, ok := data.Payload.(SelfCard); ok {
				if !req.CanReadInternalPresence() {
					payload.Presence.ReasonText = ""
					if payload.Gap != nil {
						gapCopy := *payload.Gap
						gapCopy.InternalText = ""
						payload.Gap = &gapCopy
					}
				}
				snap.SelfCard = payload
			}
		case SectionInjection:
			if payload, ok := data.Payload.([]TemporaryInjection); ok && len(payload) > 0 {
				snap.AppliedInjections = append([]TemporaryInjection(nil), payload...)
				refs := make([]InjectionRef, 0, len(payload))
				for _, inj := range payload {
					refs = append(refs, InjectionRef{
						ID: inj.ID, ThreadID: inj.ThreadID, Kind: inj.Kind,
						Content: inj.Content, ExpiresAt: inj.ExpiresAt,
					})
				}
				snap.Manifest.AppliedInjections = refs
			}
		case SectionPinned:
			if payload, ok := data.Payload.([]memory.PinnedFact); ok {
				snap.PinnedFacts = payload
			}
		case SectionTrigger:
			if payload, ok := data.Payload.(TriggerPayload); ok {
				snap.Triggers = payload.Triggers
				snap.MergeReason = payload.MergeReason
			}
		case SectionParticipants:
			if payload, ok := data.Payload.([]ParticipantCard); ok {
				snap.Participants = payload
			}
		case SectionPerception:
			if payload, ok := data.Payload.([]perception.Observation); ok {
				snap.Perception = payload
			}
		case SectionMemory:
			if snap.MemoryBrief.Items == nil {
				snap.MemoryBrief = memory.Brief{Items: []memory.BriefItem{}}
			}
			if payload, ok := data.Payload.(memory.Brief); ok {
				snap.MemoryBrief = payload
			}
		case SectionKnowledge:
			snap.KnowledgeBrief = data.Text
		case SectionRecent:
			if payload, ok := data.Payload.([]RecentTurn); ok {
				if growthAuth.Active && (!growthAuth.ScopeChecked || !growthAuth.PrivateVerified) {
					filtered := make([]RecentTurn, 0, len(payload))
					for _, turn := range payload {
						if turn.Scope == event.ScopeUserPrivate && !req.currentPrivateTurn(turn) {
							continue
						}
						filtered = append(filtered, turn)
					}
					snap.RecentTurns = filtered
				} else {
					snap.RecentTurns = payload
				}
			}
		case SectionTools:
			if payload, ok := data.Payload.([]ToolEvidence); ok {
				snap.ToolEvidence = payload
			}
		case SectionPolicy:
			if payload, ok := data.Payload.([]string); ok {
				snap.PolicyHints = payload
				snap.Manifest.PolicyHints = append([]string(nil), payload...)
			}
		case SectionProceduralLessons:
			if payload, ok := data.Payload.([]ProceduralLessonView); ok && len(payload) > 0 {
				snap.ProceduralLessons = append([]ProceduralLessonView(nil), payload...)
			}
		}
	}
	snap.PromptPlan = BuildFourZonePrompt(req, included, growthAuth)
	if snap.PromptPlan != nil && snap.PromptPlan.UseFourZone() {
		if snap.PromptPlan.CheckpointOverflow {
			return Snapshot{}, errors.New("会话预算无法完整保留压缩摘要和侧向约束")
		}
		p := snap.PromptPlan
		if EstimateTokens(p.Zone1Static)+EstimateTokens(p.MandatoryGuard)+EstimateTokens(p.CurrentUserRequest) > int(float64(req.MaxPromptTokens)/req.Calibrator.Factor()) {
			return Snapshot{}, errors.New("校准后预算无法完整保留静态前缀与本轮请求")
		}
		snap.Rendered = p.RenderCanonical()
	} else {
		snap.Rendered = c.renderer.Render(snap, included)
	}
	return snap, nil
}

// EstimateTokens 是按 UTF-8 字符估算的保守预算；只用于裁剪，不是计费。
func EstimateTokens(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	runes := utf8.RuneCountInString(text)
	ascii := 0
	for _, r := range text {
		if r < 128 {
			ascii++
		}
	}
	return (runes-ascii+1)/2 + ascii/4
}

func truncateToTokens(text string, maxTokens int) string {
	if maxTokens <= 0 {
		return ""
	}
	text = strings.TrimSpace(text)
	if EstimateTokens(text) <= maxTokens {
		return text
	}
	runes := []rune(text)
	low, high := 0, len(runes)
	for low < high {
		mid := (low + high + 1) / 2
		if EstimateTokens(string(runes[:mid])) <= maxTokens {
			low = mid
		} else {
			high = mid - 1
		}
	}
	return string(runes[:low])
}

// Store 保存上下文快照与 manifest，用于解释与重放。
type Store interface {
	// SaveSnapshot 新建快照，ID 已存在时返回 ErrSnapshotExists。
	SaveSnapshot(context.Context, Snapshot) error
	GetSnapshot(context.Context, string) (Snapshot, error)
	ListSnapshots(context.Context, string, int) ([]Snapshot, error)
}

// ErrNotFound 表示上下文快照不存在。
var ErrNotFound = errors.New("上下文快照不存在")

// ErrSnapshotExists 表示快照 ID 已存在，原快照保持不变。
var ErrSnapshotExists = errors.New("上下文快照已存在")

// ProviderFunc 便于把纯函数 provider 接入编译器。
type ProviderFunc struct {
	Name     Section
	Provider func(context.Context, Request) (SectionData, error)
}

// ScenePayload 是场景段的结构化附加信息。
type ScenePayload struct {
	Social []social.Observation
}

// TriggerPayload 是本轮触发段的结构化载荷。
type TriggerPayload struct {
	Triggers    []Trigger `json:"triggers"`
	MergeReason string    `json:"merge_reason,omitempty"`
}

// Section 实现 Provider。
func (p ProviderFunc) Section() Section { return p.Name }

// Provide 实现 Provider。
func (p ProviderFunc) Provide(ctx context.Context, req Request) (SectionData, error) {
	return p.Provider(ctx, req)
}
