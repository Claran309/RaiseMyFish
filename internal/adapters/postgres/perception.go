package postgres

import (
	"context"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"gorm.io/gorm"
)

// PerceptionStore 实现 perception.Store。
type PerceptionStore struct{ db *gorm.DB }

// SaveObservation 幂等保存感知摘要。
func (s *PerceptionStore) SaveObservation(ctx context.Context, o perception.Observation) error {
	o = perception.Normalize(o)
	return s.db.WithContext(ctx).Exec(`INSERT INTO perception_observation(
		id,source,modality,stream_id,thread_id,start_at,end_at,summary,entities,ocr_text,asr_text,
		confidence,salience,media_ref,scope,owner_id,created_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,now())
	ON CONFLICT (id) DO UPDATE SET summary=EXCLUDED.summary,entities=EXCLUDED.entities,
		ocr_text=EXCLUDED.ocr_text,asr_text=EXCLUDED.asr_text,confidence=EXCLUDED.confidence,
		salience=EXCLUDED.salience,media_ref=EXCLUDED.media_ref`,
		o.ID, o.Source, string(o.Modality), o.StreamID, o.ThreadID, o.Start, o.End, o.Summary,
		stringArray(o.Entities), o.OCRText, o.ASRText, o.Confidence, o.Salience, o.MediaRef,
		string(o.Scope), o.OwnerID).Error
}

// RecentObservations 返回线程近期观察。
func (s *PerceptionStore) RecentObservations(ctx context.Context, threadID string, since time.Time, limit int) ([]perception.Observation, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	return s.observations(ctx, "WHERE thread_id=? AND end_at>=? ORDER BY end_at ASC LIMIT ?", threadID, since, limit)
}

// PublicVisualObservations 在限量前按线程、可见性和视觉模态过滤。
func (s *PerceptionStore) PublicVisualObservations(ctx context.Context, q perception.VisualQuery) ([]perception.Observation, error) {
	if q.ThreadID == "" || q.Limit <= 0 {
		return nil, nil
	}
	where := "WHERE thread_id=? AND scope IN ('public','room') AND modality IN ('video','image')"
	args := []any{q.ThreadID}
	if q.ID != "" {
		where += " AND id=?"
		args = append(args, q.ID)
	}
	if !q.Since.IsZero() {
		where += " AND end_at>=?"
		args = append(args, q.Since)
	}
	if !q.Until.IsZero() {
		where += " AND end_at<=?"
		args = append(args, q.Until)
	}
	return s.observations(ctx, where+" ORDER BY end_at DESC, id DESC LIMIT ?", append(args, q.Limit)...)
}

func (s *PerceptionStore) observations(ctx context.Context, filter string, args ...any) ([]perception.Observation, error) {
	var rows []struct {
		ID         string
		Source     string
		Modality   string
		StreamID   string
		ThreadID   string
		StartAt    time.Time
		EndAt      time.Time
		Summary    string
		Entities   stringArray
		OCRText    string
		ASRText    string
		Confidence float64
		Salience   float64
		MediaRef   string
		Scope      string
		OwnerID    string
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,source,modality,stream_id,thread_id,start_at,end_at,
		summary,entities,ocr_text,asr_text,confidence,salience,media_ref,scope,owner_id
		FROM perception_observation `+filter, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]perception.Observation, 0, len(rows))
	for _, row := range rows {
		out = append(out, perception.Observation{
			ID: row.ID, Source: row.Source, Modality: perception.Modality(row.Modality),
			StreamID: row.StreamID, ThreadID: row.ThreadID, Start: row.StartAt, End: row.EndAt,
			Summary: row.Summary, Entities: []string(row.Entities), OCRText: row.OCRText,
			ASRText: row.ASRText, Confidence: row.Confidence, Salience: row.Salience,
			MediaRef: row.MediaRef, Scope: event.Scope(row.Scope), OwnerID: row.OwnerID,
		})
	}
	return out, nil
}

var _ perception.Store = (*PerceptionStore)(nil)
