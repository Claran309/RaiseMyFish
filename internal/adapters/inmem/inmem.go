// Package inmem 提供重构期的内存端口实现，用于场景回放、单元测试与故障注入。
package inmem

import (
	"sync"
	"time"

	"RaiseMyFish/internal/adapters/legacy"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/social"
	"RaiseMyFish/internal/core/viewer"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/jobs"
)

// Backend 是共享内存状态与各领域端口的装配。
type Backend struct {
	DB           *database
	EventLog     *EventStore
	Scenes       *SceneStore
	Self         *SelfStore
	Memory       *MemoryStore
	Actions      *ActionLedger
	Attention    *AttentionStore
	Contexts     *ContextStore
	Injections   *InjectionStore
	Social       *SocialStore
	Operator     *OperatorStore
	Audit        *AuditStore
	Usage        *UsageStore
	Jobs         *JobStore
	Viewer       *ViewerStore
	Perception   *PerceptionStore
	LegacyImport *LegacyImportStore
	ChannelModes *ChannelModeStore
	Continuity   *ContinuityStore
	Now          func() time.Time
}

// New 创建一个独立的内存后端。
func New() *Backend {
	db := &database{
		eventsByID:        map[string]event.Event{},
		eventsByDedupe:    map[string]event.Event{},
		threads:           map[string]scene.Thread{},
		scenes:            map[string]scene.Scene{},
		aliases:           map[string][]self.AliasBinding{},
		boundaries:        map[string][]self.Boundary{},
		commitments:       map[string][]self.Commitment{},
		relationships:     map[[2]string]self.Relationship{},
		memories:          map[string]memory.Item{},
		memoryEvidence:    map[string][]memory.Evidence{},
		links:             map[string][]memory.Link{},
		actions:           map[string]action.Action{},
		actionKeys:        map[string]string{},
		receipts:          map[string]action.Receipt{},
		opportunities:     map[string]attention.Opportunity{},
		opportunityEvents: map[string]map[string]struct{}{},
		snapshots:         map[string]context.Snapshot{},
		injections:        map[string]context.TemporaryInjection{},
		social:            map[string][]social.Observation{},
		viewerProfiles:    map[string]viewer.Profile{},
		extractCursor:     map[string]int64{},
		observations:      map[string][]perception.Observation{},
		watchPreferences:  map[perception.Modality]bool{},
		legacyImports:     map[string]legacy.Provenance{},
		channelModes:      map[event.Channel]channel.ModeSetting{},
		cursors:           map[string]channel.CursorRecord{},
		readStates:        map[string]channel.ReadStateRecord{},
		inboundReplies:    map[string]channel.InboundReplyRecord{},
		approvals:         map[string]operator.Approval{},
		usageDedupe:       map[string]struct{}{},
		jobs:              map[string]jobs.Job{},
	}
	b := &Backend{
		DB: db, EventLog: &EventStore{db: db}, Scenes: &SceneStore{db: db, backend: nil},
		Self: &SelfStore{db: db}, Memory: &MemoryStore{db: db}, Actions: &ActionLedger{db: db},
		Attention: &AttentionStore{db: db}, Contexts: &ContextStore{db: db}, Injections: &InjectionStore{db: db}, Social: &SocialStore{db: db},
		Operator: &OperatorStore{db: db}, Audit: &AuditStore{db: db}, Usage: &UsageStore{db: db},
		Jobs:         &JobStore{db: db},
		Viewer:       &ViewerStore{db: db},
		Perception:   &PerceptionStore{db: db},
		LegacyImport: &LegacyImportStore{db: db},
		ChannelModes: &ChannelModeStore{db: db},
		Continuity:   &ContinuityStore{db: db},
		Now:          time.Now,
	}
	b.Scenes.backend = b
	return b
}

type database struct {
	shadow *ShadowStore
	mu     sync.RWMutex
	now    func() time.Time

	seq             int64
	events          []event.Event
	nicknameDenials map[nicknameKey]bool
	eventsByID      map[string]event.Event
	eventsByDedupe  map[string]event.Event

	threads map[string]scene.Thread
	scenes  map[string]scene.Scene

	aliases       map[string][]self.AliasBinding
	boundaries    map[string][]self.Boundary
	commitments   map[string][]self.Commitment
	relationships map[[2]string]self.Relationship

	presence    []self.PresenceInterval
	presenceSeq int64
	state       self.State
	stateSet    bool
	narratives  []self.Narrative
	growth      []self.GrowthLog

	memories       map[string]memory.Item
	memoryEvidence map[string][]memory.Evidence
	summaries      []memory.Summary
	links          map[string][]memory.Link

	actions    map[string]action.Action
	actionKeys map[string]string
	attempts   []action.Attempt
	receipts   map[string]action.Receipt

	opportunities     map[string]attention.Opportunity
	opportunityEvents map[string]map[string]struct{}

	snapshots        map[string]context.Snapshot
	injections       map[string]context.TemporaryInjection
	injectionHistory []context.InjectionVersion
	social           map[string][]social.Observation
	viewerProfiles   map[string]viewer.Profile
	extractCursor    map[string]int64
	observations     map[string][]perception.Observation
	watchPreferences map[perception.Modality]bool
	legacyImports    map[string]legacy.Provenance
	channelModes     map[event.Channel]channel.ModeSetting
	cursors          map[string]channel.CursorRecord
	readStates       map[string]channel.ReadStateRecord
	inboundReplies   map[string]channel.InboundReplyRecord

	operatorMessages []operator.Message
	approvals        map[string]operator.Approval
	audits           []obs.AuditEntry
	usages           []obs.LLMUsageRecord
	usageDedupe      map[string]struct{}
	usageSeq         int64
	jobs             map[string]jobs.Job
	jobSeq           int64
	deadJobs         []jobs.Job
}

// SetNow 注入测试时钟。
func (d *database) SetNow(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	d.now = now
}

func (d *database) currentTime() time.Time {
	if d.now != nil {
		return d.now().UTC()
	}
	return time.Now().UTC()
}

func relationshipKey(threadID, actorID string) [2]string { return [2]string{threadID, actorID} }
