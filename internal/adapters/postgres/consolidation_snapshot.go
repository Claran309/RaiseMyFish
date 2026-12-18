package postgres

import (
	"context"
	"database/sql"
	"slices"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"gorm.io/gorm"
)

const partitionFilter = "scope=? AND owner_person_id=? AND thread_id=? AND channel=?"

func (s *ShadowStore) Snapshot(ctx context.Context, r c.Request, l c.Limits) (c.PartitionSnapshot, error) {
	var snap c.PartitionSnapshot
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		snap, err = readSnapshot(tx, r, l, nil)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return c.PartitionSnapshot{Request: r, Limits: l}, err
	}
	return snap, nil
}

// 初读使用实时安全线。提交重验固定在原覆盖末尾，零也是有效上界。
func readSnapshot(tx *gorm.DB, r c.Request, l c.Limits, coveredTo *int64) (c.PartitionSnapshot, error) {
	var zero c.PartitionSnapshot
	if !r.Valid() || l.Size() < 1 {
		return zero, c.ErrRejected
	}
	args := []any{r.Scope, r.OwnerPersonID, r.ThreadID, r.Channel}
	const cursor = `SELECT coalesce((SELECT safe_seq FROM cog_shadow_watermark),0),
 coalesce(CASE WHEN ?='l2' THEN l2_watermark_seq ELSE l3_watermark_seq END,0),
 coalesce(CASE WHEN ?='l2' THEN l2_version ELSE l3_version END,1)
 FROM (VALUES(1)) AS base(n) LEFT JOIN cog_consolidation_cursor ON ` + partitionFilter
	var safe int64
	var cur c.Cursor
	if err := tx.Raw(cursor, append([]any{r.Level, r.Level}, args...)...).Row().Scan(&safe, &cur.Seq, &cur.Version); err != nil {
		return zero, err
	}
	through := safe
	if coveredTo != nil {
		if *coveredTo > safe {
			return zero, c.ErrConflict
		}
		through = *coveredTo
	}
	const page = `SELECT d.id,coalesce(e.thread_id,'') AS thread,e.occurred_at AS occurred
 FROM cog_experience d LEFT JOIN event_log e ON e.id=d.source_event_id AND e.seq=d.source_seq
 WHERE d.scope=? AND d.owner_person_id=? AND d.thread_id=? AND d.channel=? AND d.status='active'
 AND d.source_seq>? AND d.source_seq<=? ORDER BY d.source_seq LIMIT ?`
	var rows []struct {
		ID, Thread string
		Occurred   time.Time
	}
	if err := tx.Raw(page, append(args, cur.Seq, through, l.Size()+1)...).Scan(&rows).Error; err != nil {
		return zero, err
	}
	var events []c.Observation
	for _, row := range rows {
		e, err := scanExperience(tx.Raw(experienceByID, row.ID).Row())
		if err != nil {
			return zero, err
		}
		events = append(events, c.Observation{ExperienceEvent: e, Thread: row.Thread, Occurred: row.Occurred.UTC()})
	}
	snap, err := c.BuildSnapshot(r, l, cur, events, nil)
	if err != nil {
		return zero, err
	}
	keys, err := recallHistory(tx, snap, args)
	if err != nil {
		return zero, err
	}
	var history []c.CognitionUnit
	for _, key := range keys {
		v, err := loadView(tx, key, nil, false)
		if err != nil {
			return zero, err
		}
		history = append(history, v.CognitionUnit)
	}
	snap, err = snap.WithHistory(history)
	if err != nil {
		return zero, err
	}
	d := &snap.Dependencies
	for _, v := range d.History {
		var ids []string
		if err := tx.Raw("SELECT experience_id FROM cog_privacy_dependency WHERE is_unit=? AND target_id=?", v.Kind != "", v.ID).Scan(&ids).Error; err != nil {
			return zero, err
		}
		d.Privacy = append(d.Privacy, ids...)
	}
	slices.Sort(d.Privacy)
	d.Privacy = slices.Compact(d.Privacy)
	const active = experienceByID + ` AND status='active' AND NOT EXISTS (SELECT 1 FROM cog_redaction_tombstone t WHERE t.source_event_id=d.source_event_id)`
	for _, id := range d.Privacy {
		e, err := scanExperience(tx.Raw(active, id).Row())
		if err != nil {
			return zero, err
		}
		v, err := identity(tx, e.Original)
		if err != nil {
			return zero, err
		}
		if err := snap.Bind(e, v); err != nil {
			return zero, err
		}
	}
	return snap, nil
}

// 只流式读取同分区的有效候选，完整证据与隐私依赖仍按入选键加载。
func recallHistory(tx *gorm.DB, snap c.PartitionSnapshot, args []any) ([]c.Target, error) {
	const query = `WITH candidates AS (
 SELECT id,false AS is_unit,false AS intent,body FROM cog_episode WHERE status='active' AND ` + partitionFilter +
		` UNION ALL SELECT id,true,kind='open_intent',body FROM cog_unit d WHERE status='active' AND ` + partitionFilter + currentUnit +
		`) SELECT k.id,k.is_unit,k.intent,k.body,coalesce((
 SELECT max(e.source_seq) FROM cog_evidence_link l JOIN cog_experience e ON e.id=l.experience_id
 WHERE l.is_unit=k.is_unit AND l.target_id=k.id),0) FROM candidates k`
	rows, err := tx.Raw(query, slices.Concat(args, args)...).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	recall := c.NewHistoryRecall(snap)
	for rows.Next() {
		var key c.Target
		var intent bool
		var body string
		var seq int64
		if err := rows.Scan(&key.ID, &key.IsUnit, &intent, &body, &seq); err != nil {
			return nil, err
		}
		recall.Consider(key, body, intent, seq)
	}
	return recall.Targets(), rows.Err()
}
