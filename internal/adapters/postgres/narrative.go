package postgres

import (
	"context"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
)

const sharedNarrativeEventFilter = "e.actor_id=? AND e.kind=? AND e.scope=? AND e.channel IN (?,?)"

func sharedNarrativeEventArgs(selfID string) []any {
	return []any{selfID, event.KindActionSent, event.ScopePublic, event.ChannelLive, event.ChannelComment}
}

// ListSharedNarrativeEvents 在取最近记录前按鱼的身份、已确认动作和公开受众过滤。
func (s *SelfStore) ListSharedNarrativeEvents(ctx context.Context, selfID string, limit int) ([]event.Event, error) {
	if selfID == "" || limit <= 0 {
		return nil, nil
	}
	var rows []eventRow
	sql := `SELECT id,seq,dedupe_key,source,channel,thread_id,actor_id,actor_name,addressee_id,reply_to,
		kind,text,scope,salience,tags,payload,occurred_at,received_at
		FROM event_log e WHERE ` + sharedNarrativeEventFilter + ` ORDER BY e.seq DESC LIMIT ?`
	if err := s.db.WithContext(ctx).Raw(sql, append(sharedNarrativeEventArgs(selfID), limit)...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]event.Event, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

// SaveNarrative 保存叙事。
func (s *SelfStore) SaveNarrative(ctx context.Context, n self.Narrative) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO self_narrative(
		id,period_kind,period_start,period_end,text,source_event_ids,source_action_ids,version,created_at
	) VALUES (?,?,?,?,?,?,?,?,?)`, n.ID, n.PeriodKind, n.PeriodStart, n.PeriodEnd, n.Text,
		stringArray(n.SourceEventIDs), stringArray(n.SourceActionIDs), n.Version, n.CreatedAt).Error
}

// LatestNarrative 返回最近的归档叙事。
func (s *SelfStore) LatestNarrative(ctx context.Context, kind string) (self.Narrative, error) {
	return s.latestNarrative(ctx, kind, "", false)
}

// LatestSharedNarrative 跳过旧版本和任何来源不可核验的共享叙事。
func (s *SelfStore) LatestSharedNarrative(ctx context.Context, kind, selfID string) (self.Narrative, error) {
	if selfID == "" {
		return self.Narrative{}, self.ErrNotFound
	}
	return s.latestNarrative(ctx, kind, selfID, true)
}

func (s *SelfStore) latestNarrative(ctx context.Context, kind, selfID string, shared bool) (self.Narrative, error) {
	var row struct {
		ID              string
		PeriodKind      string
		PeriodStart     time.Time
		PeriodEnd       time.Time
		Text            string
		SourceEventIDs  stringArray
		SourceActionIDs stringArray
		Version         int64
		CreatedAt       time.Time
	}
	sql := `SELECT id,period_kind,period_start,period_end,text,source_event_ids,source_action_ids,version,created_at
		FROM self_narrative n WHERE true`
	args := []any{}
	if kind != "" {
		sql += " AND n.period_kind=?"
		args = append(args, kind)
	}
	if shared {
		sql += ` AND n.version=? AND cardinality(n.source_action_ids)=0
			AND NOT EXISTS (
				SELECT 1 FROM unnest(n.source_event_ids) AS source(event_id)
				LEFT JOIN event_log e ON e.id=source.event_id AND ` + sharedNarrativeEventFilter + `
				WHERE e.id IS NULL
			)`
		args = append(args, self.SharedNarrativeVersion)
		args = append(args, sharedNarrativeEventArgs(selfID)...)
	}
	sql += " ORDER BY n.created_at DESC, n.id DESC LIMIT 1"
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&row).Error; err != nil {
		return self.Narrative{}, err
	}
	if row.ID == "" {
		return self.Narrative{}, self.ErrNotFound
	}
	return self.Narrative{
		ID: row.ID, PeriodKind: row.PeriodKind, PeriodStart: row.PeriodStart, PeriodEnd: row.PeriodEnd,
		Text: row.Text, SourceEventIDs: []string(row.SourceEventIDs),
		SourceActionIDs: []string(row.SourceActionIDs), Version: row.Version, CreatedAt: row.CreatedAt,
	}, nil
}
