package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
)

// PollGrowthTriggers 从真实 PG17 表（cog_experience 静默窗口与 0014 cog_consolidation_trigger_state 信号）
// 拉取待入队的 Phase 1 触发输入：
// 1. 严格排除 scope='system'；
// 2. 在 LIMIT 前排除已入队的 source_experience_ids，防止旧窗口占满配额导致后续分区饥饿或重复巩固；
// 3. 静默窗口判定始终基于分区全部活跃经历的最新消息时间 max(occurred_at)。
func (g *GrowthStore) PollGrowthTriggers(ctx context.Context, now time.Time, quietWindow time.Duration, limit int) ([]c.GrowthTriggerEvent, error) {
	if quietWindow <= 0 {
		quietWindow = c.DefaultPhase1QuietWindow
	}
	if limit <= 0 {
		limit = 20
	}
	var out []c.GrowthTriggerEvent
	err := WithGrowthTx(ctx, g.db, SimNowFromContext(ctx), func(tx *gorm.DB) error {
		refNow := now.UTC()
		if refNow.IsZero() {
			if err := tx.Raw("SELECT rmf_now()").Row().Scan(&refNow); err != nil {
				return err
			}
			refNow = refNow.UTC()
		}
		quietCutoff := refNow.Add(-quietWindow)

		// 1. 静默窗口到达（默认 >= 6h 无新消息）：
		// partition_latest 按分区全部活跃经历计算最新消息时间；在 LIMIT 前剔除已入队的 source_experience_ids。
		qRows, err := tx.Raw(`
			WITH enqueued_exp AS (
				SELECT DISTINCT unnest(source_experience_ids) AS exp_id
				FROM growth_extraction_jobs
			),
			partition_latest AS (
				SELECT scope, owner_person_id, channel, thread_id,
				       max(occurred_at) AS latest_activity_at
				FROM cog_experience
				WHERE status = 'active'
				  AND scope IN ('public', 'room', 'user_private', 'self')
				GROUP BY scope, owner_person_id, channel, thread_id
			)
			SELECT e.scope, e.owner_person_id, e.channel, e.thread_id,
			       min(e.occurred_at) AS window_start,
			       max(e.occurred_at) AS window_end,
			       p.latest_activity_at,
			       jsonb_agg(e.id ORDER BY e.occurred_at ASC, e.source_seq ASC) AS exp_ids,
			       string_agg(e.body, E'\n' ORDER BY e.occurred_at ASC, e.source_seq ASC) AS raw_payload
			FROM cog_experience e
			JOIN partition_latest p
			  ON p.scope = e.scope
			 AND p.owner_person_id = e.owner_person_id
			 AND p.channel = e.channel
			 AND p.thread_id = e.thread_id
			LEFT JOIN enqueued_exp q ON q.exp_id = e.id
			WHERE e.status = 'active'
			  AND e.scope IN ('public', 'room', 'user_private', 'self')
			  AND p.latest_activity_at <= ?
			  AND q.exp_id IS NULL
			GROUP BY e.scope, e.owner_person_id, e.channel, e.thread_id, p.latest_activity_at
			ORDER BY max(e.occurred_at) ASC, e.scope ASC, e.owner_person_id ASC, e.channel ASC, e.thread_id ASC
			LIMIT ?`,
			quietCutoff, limit,
		).Rows()
		if err != nil {
			return err
		}
		defer func() { _ = qRows.Close() }()

		emittedExpIDs := make([]string, 0)
		for qRows.Next() {
			var scopeStr, ownerID, chStr, threadID, payload string
			var winStart, winEnd, latestAt time.Time
			var idsRaw []byte
			if err := qRows.Scan(&scopeStr, &ownerID, &chStr, &threadID, &winStart, &winEnd, &latestAt, &idsRaw, &payload); err != nil {
				return err
			}
			var expIDs []string
			if len(idsRaw) > 0 {
				if err := json.Unmarshal(idsRaw, &expIDs); err != nil {
					return err
				}
			}
			emittedExpIDs = append(emittedExpIDs, expIDs...)
			out = append(out, c.GrowthTriggerEvent{
				Source:              c.GrowthTriggerQuietWindow,
				SignalKey:           fmt.Sprintf("quiet:%d", winEnd.UTC().UnixNano()),
				OwnerPersonID:       ownerID,
				Channel:             event.Channel(chStr),
				ThreadID:            threadID,
				Scope:               event.Scope(scopeStr),
				WindowStart:         winStart.UTC(),
				WindowEnd:           winEnd.UTC(),
				LastActivityAt:      latestAt.UTC(),
				SourceExperienceIDs: expIDs,
				RawPayload:          payload,
				TriggerKind:         c.ExperienceTrigger,
			})
		}
		if err := qRows.Err(); err != nil {
			return err
		}

		// 2. 0014_cognition_l2_triggers 触发信号桥接（排除 system 与已入队/本轮已发出的经历）
		rem := limit - len(out)
		if rem <= 0 {
			return nil
		}
		sRows, err := tx.Raw(`
			WITH enqueued_exp AS (
				SELECT DISTINCT unnest(source_experience_ids) AS exp_id
				FROM growth_extraction_jobs
				UNION
				SELECT unnest(?::text[]) AS exp_id
			)
			SELECT t.scope, t.owner_person_id, t.channel, t.thread_id, t.trigger_kind, t.last_signal_key,
			       min(e.occurred_at) AS window_start,
			       max(e.occurred_at) AS window_end,
			       jsonb_agg(e.id ORDER BY e.occurred_at ASC, e.source_seq ASC) AS exp_ids,
			       string_agg(e.body, E'\n' ORDER BY e.occurred_at ASC, e.source_seq ASC) AS raw_payload
			FROM cog_consolidation_trigger_state t
			JOIN cog_experience e
			  ON e.scope = t.scope
			 AND e.owner_person_id = t.owner_person_id
			 AND e.channel = t.channel
			 AND e.thread_id = t.thread_id
			 AND e.status = 'active'
			LEFT JOIN enqueued_exp q ON q.exp_id = e.id
			WHERE t.level = 'l2'
			  AND t.last_signal_key <> ''
			  AND t.scope IN ('public', 'room', 'user_private')
			  AND q.exp_id IS NULL
			GROUP BY t.scope, t.owner_person_id, t.channel, t.thread_id, t.trigger_kind, t.last_signal_key
			ORDER BY max(e.occurred_at) ASC, t.scope ASC, t.owner_person_id ASC, t.channel ASC, t.thread_id ASC
			LIMIT ?`,
			pgTextArray(emittedExpIDs), rem,
		).Rows()
		if err != nil {
			return err
		}
		defer func() { _ = sRows.Close() }()

		for sRows.Next() {
			var scopeStr, ownerID, chStr, threadID, kindStr, signalKey, payload string
			var winStart, winEnd time.Time
			var idsRaw []byte
			if err := sRows.Scan(&scopeStr, &ownerID, &chStr, &threadID, &kindStr, &signalKey, &winStart, &winEnd, &idsRaw, &payload); err != nil {
				return err
			}
			var expIDs []string
			if len(idsRaw) > 0 {
				if err := json.Unmarshal(idsRaw, &expIDs); err != nil {
					return err
				}
			}
			out = append(out, c.GrowthTriggerEvent{
				Source:              c.GrowthTriggerL2Signal,
				SignalKey:           signalKey,
				OwnerPersonID:       ownerID,
				Channel:             event.Channel(chStr),
				ThreadID:            threadID,
				Scope:               event.Scope(scopeStr),
				WindowStart:         winStart.UTC(),
				WindowEnd:           winEnd.UTC(),
				LastActivityAt:      winEnd.UTC(),
				SourceExperienceIDs: expIDs,
				RawPayload:          payload,
				TriggerKind:         c.TriggerKind(kindStr),
			})
		}
		return sRows.Err()
	})
	return out, err
}
