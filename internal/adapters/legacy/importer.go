// Package legacy 提供旧运营记忆、人工人格记忆与观众档案的来源对账及受控增量导入。
package legacy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/viewer"
)

// ErrProvenanceNotFound 表示尚未记录该来源键的导入账本。
var ErrProvenanceNotFound = errors.New("未找到旧数据导入记录")

// MemoryRecord 是旧 memory_records 的只读投影。
type MemoryRecord struct {
	ID             string
	Kind           string
	Title          string
	Content        string
	Source         string
	Subject        string
	OwnerID        string
	FromName       string
	AssertedByID   string
	AssertedByName string
	Channel        string
	Private        bool
	ThreadID       string
	Scope          event.Scope
	Confidence     float64
	Importance     float64
	SourceEventIDs []string
	Archived       bool
	CreatedAt      time.Time
}

// PersonaMemoryRecord 是独立维护的人工人格记忆（如 soul-memories.md）的只读投影。
type PersonaMemoryRecord struct {
	ID         string
	SourceFile string
	Kind       string
	Title      string
	Summary    string
	Importance float64
	ValidFrom  time.Time
	Subject    string
	Source     string
	Visibility string
	Manual     bool
	OwnerID    string
	OwnerName  string
	ThreadID   string
}

// EventRecord 是旧库 events 表的只读核验投影；仅用于来源核验，绝不回灌入站。
type EventRecord struct {
	ID         string
	Channel    string
	Direction  string
	Session    string
	FromID     string
	FromName   string
	Text       string
	Private    bool
	OccurredAt time.Time
}

// ViewerRecord 是旧 viewer_profiles 的只读投影。
type ViewerRecord struct {
	OwnerID             string
	DisplayName         string
	Scope               event.Scope
	ThreadID            string
	Summary             string
	StableFacts         []string
	RecentTopics        []string
	Confidence          float64
	SourceEventIDs      []string
	SourceSchemaMissing bool
}

// RelationRecord 是旧实体关系的只读投影；只导入到观众档案事实，不伪造 self 关系。
type RelationRecord struct {
	FromUID    string
	ToUID      string
	Predicate  string
	Confidence float64
	SourceIDs  []string
}

// Dataset 是旧库与人格记忆文件的只读快照。
type Dataset struct {
	Memories        []MemoryRecord
	PersonaMemories []PersonaMemoryRecord
	Viewers         []ViewerRecord
	Relations       []RelationRecord
	Events          map[string]EventRecord
	Schema          SchemaReport
}

// TableSchema 是旧库某张表的真实探测结果；缺失字段必须显式暴露。
type TableSchema struct {
	Present bool     `json:"present"`
	Loaded  bool     `json:"loaded"`
	Columns []string `json:"columns,omitempty"`
	Missing []string `json:"missing,omitempty"`
}

// SchemaReport 是 dry-run 可直接展示的旧库 schema 探测摘要。
type SchemaReport struct {
	Tables map[string]TableSchema `json:"tables,omitempty"`
}

// Source 读取旧库；实现必须只读。
type Source interface {
	Load(context.Context) (Dataset, error)
}

// Provenance 记录一条导入/隔离/待核对决定。
type Provenance struct {
	ID                 string
	SourceTable        string
	SourceID           string
	TargetType         string
	TargetID           string
	Status             string
	Reason             string
	OriginalConfidence float64
	ImportedAt         time.Time
}

// ProvenanceStore 保存导入来源与隔离原因。
type ProvenanceStore interface {
	SaveLegacyImport(context.Context, Provenance) error
}

// ProvenanceReader 是可选的来源键回查端口，用于增量对账与保留已有人工更正。
type ProvenanceReader interface {
	GetLegacyImport(context.Context, string) (Provenance, error)
}

// Options 控制 dry-run 与数量上限。
type Options struct {
	DryRun bool
	Limit  int
}

// Decision 是单条候选的脱敏对账结论；不包含原始私密正文。
type Decision struct {
	SourceKey       string      `json:"source_key"`
	SourceTable     string      `json:"source_table"`
	SourceID        string      `json:"source_id"`
	SourceOrigin    string      `json:"source_origin,omitempty"`
	Kind            string      `json:"kind,omitempty"`
	Scope           event.Scope `json:"scope,omitempty"`
	ThreadID        string      `json:"thread_id,omitempty"`
	OwnerID         string      `json:"owner_id,omitempty"`
	OwnerBasis      string      `json:"owner_basis"`
	Action          string      `json:"action"`
	Priority        string      `json:"priority,omitempty"`
	ReviewQueue     string      `json:"review_queue,omitempty"`
	TargetType      string      `json:"target_type,omitempty"`
	TargetID        string      `json:"target_id,omitempty"`
	Reason          string      `json:"reason,omitempty"`
	SourceEventIDs  []string    `json:"source_event_ids,omitempty"`
	EvidenceCount   int         `json:"evidence_count,omitempty"`
	PublicEvidence  int         `json:"public_evidence,omitempty"`
	PrivateEvidence int         `json:"private_evidence,omitempty"`
}

// Report 是可复核的 dry-run/import 统计与逐条对账结果，不含原始私密正文。
type Report struct {
	DryRun            bool           `json:"dry_run"`
	MemoriesScanned   int            `json:"memories_scanned"`
	MemoriesKept      int            `json:"memories_kept"`
	MemoriesSkipped   int            `json:"memories_skipped"`
	PersonaScanned    int            `json:"persona_scanned"`
	PersonaKept       int            `json:"persona_kept"`
	PersonaSkipped    int            `json:"persona_skipped"`
	PreservedExisting int            `json:"preserved_existing"`
	NeedsReview       int            `json:"needs_review"`
	Duplicates        int            `json:"duplicates"`
	Conflicts         int            `json:"conflicts"`
	Quarantined       int            `json:"quarantined"`
	ViewersScanned    int            `json:"viewers_scanned"`
	ViewersKept       int            `json:"viewers_kept"`
	ViewersSkipped    int            `json:"viewers_skipped"`
	RelationsKept     int            `json:"relations_kept"`
	RelationsSkipped  int            `json:"relations_skipped"`
	Reasons           map[string]int `json:"reasons"`
	ReviewQueues      map[string]int `json:"review_queues,omitempty"`
	Schema            SchemaReport   `json:"schema,omitempty"`
	SampleIDs         []string       `json:"sample_ids,omitempty"`
	Decisions         []Decision     `json:"decisions,omitempty"`
}

// Importer 执行来源对账、归属核验、私密隔离、幂等增量写入和 provenance 记录。
// Importer 不持有入站事件仓储，确保历史事件仅用于只读核验、绝不回灌入站。
type Importer struct {
	source     Source
	memory     memory.Repository
	viewers    viewer.Store
	provenance ProvenanceStore
	now        func() time.Time
}

// NewImporter 装配导入器。
func NewImporter(source Source, memoryStore memory.Repository, viewers viewer.Store, provenance ProvenanceStore, now func() time.Time) (*Importer, error) {
	if source == nil || memoryStore == nil {
		return nil, errors.New("旧数据导入器缺少来源或记忆仓储")
	}
	if now == nil {
		now = time.Now
	}
	return &Importer{source: source, memory: memoryStore, viewers: viewers, provenance: provenance, now: now}, nil
}

// Run 执行预演（DryRun=true）或受控增量导入（DryRun=false）。
// 同一输入下，DryRun 与正式导入对每条候选产生一致的对账决策。
func (i *Importer) Run(ctx context.Context, opts Options) (Report, error) {
	report := Report{
		DryRun:       opts.DryRun,
		Reasons:      map[string]int{},
		ReviewQueues: map[string]int{},
	}
	data, err := i.source.Load(ctx)
	if err != nil {
		return report, err
	}
	report.Schema = data.Schema
	if data.Events == nil {
		data.Events = map[string]EventRecord{}
	}
	seenMemory := map[string]string{}

	// 1. 优先处理人工维护的人格记忆（soul-memories 等）。
	for _, entry := range data.PersonaMemories {
		report.PersonaScanned++
		if err := i.processPersonaMemory(ctx, entry, seenMemory, opts, &report); err != nil {
			return report, err
		}
	}

	// 2. 处理旧库结构化记忆（结合按需加载的只读历史事件做归属与可见范围核验）。
	for _, record := range data.Memories {
		if opts.Limit > 0 && report.MemoriesScanned >= opts.Limit {
			break
		}
		report.MemoriesScanned++
		if err := i.processLegacyMemory(ctx, record, data.Events, seenMemory, opts, &report); err != nil {
			return report, err
		}
	}

	// 3. 处理旧观众档案与实体关系，保留已有档案且不覆盖人工/现役内容。
	if i.viewers != nil {
		plannedViewers := map[string]viewer.Profile{}
		for _, record := range data.Viewers {
			report.ViewersScanned++
			if err := i.processViewer(ctx, record, data.Events, plannedViewers, opts, &report); err != nil {
				return report, err
			}
		}
		for _, relation := range data.Relations {
			if err := i.processRelation(ctx, relation, data.Events, plannedViewers, opts, &report); err != nil {
				return report, err
			}
		}
	}

	return report, nil
}

func (i *Importer) processPersonaMemory(
	ctx context.Context,
	entry PersonaMemoryRecord,
	seenMemory map[string]string,
	opts Options,
	report *Report,
) error {
	now := i.now().UTC()
	sourceID := strings.TrimSpace(entry.ID)
	if sourceID == "" {
		sourceID = stablePersonaEntryID(entry.SourceFile, entry.Subject, entry.Title, entry.Summary)
	}
	sourceKey := "legacy-persona:" + sourceID
	content := strings.TrimSpace(entry.Summary)
	if content == "" {
		content = strings.TrimSpace(entry.Title)
	}
	isManual := entry.Manual || strings.EqualFold(strings.TrimSpace(entry.Source), "manual")
	kind := inferStructuredKind(entry.Kind, content, isManual)
	priority := "normal"
	if isManual || isHighPriorityKind(kind) {
		priority = "high"
	}

	decision := Decision{
		SourceKey:    sourceKey,
		SourceTable:  "persona_memory",
		SourceID:     sourceID,
		SourceOrigin: fallbackString(entry.Source, "persona_file"),
		Kind:         string(kind),
		Priority:     priority,
		TargetType:   "memory",
	}

	// 优先按稳定来源键检查目标库中是否已有记录，保留已有人工更正、归档与私密范围。
	if existing, found, err := i.findExistingBySourceKey(ctx, sourceKey); err != nil {
		return err
	} else if found {
		preserveReason := classifyPreserveReason(existing, memory.Item{
			Kind: kind, OwnerID: strings.TrimSpace(entry.OwnerID), Content: content,
		})
		decision.Action = "preserve_existing"
		decision.TargetID = existing.ID
		decision.Scope = existing.Scope
		decision.ThreadID = existing.ThreadID
		decision.OwnerID = existing.OwnerID
		decision.OwnerBasis = "existing_source_key"
		decision.Reason = preserveReason
		report.PreservedExisting++
		report.Reasons[preserveReason]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(sourceID)
		return nil
	}

	// 检查可见范围：只有显式 public 才能公开，其余绝不降级公开。
	vis := strings.ToLower(strings.TrimSpace(entry.Visibility))
	var scope event.Scope
	threadID := strings.TrimSpace(entry.ThreadID)
	switch vis {
	case "public":
		if threadID != "" {
			scope = event.ScopeRoom
		} else {
			scope = event.ScopePublic
		}
	case "private", "user_private", "internal":
		scope = event.ScopeUserPrivate
	default:
		decision.OwnerBasis = "visibility_unverified"
		decision.Action = "review"
		decision.ReviewQueue = "review_private_scope"
		decision.Reason = "missing_visibility"
		return i.recordPersonaReview(ctx, entry, decision, opts, report)
	}
	decision.Scope = scope
	decision.ThreadID = threadID

	if scope == event.ScopeUserPrivate && threadID == "" {
		decision.OwnerBasis = "private_without_thread"
		decision.Action = "review"
		decision.ReviewQueue = "review_private_scope"
		decision.Reason = "private_without_thread"
		return i.recordPersonaReview(ctx, entry, decision, opts, report)
	}

	okContent, badReason := evaluateLegacyContent(content, kind, isManual, 0.9, entry.Importance, evidenceSummary{})
	if !okContent {
		decision.OwnerBasis = "content_filtered"
		decision.Action = "review"
		decision.ReviewQueue = "review_missing_evidence"
		decision.Reason = badReason
		return i.recordPersonaReview(ctx, entry, decision, opts, report)
	}

	// 归属判定：fish 或人工核心设定归属公共/房间级；若非人工且谈论第三方则不盲绑发言人。
	subject := strings.ToLower(strings.TrimSpace(entry.Subject))
	ownerID := strings.TrimSpace(entry.OwnerID)
	ownerBasis := ""
	switch {
	case subject == "fish":
		ownerID = ""
		if isManual {
			ownerBasis = "manual_persona_core"
		} else {
			ownerBasis = "room_or_persona_core"
		}
	case ownerID != "":
		if !isManual && discussesThirdPartyOrNonSpeaker(content, entry.OwnerName) {
			decision.OwnerID = ""
			decision.OwnerBasis = "speaker_not_subject"
			decision.Action = "review"
			decision.ReviewQueue = "review_owner_attribution"
			decision.Reason = "speaker_not_subject"
			return i.recordPersonaReview(ctx, entry, decision, opts, report)
		}
		if isManual {
			ownerBasis = "manual_explicit_owner"
		} else {
			ownerBasis = "explicit_owner"
		}
	case isManual:
		// 人工标注的核心设定（即使未填 from_id）作为核心公开设定保留，不丢弃。
		ownerID = ""
		ownerBasis = "manual_persona_core"
	default:
		// 非人工条目既不是 fish 设定又没有 owner_id，交由人工核对。
		decision.OwnerBasis = "missing_owner_no_evidence"
		decision.Action = "review"
		decision.ReviewQueue = "review_missing_evidence"
		decision.Reason = "missing_owner"
		return i.recordPersonaReview(ctx, entry, decision, opts, report)
	}
	decision.OwnerID = ownerID
	decision.OwnerBasis = ownerBasis

	authority := memory.AuthorityFact
	if isManual || kind == memory.KindCore || kind == memory.KindBoundary {
		authority = memory.AuthorityPersona
	}
	validFrom := entry.ValidFrom
	if validFrom.IsZero() {
		validFrom = now
	}
	importance := clamp01(entry.Importance)
	if importance == 0 {
		importance = 0.85
	}
	confidence := 0.85
	if isManual {
		confidence = 0.95
	}
	itemThread := threadID
	if scope != event.ScopeUserPrivate &&
		(kind == memory.KindPreference || kind == memory.KindFact || kind == memory.KindRelationship || kind == memory.KindCore || kind == memory.KindBoundary || kind == memory.KindAlias) {
		itemThread = ""
	}
	item := memory.Item{
		ID:          stableTargetMemoryID(sourceKey),
		Kind:        kind,
		Scope:       scope,
		OwnerID:     ownerID,
		ThreadID:    itemThread,
		Content:     content,
		ContentHash: contentHashHex(scope, ownerID, content),
		Authority:   authority,
		Importance:  importance,
		Confidence:  confidence,
		Strength:    1,
		ValidFrom:   validFrom,
		Status:      memory.StatusActive,
		CreatedAt:   now,
	}

	dedupeKey := string(item.Scope) + "\x00" + item.OwnerID + "\x00" + normalize(item.Content)
	if existingID, ok := seenMemory[dedupeKey]; ok {
		decision.Action = "duplicate"
		decision.TargetID = existingID
		decision.Reason = "duplicate"
		report.Duplicates++
		report.Reasons["duplicate"]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(sourceID)
		if !opts.DryRun {
			_ = i.saveProvenanceRecord(ctx, Provenance{
				ID: sourceKey, SourceTable: "persona_memory", SourceID: sourceID,
				TargetType: "memory", TargetID: existingID, Status: "duplicate",
				Reason: "duplicate", OriginalConfidence: confidence, ImportedAt: now,
			})
		}
		return nil
	}

	// 查重与保留已有人工更正/归档/私密范围（含同内容手工补录条目）。
	if existing, preserveReason, found, err := i.findExistingMemory(ctx, sourceKey, item); err != nil {
		return err
	} else if found {
		decision.Action = "preserve_existing"
		decision.TargetID = existing.ID
		decision.Scope = existing.Scope
		decision.OwnerID = existing.OwnerID
		decision.Reason = preserveReason
		report.PreservedExisting++
		report.Reasons[preserveReason]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(sourceID)
		return nil
	}

	seenMemory[dedupeKey] = item.ID
	decision.Action = "import"
	decision.TargetID = item.ID
	report.PersonaKept++
	report.Decisions = append(report.Decisions, decision)
	report.addSample(sourceID)
	if opts.DryRun {
		return nil
	}
	stored, err := i.memory.Upsert(ctx, item)
	if err != nil {
		return err
	}
	if stored.ID != item.ID {
		report.Conflicts++
	}
	_ = i.memory.SaveEvidence(ctx, []memory.Evidence{{
		ID:        "legacy-evidence:" + stored.ID,
		MemoryID:  stored.ID,
		EventID:   sourceKey,
		Quote:     clip(item.Content, 200),
		Method:    "legacy_persona_import",
		CreatedAt: now,
	}})
	return i.saveProvenanceRecord(ctx, Provenance{
		ID: sourceKey, SourceTable: "persona_memory", SourceID: sourceID,
		TargetType: "memory", TargetID: stored.ID, Status: "imported",
		Reason: ownerBasis, OriginalConfidence: confidence, ImportedAt: now,
	})
}

func (i *Importer) recordPersonaReview(
	ctx context.Context,
	entry PersonaMemoryRecord,
	decision Decision,
	opts Options,
	report *Report,
) error {
	report.PersonaSkipped++
	report.Quarantined++
	report.NeedsReview++
	report.Reasons[decision.Reason]++
	if decision.ReviewQueue != "" {
		report.ReviewQueues[decision.ReviewQueue]++
	}
	report.Decisions = append(report.Decisions, decision)
	report.addSample(decision.SourceID)
	if opts.DryRun {
		return nil
	}
	return i.saveProvenanceRecord(ctx, Provenance{
		ID: decision.SourceKey, SourceTable: "persona_memory", SourceID: decision.SourceID,
		TargetType: "memory", TargetID: "", Status: "review",
		Reason: decision.Reason, OriginalConfidence: clamp01(entry.Importance), ImportedAt: i.now().UTC(),
	})
}

func (i *Importer) processLegacyMemory(
	ctx context.Context,
	record MemoryRecord,
	events map[string]EventRecord,
	seenMemory map[string]string,
	opts Options,
	report *Report,
) error {
	now := i.now().UTC()
	sourceID := strings.TrimSpace(record.ID)
	sourceKey := "legacy-memory:" + sourceID
	content := strings.TrimSpace(record.Content)
	if content == "" {
		content = strings.TrimSpace(record.Title)
	}
	ev := inspectEvidence(record.SourceEventIDs, events)
	scope, threadID := resolveLegacyScope(record, ev)
	isManual := strings.EqualFold(strings.TrimSpace(record.Source), "manual")
	isSession := strings.EqualFold(strings.TrimSpace(record.Kind), "session")
	kind := inferStructuredKind(record.Kind, content, isManual)
	priority := computePriority(isManual, kind, ev, record.Archived, isSession)

	decision := Decision{
		SourceKey:       sourceKey,
		SourceTable:     "memory_records",
		SourceID:        sourceID,
		SourceOrigin:    strings.TrimSpace(record.Source),
		Kind:            string(kind),
		Scope:           scope,
		ThreadID:        threadID,
		Priority:        priority,
		TargetType:      "memory",
		SourceEventIDs:  append([]string(nil), record.SourceEventIDs...),
		EvidenceCount:   ev.Matched,
		PublicEvidence:  len(ev.PublicInbound),
		PrivateEvidence: len(ev.PrivateEvents),
	}

	// 优先按稳定来源键检查目标库中是否已有记录，保留已有人工更正、归档与私密范围。
	if existing, found, err := i.findExistingBySourceKey(ctx, sourceKey); err != nil {
		return err
	} else if found {
		preserveReason := classifyPreserveReason(existing, memory.Item{
			Kind: kind, Scope: scope, OwnerID: strings.TrimSpace(record.OwnerID), Content: content,
		})
		decision.Action = "preserve_existing"
		decision.TargetID = existing.ID
		decision.Scope = existing.Scope
		decision.ThreadID = existing.ThreadID
		decision.OwnerID = existing.OwnerID
		decision.OwnerBasis = "existing_source_key"
		decision.Reason = preserveReason
		report.PreservedExisting++
		report.Reasons[preserveReason]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(sourceID)
		return nil
	}

	// 归档记录绝不自动复活，单独进入待核对队列。
	if record.Archived {
		decision.OwnerID = strings.TrimSpace(record.OwnerID)
		decision.OwnerBasis = "archived_source"
		decision.Action = "review"
		decision.ReviewQueue = "review_archived"
		decision.Reason = "archived"
		return i.recordLegacyReview(ctx, record, decision, opts, report)
	}

	// 旧 session 摘要进入独立待核对队列。
	if isSession {
		decision.Kind = "session"
		decision.OwnerBasis = "session_summary"
		decision.Action = "review"
		decision.ReviewQueue = "review_session_summary"
		decision.Reason = "unsupported_kind"
		return i.recordLegacyReview(ctx, record, decision, opts, report)
	}

	if kind == "" {
		decision.OwnerBasis = "unsupported_kind"
		decision.Action = "review"
		decision.ReviewQueue = "review_missing_evidence"
		decision.Reason = "unsupported_kind"
		return i.recordLegacyReview(ctx, record, decision, opts, report)
	}

	// 私密范围缺少 thread_id 绝不降级为公开。
	if scope == event.ScopeUserPrivate && threadID == "" {
		decision.OwnerID = strings.TrimSpace(record.OwnerID)
		decision.OwnerBasis = "private_without_thread"
		decision.Action = "review"
		decision.ReviewQueue = "review_private_scope"
		decision.Reason = "private_without_thread"
		return i.recordLegacyReview(ctx, record, decision, opts, report)
	}

	// 内容质量检查（不把实时聊天短句规则当成旧资料的唯一判断）。
	okContent, badReason := evaluateLegacyContent(content, kind, isManual, record.Confidence, record.Importance, ev)
	if !okContent {
		decision.OwnerID = strings.TrimSpace(record.OwnerID)
		decision.OwnerBasis = "content_filtered"
		decision.Action = "review"
		if len(ev.PublicInbound) > 0 {
			decision.ReviewQueue = "review_with_public_sources"
		} else {
			decision.ReviewQueue = "review_missing_evidence"
		}
		decision.Reason = badReason
		return i.recordLegacyReview(ctx, record, decision, opts, report)
	}

	// 归属判定与公开来源恢复；严禁把来源发言人 UID 自动当成被谈论对象 UID。
	subject := strings.ToLower(strings.TrimSpace(record.Subject))
	ownerID := strings.TrimSpace(record.OwnerID)
	ownerBasis := ""

	switch {
	case subject == "fish":
		ownerID = ""
		ownerBasis = "room_or_persona_core"
	case ownerID != "":
		speakerName := strings.TrimSpace(record.FromName)
		if speakerName == "" {
			speakerName = strings.TrimSpace(record.AssertedByName)
		}
		if speakerName == "" && len(ev.PublicAuthorIDs) == 1 && ev.PublicAuthorIDs[0] == ownerID {
			speakerName = ev.PublicAuthorNames[ownerID]
		}
		fromMatchesSpeaker := (strings.TrimSpace(record.AssertedByID) != "" && strings.TrimSpace(record.AssertedByID) == ownerID && subject == "") ||
			(len(ev.PublicAuthorIDs) == 1 && ev.PublicAuthorIDs[0] == ownerID)
		if !isManual && fromMatchesSpeaker && discussesThirdPartyOrNonSpeaker(content, speakerName) {
			decision.OwnerID = ""
			decision.OwnerBasis = "speaker_not_subject"
			decision.Action = "review"
			decision.ReviewQueue = "review_owner_attribution"
			decision.Reason = "speaker_not_subject"
			return i.recordLegacyReview(ctx, record, decision, opts, report)
		}
		ownerBasis = "explicit_owner"
	case kind == memory.KindEpisode:
		ownerID = ""
		ownerBasis = "room_episode"
	case isManual && scope != event.ScopeUserPrivate:
		ownerID = ""
		ownerBasis = "manual_persona_core"
	case len(ev.PublicAuthorIDs) == 1 && len(ev.PrivateEvents) == 0:
		candidateUID := ev.PublicAuthorIDs[0]
		candidateName := ev.PublicAuthorNames[candidateUID]
		if discussesThirdPartyOrNonSpeaker(content, candidateName) {
			decision.OwnerID = ""
			decision.OwnerBasis = "speaker_not_subject"
			decision.Action = "review"
			decision.ReviewQueue = "review_owner_attribution"
			decision.Reason = "speaker_not_subject"
			return i.recordLegacyReview(ctx, record, decision, opts, report)
		}
		ownerID = candidateUID
		ownerBasis = "recovered_public_single_author"
	case len(ev.PublicAuthorIDs) > 1:
		decision.OwnerID = ""
		decision.OwnerBasis = "ambiguous_multiple_authors"
		decision.Action = "review"
		decision.ReviewQueue = "review_owner_attribution"
		decision.Reason = "ambiguous_multiple_authors"
		return i.recordLegacyReview(ctx, record, decision, opts, report)
	case len(ev.PrivateEvents) > 0:
		decision.OwnerID = ""
		decision.OwnerBasis = "private_source_unverified"
		decision.Action = "review"
		decision.ReviewQueue = "review_private_scope"
		decision.Reason = "private_source_missing_owner"
		return i.recordLegacyReview(ctx, record, decision, opts, report)
	default:
		decision.OwnerID = ""
		decision.OwnerBasis = "missing_owner_no_evidence"
		decision.Action = "review"
		decision.ReviewQueue = "review_missing_evidence"
		decision.Reason = "missing_owner"
		return i.recordLegacyReview(ctx, record, decision, opts, report)
	}

	decision.OwnerID = ownerID
	decision.OwnerBasis = ownerBasis

	confidence := clamp01(record.Confidence)
	if confidence == 0 {
		confidence = 0.6
	}
	importance := clamp01(record.Importance)
	if importance == 0 {
		importance = 0.5
	}
	authority := memory.AuthorityFact
	if kind == memory.KindEpisode {
		authority = memory.AuthorityEpisode
	} else if isManual || kind == memory.KindCore {
		authority = memory.AuthorityPersona
	}
	itemThread := threadID
	if scope != event.ScopeUserPrivate &&
		(kind == memory.KindPreference || kind == memory.KindFact || kind == memory.KindRelationship || kind == memory.KindCommitment || kind == memory.KindAlias || kind == memory.KindBoundary || kind == memory.KindCore) {
		itemThread = ""
	}
	validFrom := record.CreatedAt
	if validFrom.IsZero() {
		validFrom = now
	}
	item := memory.Item{
		ID:             stableTargetMemoryID(sourceKey),
		Kind:           kind,
		Scope:          scope,
		OwnerID:        ownerID,
		ThreadID:       itemThread,
		Content:        content,
		ContentHash:    contentHashHex(scope, ownerID, content),
		Authority:      authority,
		Importance:     importance,
		Confidence:     confidence,
		Strength:       1,
		ValidFrom:      validFrom,
		Status:         memory.StatusActive,
		SourceEventIDs: append([]string(nil), record.SourceEventIDs...),
		CreatedAt:      now,
	}

	dedupeKey := string(item.Scope) + "\x00" + item.OwnerID + "\x00" + normalize(item.Content)
	if existingID, ok := seenMemory[dedupeKey]; ok {
		decision.Action = "duplicate"
		decision.TargetID = existingID
		decision.Reason = "duplicate"
		report.Duplicates++
		report.Reasons["duplicate"]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(sourceID)
		if !opts.DryRun {
			_ = i.saveProvenanceRecord(ctx, Provenance{
				ID: sourceKey, SourceTable: "memory_records", SourceID: sourceID,
				TargetType: "memory", TargetID: existingID, Status: "duplicate",
				Reason: "duplicate", OriginalConfidence: record.Confidence, ImportedAt: now,
			})
		}
		return nil
	}

	// 查重与保留已有人工更正、归档和私密范围（含同内容手工补录条目）。
	if existing, preserveReason, found, err := i.findExistingMemory(ctx, sourceKey, item); err != nil {
		return err
	} else if found {
		decision.Action = "preserve_existing"
		decision.TargetID = existing.ID
		decision.Scope = existing.Scope
		decision.OwnerID = existing.OwnerID
		decision.Reason = preserveReason
		report.PreservedExisting++
		report.Reasons[preserveReason]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(sourceID)
		return nil
	}

	seenMemory[dedupeKey] = item.ID
	decision.Action = "import"
	decision.TargetID = item.ID
	report.MemoriesKept++
	report.Decisions = append(report.Decisions, decision)
	report.addSample(sourceID)
	if opts.DryRun {
		return nil
	}
	stored, err := i.memory.Upsert(ctx, item)
	if err != nil {
		return err
	}
	if stored.ID != item.ID {
		report.Conflicts++
	}
	if len(item.SourceEventIDs) > 0 {
		_ = i.memory.SaveEvidence(ctx, []memory.Evidence{{
			ID: "legacy-evidence:" + stored.ID, MemoryID: stored.ID,
			EventID: item.SourceEventIDs[0], Quote: clip(item.Content, 200),
			Method: "legacy_import", CreatedAt: now,
		}})
	}
	return i.saveProvenanceRecord(ctx, Provenance{
		ID: sourceKey, SourceTable: "memory_records", SourceID: sourceID,
		TargetType: "memory", TargetID: stored.ID, Status: "imported",
		Reason: ownerBasis, OriginalConfidence: record.Confidence, ImportedAt: now,
	})
}

func (i *Importer) recordLegacyReview(
	ctx context.Context,
	record MemoryRecord,
	decision Decision,
	opts Options,
	report *Report,
) error {
	report.MemoriesSkipped++
	report.Quarantined++
	report.NeedsReview++
	report.Reasons[decision.Reason]++
	if decision.ReviewQueue != "" {
		report.ReviewQueues[decision.ReviewQueue]++
	}
	report.Decisions = append(report.Decisions, decision)
	report.addSample(decision.SourceID)
	if opts.DryRun {
		return nil
	}
	return i.saveProvenanceRecord(ctx, Provenance{
		ID: decision.SourceKey, SourceTable: "memory_records", SourceID: decision.SourceID,
		TargetType: "memory", TargetID: "", Status: "quarantine",
		Reason: decision.Reason, OriginalConfidence: record.Confidence, ImportedAt: i.now().UTC(),
	})
}

func (i *Importer) processViewer(
	ctx context.Context,
	record ViewerRecord,
	events map[string]EventRecord,
	plannedViewers map[string]viewer.Profile,
	opts Options,
	report *Report,
) error {
	now := i.now().UTC()
	profile, reason := qualityViewer(record, now)
	sourceID := viewerSourceID(record)
	sourceKey := "legacy-viewer:" + sourceID
	ev := inspectEvidence(record.SourceEventIDs, events)
	decision := Decision{
		SourceKey:       sourceKey,
		SourceTable:     "viewer_profiles",
		SourceID:        sourceID,
		SourceOrigin:    "viewer_profiles",
		Scope:           profile.Scope,
		ThreadID:        profile.ThreadID,
		OwnerID:         strings.TrimSpace(record.OwnerID),
		OwnerBasis:      "viewer_uid",
		Priority:        "normal",
		TargetType:      "viewer",
		TargetID:        strings.TrimSpace(record.OwnerID),
		SourceEventIDs:  append([]string(nil), record.SourceEventIDs...),
		EvidenceCount:   ev.Matched,
		PublicEvidence:  len(ev.PublicInbound),
		PrivateEvidence: len(ev.PrivateEvents),
	}
	recordViewerReview := func(scope event.Scope, queue, revReason, priority string) error {
		decision.Scope = scope
		decision.Action = "review"
		decision.ReviewQueue = queue
		decision.Reason = revReason
		if priority != "" {
			decision.Priority = priority
		}
		report.ViewersSkipped++
		report.Quarantined++
		report.NeedsReview++
		report.Reasons[revReason]++
		report.ReviewQueues[queue]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(record.OwnerID)
		if !opts.DryRun {
			_ = i.saveProvenanceRecord(ctx, Provenance{
				ID: sourceKey, SourceTable: "viewer_profiles", SourceID: sourceID,
				TargetType: "viewer", Status: "quarantine", Reason: revReason,
				OriginalConfidence: record.Confidence, ImportedAt: now,
			})
		}
		return nil
	}
	if reason != "" {
		decision.ThreadID = strings.TrimSpace(record.ThreadID)
		queue := "review_missing_evidence"
		if reason == "private_without_thread" {
			queue = "review_private_scope"
		}
		return recordViewerReview(record.Scope, queue, "viewer:"+reason, "normal")
	}

	// 检查目标库中是否已有档案：优先保留已有正式档案与人工更正，绝不用旧数据覆盖。
	existing, err := i.viewers.GetProfile(ctx, profile.Scope, profile.ThreadID, profile.OwnerID)
	if err != nil && !errors.Is(err, viewer.ErrNotFound) {
		return err
	}
	if err == nil && existing.ThreadID == profile.ThreadID &&
		(strings.TrimSpace(existing.Summary) != "" || len(existing.StableFacts) > 0 || strings.TrimSpace(existing.DisplayName) != "") {
		decision.Action = "preserve_existing"
		decision.Reason = "existing_viewer_preserved"
		report.PreservedExisting++
		report.Reasons["existing_viewer_preserved"]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(record.OwnerID)
		plannedViewers[viewerPlanKey(existing.Scope, existing.ThreadID, existing.OwnerID)] = existing
		return nil
	}

	// 复用来源核验逻辑：公开观众档案（含普通摘要与分层侧写）只有在来源与公开范围可核对时才能入公开库。
	if profile.Scope == event.ScopeUserPrivate {
		if len(ev.PrivateEvents) > 0 && len(ev.PublicInbound) > 0 {
			return recordViewerReview(event.ScopeUserPrivate, "review_private_scope", "viewer:mixed_public_private_source", "high")
		}
		decision.OwnerBasis = "viewer_private_scoped"
	} else {
		switch {
		case len(ev.PrivateEvents) > 0 && len(ev.PublicInbound) > 0:
			return recordViewerReview(event.ScopeUserPrivate, "review_private_scope", "viewer:mixed_public_private_source", "high")
		case len(ev.PrivateEvents) > 0:
			return recordViewerReview(event.ScopeUserPrivate, "review_private_scope", "viewer:private_source", "high")
		case record.SourceSchemaMissing:
			return recordViewerReview(profile.Scope, "review_missing_evidence", "viewer:missing_source_column", "normal")
		case ev.Total == 0:
			return recordViewerReview(profile.Scope, "review_missing_evidence", "viewer:missing_source_evidence", "normal")
		case ev.Matched < ev.Total || len(ev.PublicInbound) == 0:
			return recordViewerReview(profile.Scope, "review_missing_evidence", "viewer:unverified_source_evidence", "normal")
		case len(ev.PublicAuthorIDs) > 0 && !containsString(ev.PublicAuthorIDs, profile.OwnerID):
			decision.OwnerBasis = "source_owner_mismatch"
			return recordViewerReview(profile.Scope, "review_owner_attribution", "viewer:source_owner_mismatch", "high")
		default:
			decision.OwnerBasis = "verified_public_viewer_sources"
		}
	}

	decision.Action = "import"
	report.ViewersKept++
	report.Decisions = append(report.Decisions, decision)
	report.addSample(record.OwnerID)
	plannedViewers[viewerPlanKey(profile.Scope, profile.ThreadID, profile.OwnerID)] = profile
	if opts.DryRun {
		return nil
	}
	if err := i.viewers.UpsertProfile(ctx, profile); err != nil {
		return err
	}
	return i.saveProvenanceRecord(ctx, Provenance{
		ID: sourceKey, SourceTable: "viewer_profiles", SourceID: sourceID,
		TargetType: "viewer", TargetID: profile.OwnerID, Status: "imported",
		OriginalConfidence: record.Confidence, ImportedAt: now,
	})
}

func (i *Importer) processRelation(
	ctx context.Context,
	relation RelationRecord,
	events map[string]EventRecord,
	plannedViewers map[string]viewer.Profile,
	opts Options,
	report *Report,
) error {
	now := i.now().UTC()
	fromUID := strings.TrimSpace(relation.FromUID)
	toUID := strings.TrimSpace(relation.ToUID)
	predicate := strings.TrimSpace(relation.Predicate)
	sourceID := fromUID + "->" + toUID
	sourceKey := "legacy-relation:" + fromUID + ":" + toUID + ":" + normalizationKey(predicate)
	ev := inspectEvidence(relation.SourceIDs, events)

	decision := Decision{
		SourceKey:       sourceKey,
		SourceTable:     "memory_relations",
		SourceID:        sourceID,
		SourceOrigin:    "memory_relations",
		Kind:            string(memory.KindRelationship),
		Scope:           event.ScopeRoom,
		OwnerID:         fromUID,
		OwnerBasis:      "explicit_relation_uid",
		Priority:        "high",
		TargetType:      "viewer_relation",
		TargetID:        fromUID,
		SourceEventIDs:  append([]string(nil), relation.SourceIDs...),
		EvidenceCount:   ev.Matched,
		PublicEvidence:  len(ev.PublicInbound),
		PrivateEvidence: len(ev.PrivateEvents),
	}

	// 私密来源的关系绝不降级写入公开房间档案。
	if len(ev.PrivateEvents) > 0 {
		decision.Scope = event.ScopeUserPrivate
		decision.Action = "review"
		decision.ReviewQueue = "review_private_scope"
		decision.Reason = "relation:private_source"
		report.RelationsSkipped++
		report.NeedsReview++
		report.Reasons[decision.Reason]++
		report.ReviewQueues[decision.ReviewQueue]++
		report.Decisions = append(report.Decisions, decision)
		if !opts.DryRun {
			_ = i.saveProvenanceRecord(ctx, Provenance{
				ID: sourceKey, SourceTable: "memory_relations", SourceID: sourceID,
				TargetType: "viewer_relation", Status: "quarantine", Reason: "private_source",
				OriginalConfidence: relation.Confidence, ImportedAt: now,
			})
		}
		return nil
	}

	if fromUID == "" || toUID == "" || predicate == "" {
		decision.Action = "review"
		decision.ReviewQueue = "review_missing_evidence"
		decision.Reason = "relation:missing_field"
		report.RelationsSkipped++
		report.NeedsReview++
		report.Reasons[decision.Reason]++
		report.ReviewQueues[decision.ReviewQueue]++
		report.Decisions = append(report.Decisions, decision)
		if !opts.DryRun {
			_ = i.saveProvenanceRecord(ctx, Provenance{
				ID: "legacy-relation:" + fromUID + ":" + toUID, SourceTable: "memory_relations",
				SourceID: sourceID, TargetType: "viewer_relation", Status: "quarantine",
				Reason: "missing_field", OriginalConfidence: relation.Confidence, ImportedAt: now,
			})
		}
		return nil
	}
	if relation.Confidence > 0 && relation.Confidence < 0.4 {
		decision.Action = "review"
		decision.ReviewQueue = "review_missing_evidence"
		decision.Reason = "relation:low_confidence"
		report.RelationsSkipped++
		report.NeedsReview++
		report.Reasons[decision.Reason]++
		report.ReviewQueues[decision.ReviewQueue]++
		report.Decisions = append(report.Decisions, decision)
		if !opts.DryRun {
			_ = i.saveProvenanceRecord(ctx, Provenance{
				ID: "legacy-relation:" + fromUID + ":" + toUID + ":low_confidence", SourceTable: "memory_relations",
				SourceID: sourceID, TargetType: "viewer_relation", Status: "quarantine",
				Reason: "low_confidence", OriginalConfidence: relation.Confidence, ImportedAt: now,
			})
		}
		return nil
	}

	fact := fmt.Sprintf("与 %s 的关系：%s", toUID, predicate)
	key := viewerPlanKey(event.ScopeRoom, "", fromUID)
	profile, ok := plannedViewers[key]
	if !ok {
		var err error
		profile, err = i.viewers.GetProfile(ctx, event.ScopeRoom, "", fromUID)
		if err != nil && !errors.Is(err, viewer.ErrNotFound) {
			return err
		}
		if errors.Is(err, viewer.ErrNotFound) {
			profile = viewer.Profile{OwnerID: fromUID, Scope: event.ScopeRoom}
		}
	}
	if containsFact(profile.StableFacts, fact) {
		decision.Action = "preserve_existing"
		decision.Reason = "already_imported"
		report.PreservedExisting++
		report.Reasons["already_imported"]++
		report.Decisions = append(report.Decisions, decision)
		report.addSample(fromUID)
		return nil
	}
	profile.StableFacts = append(profile.StableFacts, fact)
	profile.SourceEventIDs = append(profile.SourceEventIDs, relation.SourceIDs...)
	if relConf := clamp01(relation.Confidence); relConf > profile.Confidence {
		profile.Confidence = relConf
	}
	profile.UpdatedAt = now
	profile = viewer.Normalize(profile)
	plannedViewers[key] = profile

	decision.Action = "import"
	report.RelationsKept++
	report.Decisions = append(report.Decisions, decision)
	report.addSample(fromUID)
	if opts.DryRun {
		return nil
	}
	if err := i.viewers.UpsertProfile(ctx, profile); err != nil {
		return err
	}
	return i.saveProvenanceRecord(ctx, Provenance{
		ID: sourceKey, SourceTable: "memory_relations", SourceID: sourceID,
		TargetType: "viewer_relation", TargetID: fromUID, Status: "imported",
		OriginalConfidence: relation.Confidence, ImportedAt: now,
	})
}

func (i *Importer) findExistingBySourceKey(ctx context.Context, sourceKey string) (memory.Item, bool, error) {
	checkIDs := make([]string, 0, 2)
	if reader, ok := i.provenance.(ProvenanceReader); ok && reader != nil {
		prev, err := reader.GetLegacyImport(ctx, sourceKey)
		if err == nil && strings.TrimSpace(prev.TargetID) != "" {
			checkIDs = append(checkIDs, strings.TrimSpace(prev.TargetID))
		} else if err != nil && !errors.Is(err, ErrProvenanceNotFound) {
			return memory.Item{}, false, err
		}
	}
	checkIDs = append(checkIDs, stableTargetMemoryID(sourceKey))
	seen := map[string]struct{}{}
	for _, id := range checkIDs {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		existing, err := i.memory.Get(ctx, id)
		if errors.Is(err, memory.ErrNotFound) {
			continue
		}
		if err != nil {
			return memory.Item{}, false, err
		}
		return existing, true, nil
	}
	return memory.Item{}, false, nil
}

func (i *Importer) findExistingMemory(ctx context.Context, sourceKey string, candidate memory.Item) (memory.Item, string, bool, error) {
	checkIDs := make([]string, 0, 3)
	if reader, ok := i.provenance.(ProvenanceReader); ok && reader != nil {
		prev, err := reader.GetLegacyImport(ctx, sourceKey)
		if err == nil && strings.TrimSpace(prev.TargetID) != "" {
			checkIDs = append(checkIDs, strings.TrimSpace(prev.TargetID))
		} else if err != nil && !errors.Is(err, ErrProvenanceNotFound) {
			return memory.Item{}, "", false, err
		}
	}
	checkIDs = append(checkIDs, candidate.ID)
	compatID := legacyContentMemoryID(candidate.Scope, candidate.OwnerID, candidate.Content)
	if compatID != candidate.ID {
		checkIDs = append(checkIDs, compatID)
	}
	seen := map[string]struct{}{}
	for _, id := range checkIDs {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		existing, err := i.memory.Get(ctx, id)
		if errors.Is(err, memory.ErrNotFound) {
			continue
		}
		if err != nil {
			return memory.Item{}, "", false, err
		}
		return existing, classifyPreserveReason(existing, candidate), true, nil
	}
	// 兼容此前人工补录的同内容记忆（如 curated_public_soul_memory），避免因不同 ID 前缀导致重复写入。
	if lister, ok := i.memory.(memory.OperatorStore); ok && lister != nil {
		want := normalize(candidate.Content)
		if want != "" {
			res, err := lister.ListItems(ctx, memory.ListFilter{
				OwnerID:        candidate.OwnerID,
				IncludePrivate: candidate.Scope == event.ScopeUserPrivate,
				Limit:          100,
			})
			if err == nil {
				for _, item := range res.Items {
					if item.OwnerID != candidate.OwnerID {
						continue
					}
					if candidate.Scope == event.ScopeUserPrivate && item.ThreadID != candidate.ThreadID {
						continue
					}
					if normalize(item.Content) == want {
						return item, classifyPreserveReason(item, candidate), true, nil
					}
				}
			}
		}
	}
	return memory.Item{}, "", false, nil
}

func classifyPreserveReason(existing, candidate memory.Item) string {
	if existing.Status == memory.StatusArchived || existing.Status == memory.StatusRevoked {
		return "existing_archived_preserved"
	}
	if existing.Scope == event.ScopeUserPrivate && candidate.Scope != event.ScopeUserPrivate {
		return "existing_private_preserved"
	}
	if strings.TrimSpace(existing.Content) != strings.TrimSpace(candidate.Content) ||
		strings.TrimSpace(existing.OwnerID) != strings.TrimSpace(candidate.OwnerID) ||
		existing.Kind != candidate.Kind {
		return "existing_manual_edit_preserved"
	}
	return "already_imported"
}

func qualityViewer(record ViewerRecord, now time.Time) (viewer.Profile, string) {
	if strings.TrimSpace(record.OwnerID) == "" {
		return viewer.Profile{}, "empty_uid"
	}
	summary := strings.TrimSpace(record.Summary)
	if summary == "" && len(record.StableFacts) == 0 {
		return viewer.Profile{}, "empty_profile"
	}
	scope := record.Scope
	if !scope.Valid() {
		scope = event.ScopeRoom
	}
	if scope == event.ScopeUserPrivate && strings.TrimSpace(record.ThreadID) == "" {
		return viewer.Profile{}, "private_without_thread"
	}
	confidence := clamp01(record.Confidence)
	if confidence == 0 {
		confidence = 0.5
	}
	return viewer.Normalize(viewer.Profile{
		OwnerID: record.OwnerID, Scope: scope, ThreadID: record.ThreadID,
		DisplayName: record.DisplayName, Summary: summary, StableFacts: record.StableFacts,
		RecentTopics: record.RecentTopics, Confidence: confidence,
		SourceEventIDs: record.SourceEventIDs, UpdatedAt: now,
	}), ""
}

func (i *Importer) saveProvenanceRecord(ctx context.Context, p Provenance) error {
	if i.provenance == nil {
		return nil
	}
	return i.provenance.SaveLegacyImport(ctx, p)
}

func (r *Report) addSample(id string) {
	if len(r.SampleIDs) < 10 && id != "" {
		r.SampleIDs = append(r.SampleIDs, id)
	}
}

func normalizeKind(kind string) memory.Kind {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "preference", "viewer_profile":
		return memory.KindPreference
	case "fact":
		return memory.KindFact
	case "promise", "commitment":
		return memory.KindCommitment
	case "relationship", "relation":
		return memory.KindRelationship
	case "alias", "nickname":
		return memory.KindAlias
	case "boundary", "rule":
		return memory.KindBoundary
	case "core", "persona":
		return memory.KindCore
	case "episode", "talk", "summary", "note":
		return memory.KindEpisode
	default:
		return ""
	}
}

func stableTargetMemoryID(sourceKey string) string {
	sum := sha256.Sum256([]byte("source\x1f" + strings.TrimSpace(sourceKey)))
	return "legacy-memory:" + hex.EncodeToString(sum[:12])
}

func legacyContentMemoryID(scope event.Scope, ownerID, content string) string {
	sum := sha256.Sum256([]byte(string(scope) + "\x1f" + strings.TrimSpace(ownerID) + "\x1f" + normalize(content)))
	return "legacy-memory:" + hex.EncodeToString(sum[:12])
}

func contentHashHex(scope event.Scope, ownerID, content string) string {
	sum := sha256.Sum256([]byte(string(scope) + "\x1f" + strings.TrimSpace(ownerID) + "\x1f" + normalize(content)))
	return hex.EncodeToString(sum[:])
}

func viewerSourceID(record ViewerRecord) string {
	uid := strings.TrimSpace(record.OwnerID)
	scope := record.Scope
	if !scope.Valid() {
		scope = event.ScopeRoom
	}
	thread := strings.TrimSpace(record.ThreadID)
	if scope == event.ScopeRoom && thread == "" {
		return uid
	}
	return string(scope) + ":" + thread + ":" + uid
}

func viewerPlanKey(scope event.Scope, threadID, ownerID string) string {
	return string(scope) + "\x00" + strings.TrimSpace(threadID) + "\x00" + strings.TrimSpace(ownerID)
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func containsFact(facts []string, target string) bool {
	want := normalize(target)
	for _, f := range facts {
		if normalize(f) == want {
			return true
		}
	}
	return false
}

func fallbackString(val, fallback string) string {
	if strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val)
	}
	return fallback
}

func normalize(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(text)), " "))
}

func normalizationKey(text string) string {
	text = normalize(text)
	replacer := strings.NewReplacer(" ", "", "\t", "", "\n", "", "\r", "")
	return replacer.Replace(text)
}

func clip(text string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(text))
	if maxRunes > 0 && len(runes) > maxRunes {
		runes = runes[:maxRunes]
	}
	return string(runes)
}

func clamp01(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

// String 便于 CLI 只打印摘要而不打印正文。
func (r Report) String() string {
	return fmt.Sprintf("dry_run=%v memories=%d kept=%d skipped=%d persona=%d/%d preserved=%d review=%d duplicate=%d conflict=%d quarantine=%d viewers=%d",
		r.DryRun, r.MemoriesScanned, r.MemoriesKept, r.MemoriesSkipped,
		r.PersonaKept, r.PersonaScanned, r.PreservedExisting, r.NeedsReview,
		r.Duplicates, r.Conflicts, r.Quarantined, r.ViewersKept)
}
