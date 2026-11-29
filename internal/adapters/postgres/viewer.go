package postgres

import (
	"context"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/viewer"
	"gorm.io/gorm"
)

// ViewerStore 实现 viewer.Store；scope 是主键的一部分，查询不能跨 scope。
type ViewerStore struct{ db *gorm.DB }

// GetProfile 返回精确 scope 内的档案。
func (s *ViewerStore) GetProfile(ctx context.Context, scope event.Scope, threadID, ownerID string) (viewer.Profile, error) {
	var row struct {
		Scope          string
		ThreadID       string
		OwnerID        string
		DisplayName    string
		Summary        string
		StableFacts    stringArray
		RecentTopics   stringArray
		Confidence     float64
		SourceEventIDs stringArray
		UpdatedAt      time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT scope,thread_id,owner_id,display_name,summary,
		stable_facts,recent_topics,confidence,source_event_ids,updated_at
		FROM viewer_profile WHERE scope=? AND owner_id=?
		AND (thread_id=? OR (scope='room' AND thread_id=''))
		ORDER BY CASE WHEN thread_id=? THEN 0 ELSE 1 END LIMIT 1`,
		string(scope), ownerID, threadID, threadID).Scan(&row).Error; err != nil {
		return viewer.Profile{}, err
	}
	if row.OwnerID == "" {
		return viewer.Profile{}, viewer.ErrNotFound
	}
	return viewer.Profile{
		OwnerID: row.OwnerID, Scope: event.Scope(row.Scope), ThreadID: row.ThreadID,
		DisplayName: row.DisplayName, Summary: row.Summary,
		StableFacts: []string(row.StableFacts), RecentTopics: []string(row.RecentTopics),
		Confidence: row.Confidence, SourceEventIDs: []string(row.SourceEventIDs),
		UpdatedAt: row.UpdatedAt,
	}, nil
}

// UpsertProfile 保存规范化档案。
func (s *ViewerStore) UpsertProfile(ctx context.Context, profile viewer.Profile) error {
	profile = viewer.Normalize(profile)
	if profile.UpdatedAt.IsZero() {
		profile.UpdatedAt = time.Now().UTC()
	}
	return s.db.WithContext(ctx).Exec(`INSERT INTO viewer_profile(
		scope,thread_id,owner_id,display_name,summary,stable_facts,recent_topics,
		confidence,source_event_ids,updated_at
	) VALUES (?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT (scope,thread_id,owner_id) DO UPDATE SET
		display_name=EXCLUDED.display_name,summary=EXCLUDED.summary,
		stable_facts=EXCLUDED.stable_facts,recent_topics=EXCLUDED.recent_topics,
		confidence=EXCLUDED.confidence,source_event_ids=EXCLUDED.source_event_ids,
		updated_at=EXCLUDED.updated_at`,
		string(profile.Scope), profile.ThreadID, profile.OwnerID, profile.DisplayName,
		profile.Summary, stringArray(profile.StableFacts), stringArray(profile.RecentTopics),
		profile.Confidence, stringArray(profile.SourceEventIDs), profile.UpdatedAt).Error
}

// ListProfiles 实现 viewer.Lister；公私隔离在 SQL 层强制执行。
func (s *ViewerStore) ListProfiles(ctx context.Context, f viewer.ListFilter) (viewer.ListResult, error) {
	if f.Scope == event.ScopeUserPrivate && !f.IncludePrivate {
		return viewer.ListResult{Items: []viewer.Profile{}, Total: 0}, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	where := []string{"1=1"}
	args := []any{}
	if !f.IncludePrivate {
		where = append(where, "scope <> 'user_private'")
	}
	if f.Scope != "" {
		where = append(where, "scope = ?")
		args = append(args, string(f.Scope))
	}
	if threadID := strings.TrimSpace(f.ThreadID); threadID != "" {
		where = append(where, "thread_id = ?")
		args = append(args, threadID)
	}
	if ownerID := strings.TrimSpace(f.OwnerID); ownerID != "" {
		where = append(where, "owner_id = ?")
		args = append(args, ownerID)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + q + "%"
		where = append(where, "(owner_id ILIKE ? OR display_name ILIKE ? OR summary ILIKE ? OR array_to_string(stable_facts, ' ') ILIKE ? OR array_to_string(recent_topics, ' ') ILIKE ?)")
		args = append(args, like, like, like, like, like)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.WithContext(ctx).Raw("SELECT count(*) FROM viewer_profile WHERE "+whereSQL, args...).Scan(&total).Error; err != nil {
		return viewer.ListResult{}, err
	}
	if total == 0 || offset >= total {
		return viewer.ListResult{Items: []viewer.Profile{}, Total: total}, nil
	}
	queryArgs := append(append([]any(nil), args...), limit, offset)
	var rows []struct {
		Scope          string
		ThreadID       string
		OwnerID        string
		DisplayName    string
		Summary        string
		StableFacts    stringArray
		RecentTopics   stringArray
		Confidence     float64
		SourceEventIDs stringArray
		UpdatedAt      time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT scope,thread_id,owner_id,display_name,summary,
		stable_facts,recent_topics,confidence,source_event_ids,updated_at
		FROM viewer_profile WHERE `+whereSQL+` ORDER BY updated_at DESC, owner_id ASC LIMIT ? OFFSET ?`, queryArgs...).Scan(&rows).Error; err != nil {
		return viewer.ListResult{}, err
	}
	items := make([]viewer.Profile, 0, len(rows))
	for _, row := range rows {
		items = append(items, viewer.Profile{
			OwnerID: row.OwnerID, Scope: event.Scope(row.Scope), ThreadID: row.ThreadID,
			DisplayName: row.DisplayName, Summary: row.Summary,
			StableFacts: []string(row.StableFacts), RecentTopics: []string(row.RecentTopics),
			Confidence: row.Confidence, SourceEventIDs: []string(row.SourceEventIDs),
			UpdatedAt: row.UpdatedAt,
		})
	}
	return viewer.ListResult{Items: items, Total: total}, nil
}

var _ viewer.Store = (*ViewerStore)(nil)
var _ viewer.Lister = (*ViewerStore)(nil)
