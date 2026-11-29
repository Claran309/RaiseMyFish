package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/adapters/legacy"
	"RaiseMyFish/internal/core/event"
	"gorm.io/gorm"
)

// LegacyImportStore 保存旧数据导入 provenance 与隔离原因。
type LegacyImportStore struct{ db *gorm.DB }

// SaveLegacyImport 幂等写入一条导入记录。
func (s *LegacyImportStore) SaveLegacyImport(ctx context.Context, p legacy.Provenance) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO legacy_import_record(
		id,source_table,source_id,target_type,target_id,status,reason,original_confidence,imported_at
	) VALUES (?,?,?,?,?,?,?,?,?)
	ON CONFLICT (id) DO UPDATE SET target_id=EXCLUDED.target_id,status=EXCLUDED.status,
		reason=EXCLUDED.reason,original_confidence=EXCLUDED.original_confidence,
		imported_at=EXCLUDED.imported_at`,
		p.ID, p.SourceTable, p.SourceID, p.TargetType, p.TargetID, p.Status,
		p.Reason, p.OriginalConfidence, p.ImportedAt).Error
}

// GetLegacyImport 按稳定来源键读取已有导入账本记录。
func (s *LegacyImportStore) GetLegacyImport(ctx context.Context, id string) (legacy.Provenance, error) {
	var row struct {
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
	if err := s.db.WithContext(ctx).Raw(`SELECT id,source_table,source_id,target_type,target_id,
		status,reason,original_confidence,imported_at
		FROM legacy_import_record WHERE id=?`, id).Scan(&row).Error; err != nil {
		return legacy.Provenance{}, err
	}
	if row.ID == "" {
		return legacy.Provenance{}, legacy.ErrProvenanceNotFound
	}
	return legacy.Provenance{
		ID:                 row.ID,
		SourceTable:        row.SourceTable,
		SourceID:           row.SourceID,
		TargetType:         row.TargetType,
		TargetID:           row.TargetID,
		Status:             row.Status,
		Reason:             row.Reason,
		OriginalConfidence: row.OriginalConfidence,
		ImportedAt:         row.ImportedAt,
	}, nil
}

var _ legacy.ProvenanceStore = (*LegacyImportStore)(nil)
var _ legacy.ProvenanceReader = (*LegacyImportStore)(nil)

// LegacySource 只读旧 PostgreSQL 的 memory_records/viewer_profiles/memory_relations 及按需核验用的 events。
type LegacySource struct{ db *gorm.DB }

// NewLegacySource 构造只读旧库源。
func NewLegacySource(db *gorm.DB) *LegacySource { return &LegacySource{db: db} }

// Load 读取旧数据；表不存在时返回空集合，方便新库 dry-run。
func (s *LegacySource) Load(ctx context.Context) (legacy.Dataset, error) {
	out := legacy.Dataset{
		Events: map[string]legacy.EventRecord{},
		Schema: legacy.SchemaReport{Tables: map[string]legacy.TableSchema{}},
	}
	neededEvents := map[string]struct{}{}
	collectEventIDs := func(ids []string) {
		for _, id := range ids {
			if trimmed := strings.TrimSpace(id); trimmed != "" {
				neededEvents[trimmed] = struct{}{}
			}
		}
	}

	memorySchema := s.inspectTable(ctx, "memory_records", []string{
		"id", "kind", "title", "summary", "importance", "confidence", "private",
		"channel", "session", "event_ids", "archived", "created_at",
	})
	out.Schema.Tables["memory_records"] = memorySchema
	if memorySchema.Loaded {
		optCol := func(col string) string {
			if s.columnExists(ctx, "memory_records", col) {
				return fmt.Sprintf("COALESCE(%s,'')", col)
			}
			return "''"
		}
		var rows []struct {
			ID             string
			Kind           string
			Title          string
			Summary        string
			Source         string
			Subject        string
			Importance     float64
			Confidence     float64
			Private        bool
			Channel        string
			Session        string
			EventIDs       stringArray
			Archived       bool
			FromID         string
			FromName       string
			AssertedByID   string
			AssertedByName string
			CreatedAt      time.Time
		}
		query := fmt.Sprintf(`SELECT id,kind,COALESCE(title,'') AS title,COALESCE(summary,'') AS summary,
			%s AS source,%s AS subject,importance,confidence,private,
			COALESCE(channel,'') AS channel,COALESCE(session,'') AS session,event_ids,archived,
			%s AS from_id,%s AS from_name,%s AS asserted_by_id,%s AS asserted_by_name,created_at
			FROM memory_records ORDER BY created_at ASC, id ASC`,
			optCol("source"), optCol("subject"),
			optCol("from_id"), optCol("from_name"),
			optCol("asserted_by_id"), optCol("asserted_by_name"))
		if err := s.db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
			return out, err
		}
		for _, row := range rows {
			content := strings.TrimSpace(row.Summary)
			if content == "" {
				content = strings.TrimSpace(row.Title)
			}
			scope := event.ScopeRoom
			threadID := strings.TrimSpace(row.Session)
			if row.Private || strings.EqualFold(row.Channel, "dm") {
				scope = event.ScopeUserPrivate
				if threadID != "" && !strings.HasPrefix(threadID, "dm:") {
					threadID = "dm:" + threadID
				}
			} else if threadID == "" {
				scope = event.ScopePublic
			}
			eventIDs := []string(row.EventIDs)
			collectEventIDs(eventIDs)
			out.Memories = append(out.Memories, legacy.MemoryRecord{
				ID:             row.ID,
				Kind:           row.Kind,
				Title:          strings.TrimSpace(row.Title),
				Content:        content,
				Source:         strings.TrimSpace(row.Source),
				Subject:        strings.TrimSpace(row.Subject),
				OwnerID:        strings.TrimSpace(row.FromID),
				FromName:       strings.TrimSpace(row.FromName),
				AssertedByID:   strings.TrimSpace(row.AssertedByID),
				AssertedByName: strings.TrimSpace(row.AssertedByName),
				Channel:        strings.TrimSpace(row.Channel),
				Private:        row.Private,
				ThreadID:       threadID,
				Scope:          scope,
				Confidence:     row.Confidence,
				Importance:     row.Importance,
				SourceEventIDs: eventIDs,
				Archived:       row.Archived,
				CreatedAt:      row.CreatedAt,
			})
		}
	}

	viewerSchema := s.inspectTable(ctx, "viewer_profiles", []string{"uid", "name", "hits", "replies"})
	hasViewerSourceIDs := viewerSchema.Loaded && s.columnExists(ctx, "viewer_profiles", "profile_summary_source_ids")
	if viewerSchema.Loaded && !hasViewerSourceIDs {
		viewerSchema.Missing = append(viewerSchema.Missing, "profile_summary_source_ids")
	}
	out.Schema.Tables["viewer_profiles"] = viewerSchema
	if viewerSchema.Loaded {
		optViewerCol := func(col string) string {
			if s.columnExists(ctx, "viewer_profiles", col) {
				return fmt.Sprintf("COALESCE(%s,'')", col)
			}
			return "''"
		}
		sourceIDsExpr := "''"
		if hasViewerSourceIDs {
			sourceIDsExpr = "COALESCE(profile_summary_source_ids::text,'')"
		}
		var rows []struct {
			UID           string
			Name          string
			Summary       string
			StableSummary string
			RecentSummary string
			SourceIDsRaw  string
			Hits          int
			Replies       int
		}
		query := fmt.Sprintf(`SELECT uid,name,%s AS summary,%s AS stable_summary,%s AS recent_summary,
			%s AS source_ids_raw,hits,replies
			FROM viewer_profiles ORDER BY uid ASC`,
			optViewerCol("profile_summary"), optViewerCol("profile_summary_stable"),
			optViewerCol("profile_summary_recent"), sourceIDsExpr)
		if err := s.db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
			return out, err
		}
		for _, row := range rows {
			confidence := 0.5
			if row.Hits+row.Replies >= 3 {
				confidence = 0.7
			}
			var stableFacts []string
			if stable := strings.TrimSpace(row.StableSummary); stable != "" {
				stableFacts = append(stableFacts, stable)
			}
			var recentTopics []string
			if recent := strings.TrimSpace(row.RecentSummary); recent != "" {
				recentTopics = append(recentTopics, recent)
			}
			summary := strings.TrimSpace(row.Summary)
			if summary == "" {
				summary = strings.TrimSpace(row.StableSummary)
			}
			if summary == "" {
				summary = strings.TrimSpace(row.RecentSummary)
			}
			sourceIDs := parseLegacyStringList(row.SourceIDsRaw)
			collectEventIDs(sourceIDs)
			out.Viewers = append(out.Viewers, legacy.ViewerRecord{
				OwnerID:             row.UID,
				DisplayName:         row.Name,
				Scope:               event.ScopeRoom,
				Summary:             summary,
				StableFacts:         stableFacts,
				RecentTopics:        recentTopics,
				Confidence:          confidence,
				SourceEventIDs:      sourceIDs,
				SourceSchemaMissing: !hasViewerSourceIDs,
			})
		}
	}

	relationSchema := s.inspectTable(ctx, "memory_relations", []string{
		"from_entity_id", "to_entity_id", "predicate", "confidence", "source_event_ids",
	})
	entitySchema := s.inspectTable(ctx, "memory_entities", []string{"id", "uid"})
	out.Schema.Tables["memory_relations"] = relationSchema
	out.Schema.Tables["memory_entities"] = entitySchema
	if relationSchema.Loaded && entitySchema.Loaded {
		var rows []struct {
			FromUID    string
			ToUID      string
			Predicate  string
			Confidence float64
			EventIDs   stringArray
		}
		if err := s.db.WithContext(ctx).Raw(`SELECT f.uid AS from_uid,t.uid AS to_uid,r.predicate,
			r.confidence,r.source_event_ids
			FROM memory_relations r
			JOIN memory_entities f ON f.id=r.from_entity_id
			JOIN memory_entities t ON t.id=r.to_entity_id
			WHERE f.uid IS NOT NULL AND t.uid IS NOT NULL
			ORDER BY f.uid ASC, t.uid ASC, r.predicate ASC`).Scan(&rows).Error; err != nil {
			return out, err
		}
		for _, row := range rows {
			ids := []string(row.EventIDs)
			collectEventIDs(ids)
			out.Relations = append(out.Relations, legacy.RelationRecord{
				FromUID: row.FromUID, ToUID: row.ToUID, Predicate: row.Predicate,
				Confidence: row.Confidence, SourceIDs: ids,
			})
		}
	}

	// 按需只读查询被引用的历史事件，仅用于候选核验，绝不回灌入站。
	eventSchema := s.inspectTable(ctx, "events", []string{
		"id", "channel", "dir", "from_id", "from_name", "text", "private",
	})
	out.Schema.Tables["events"] = eventSchema
	if eventSchema.Loaded && len(neededEvents) > 0 {
		ids := make([]string, 0, len(neededEvents))
		for id := range neededEvents {
			ids = append(ids, id)
		}
		sessionExpr := "''"
		if s.columnExists(ctx, "events", "session") {
			sessionExpr = "COALESCE(session,'')"
		}
		atExpr := "now()"
		if s.columnExists(ctx, "events", "at") {
			atExpr = "at"
		}
		var rows []struct {
			ID       string
			Channel  string
			Dir      string
			Session  string
			FromID   string
			FromName string
			Text     string
			Private  bool
			At       time.Time
		}
		query := fmt.Sprintf(`SELECT id,COALESCE(channel,'') AS channel,COALESCE(dir,'') AS dir,
			%s AS session,COALESCE(from_id,'') AS from_id,COALESCE(from_name,'') AS from_name,
			COALESCE(text,'') AS text,private,%s AS at
			FROM events WHERE id = ANY(?::text[])`, sessionExpr, atExpr)
		if err := s.db.WithContext(ctx).Raw(query, stringArray(ids)).Scan(&rows).Error; err != nil {
			return out, err
		}
		for _, row := range rows {
			out.Events[row.ID] = legacy.EventRecord{
				ID:         row.ID,
				Channel:    strings.TrimSpace(row.Channel),
				Direction:  strings.TrimSpace(row.Dir),
				Session:    strings.TrimSpace(row.Session),
				FromID:     strings.TrimSpace(row.FromID),
				FromName:   strings.TrimSpace(row.FromName),
				Text:       strings.TrimSpace(row.Text),
				Private:    row.Private,
				OccurredAt: row.At,
			}
		}
	}

	return out, nil
}

func (s *LegacySource) inspectTable(ctx context.Context, table string, required []string) legacy.TableSchema {
	if !s.tableExists(ctx, table) {
		return legacy.TableSchema{Present: false, Missing: append([]string(nil), required...)}
	}
	var columns []string
	if err := s.db.WithContext(ctx).Raw(`SELECT column_name FROM information_schema.columns
		WHERE table_schema=current_schema() AND table_name=? ORDER BY ordinal_position`, table).
		Scan(&columns).Error; err != nil {
		return legacy.TableSchema{Present: true, Missing: append([]string(nil), required...)}
	}
	have := make(map[string]bool, len(columns))
	for _, column := range columns {
		have[column] = true
	}
	missing := make([]string, 0)
	for _, column := range required {
		if !have[column] {
			missing = append(missing, column)
		}
	}
	return legacy.TableSchema{
		Present: true, Loaded: len(missing) == 0, Columns: columns, Missing: missing,
	}
}

func (s *LegacySource) tableExists(ctx context.Context, table string) bool {
	var name string
	_ = s.db.WithContext(ctx).Raw(`SELECT to_regclass(?)::text`, table).Scan(&name).Error
	return name != ""
}

func (s *LegacySource) columnExists(ctx context.Context, table, column string) bool {
	var count int64
	_ = s.db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.columns
		WHERE table_schema=current_schema() AND table_name=? AND column_name=?`, table, column).Scan(&count).Error
	return count > 0
}

func parseLegacyStringList(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "{}" || strings.EqualFold(trimmed, "null") {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []string
		if err := json.Unmarshal([]byte(trimmed), &list); err == nil {
			out := make([]string, 0, len(list))
			for _, item := range list {
				if s := strings.TrimSpace(item); s != "" {
					out = append(out, s)
				}
			}
			return out
		}
	}
	var arr stringArray
	if err := arr.Scan(trimmed); err == nil && len(arr) > 0 {
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

var _ legacy.Source = (*LegacySource)(nil)
