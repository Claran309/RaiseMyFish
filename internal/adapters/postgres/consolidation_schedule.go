package postgres

import (
	"context"
	"encoding/json"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"gorm.io/gorm"
)

// 每次最多安排两个不同层级或分区，已排队分区不阻塞其他分区。
func (s *ShadowStore) ScheduleConsolidation(ctx context.Context) error {
	return s.write(ctx, func(tx *gorm.DB) error {
		const query = `SELECT e.scope,e.owner_person_id,e.thread_id,e.channel,v.level
 FROM cog_experience e CROSS JOIN (VALUES ('l2'),('l3')) v(level)
 LEFT JOIN cog_consolidation_cursor c USING(scope,owner_person_id,thread_id,channel)
 WHERE e.status='active' AND e.source_seq<=(SELECT safe_seq FROM cog_shadow_watermark)
 AND e.source_seq>coalesce(CASE v.level WHEN 'l2' THEN c.l2_watermark_seq ELSE c.l3_watermark_seq END,0)
 AND NOT EXISTS (SELECT 1 FROM job j WHERE j.kind='shadow_cognition_consolidate' AND j.status IN ('ready','running')
 AND j.payload->>'Level'=v.level AND j.payload->>'Scope'=e.scope AND j.payload->>'OwnerPersonID'=e.owner_person_id
 AND j.payload->>'ThreadID'=e.thread_id AND j.payload->>'Channel'=e.channel)
 GROUP BY e.scope,e.owner_person_id,e.thread_id,e.channel,v.level ORDER BY min(e.source_seq),v.level LIMIT 2`
		var rows []struct{ Scope, OwnerPersonID, ThreadID, Channel, Level string }
		if err := tx.Raw(query).Scan(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			r := c.Request{RunID: id.New("run"), Trigger: c.ExperienceTrigger}
			r.Level = row.Level
			r.Scope = event.Scope(row.Scope)
			r.OwnerPersonID = row.OwnerPersonID
			r.ThreadID = row.ThreadID
			r.Channel = event.Channel(row.Channel)
			raw, err := json.Marshal(r)
			if err != nil {
				return err
			}
			if _, err := (&JobStore{tx}).Enqueue(ctx, c.ConsolidationKind, raw, time.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}
