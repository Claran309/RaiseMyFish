package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
)

// growthPrivatePartitionAuthorizedSQL 复用 consolidation_schedule.go:44-47 的私聊授权复核谓词：
// 对 user_private 分区校验该分区下全部经历对应的当前账号绑定、allow_private_channel 与 binding_version。
func growthPrivatePartitionAuthorizedSQL(alias string) string {
	return fmt.Sprintf(`(
		%[1]s.scope <> 'user_private'
		OR (
			%[1]s.owner_person_id <> ''
			AND NOT EXISTS (
				SELECT 1
				FROM cog_experience x
				LEFT JOIN person_channel_identity i
				  ON i.channel = x.original_channel
				 AND i.external_user_id = x.external_user_id
				WHERE x.scope = %[1]s.scope
				  AND x.owner_person_id = %[1]s.owner_person_id
				  AND x.thread_id = %[1]s.thread_id
				  AND x.channel = %[1]s.channel
				  AND NOT COALESCE(
				      i.allow_private_channel
				      AND i.person_id = x.person_id
				      AND i.person_id = x.owner_person_id
				      AND i.version = x.binding_version,
				      false
				  )
			)
		)
	)`, alias)
}

// PollGrowthTriggers 从真实 PG17 表（cog_experience 静默窗口与 0014 cog_consolidation_trigger_state 信号）
// 拉取待入队的 Phase 1 触发输入：
//  1. 严格排除 scope='system'，并对 user_private 复核当前账号绑定、授权与版本；
//  2. 在 LIMIT 前排除已入队的 source_experience_ids，防止旧窗口占满配额导致后续分区饥饿或重复巩固；
//  3. 静默窗口判定始终基于分区全部活跃经历的最新消息时间 max(occurred_at)；
//  4. 0014 L2 触发信号通过 growth_extraction_jobs.trigger_signal_keys 持久化消费标记，
//     同分区多个 trigger_kind 同轮信号一并记为已消费，防止旧 last_signal_key 持续提前触发新增未静默消息。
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
		// partition_latest 按分区全部活跃经历计算最新消息时间；在 LIMIT 前剔除已入队经历、复核私聊授权，
		// 并顺带记录该分区当时已有的 0014 信号标记，避免旧信号在后续未静默消息到来时错误生效。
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
			       string_agg(e.body, E'\n' ORDER BY e.occurred_at ASC, e.source_seq ASC) AS raw_payload,
			       COALESCE((
			           SELECT jsonb_agg(
			               ('l2:' || t.scope || '|' || t.owner_person_id || '|' || t.channel || '|' || t.thread_id || '|' || t.trigger_kind || '|' || t.last_signal_key)
			               ORDER BY t.trigger_kind ASC, t.last_signal_key ASC
			           )
			           FROM cog_consolidation_trigger_state t
			           WHERE t.level = 'l2'
			             AND t.last_signal_key <> ''
			             AND t.scope = e.scope
			             AND t.owner_person_id = e.owner_person_id
			             AND t.channel = e.channel
			             AND t.thread_id = e.thread_id
			       ), '[]'::jsonb) AS sig_tokens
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
			  AND `+growthPrivatePartitionAuthorizedSQL("e")+`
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
		emittedSigTokens := make([]string, 0)
		seenExpSets := make(map[string]struct{})
		for qRows.Next() {
			var scopeStr, ownerID, chStr, threadID, payload string
			var winStart, winEnd, latestAt time.Time
			var idsRaw, sigRaw []byte
			if err := qRows.Scan(&scopeStr, &ownerID, &chStr, &threadID, &winStart, &winEnd, &latestAt, &idsRaw, &payload, &sigRaw); err != nil {
				return err
			}
			var expIDs, sigTokens []string
			if len(idsRaw) > 0 {
				if err := json.Unmarshal(idsRaw, &expIDs); err != nil {
					return err
				}
			}
			if len(sigRaw) > 0 {
				if err := json.Unmarshal(sigRaw, &sigTokens); err != nil {
					return err
				}
			}
			setKey := triggerExpSetKey(scopeStr, ownerID, chStr, threadID, expIDs)
			if _, dup := seenExpSets[setKey]; dup {
				continue
			}
			seenExpSets[setKey] = struct{}{}
			emittedExpIDs = append(emittedExpIDs, expIDs...)
			emittedSigTokens = append(emittedSigTokens, sigTokens...)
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
				TriggerSignalKeys:   sigTokens,
				RawPayload:          payload,
				TriggerKind:         c.ExperienceTrigger,
			})
		}
		if err := qRows.Err(); err != nil {
			return err
		}

		// 2. 0014_cognition_l2_triggers 触发信号桥接：
		// 先过滤掉已在 growth_extraction_jobs.trigger_signal_keys 或本轮消费过的旧信号；
		// 同分区存在多个未消费 trigger_kind 时合并为 1 条触发并将该分区本轮全部未消费信号标记一并持久化，
		// 杜绝旧 last_signal_key（含同轮其他 trigger_kind）在后续新增未静默消息时反复生效。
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
			),
			consumed_signals AS (
				SELECT DISTINCT unnest(trigger_signal_keys) AS sig_token
				FROM growth_extraction_jobs
				UNION
				SELECT unnest(?::text[]) AS sig_token
			),
			unconsumed_signals AS (
				SELECT t.scope, t.owner_person_id, t.channel, t.thread_id, t.trigger_kind, t.last_signal_key,
				       ('l2:' || t.scope || '|' || t.owner_person_id || '|' || t.channel || '|' || t.thread_id || '|' || t.trigger_kind || '|' || t.last_signal_key) AS sig_token
				FROM cog_consolidation_trigger_state t
				LEFT JOIN consumed_signals cs
				  ON cs.sig_token = ('l2:' || t.scope || '|' || t.owner_person_id || '|' || t.channel || '|' || t.thread_id || '|' || t.trigger_kind || '|' || t.last_signal_key)
				WHERE t.level = 'l2'
				  AND t.last_signal_key <> ''
				  AND t.scope IN ('public', 'room', 'user_private')
				  AND cs.sig_token IS NULL
			),
			partition_signals AS (
				SELECT scope, owner_person_id, channel, thread_id,
				       (array_agg(trigger_kind ORDER BY CASE trigger_kind WHEN 'experience' THEN 1 WHEN 'state' THEN 2 ELSE 3 END ASC, last_signal_key ASC))[1] AS trigger_kind,
				       (array_agg(last_signal_key ORDER BY CASE trigger_kind WHEN 'experience' THEN 1 WHEN 'state' THEN 2 ELSE 3 END ASC, last_signal_key ASC))[1] AS last_signal_key,
				       jsonb_agg(sig_token ORDER BY sig_token ASC) AS sig_tokens
				FROM unconsumed_signals
				GROUP BY scope, owner_person_id, channel, thread_id
			)
			SELECT t.scope, t.owner_person_id, t.channel, t.thread_id, t.trigger_kind, t.last_signal_key, t.sig_tokens,
			       min(e.occurred_at) AS window_start,
			       max(e.occurred_at) AS window_end,
			       jsonb_agg(e.id ORDER BY e.occurred_at ASC, e.source_seq ASC) AS exp_ids,
			       string_agg(e.body, E'\n' ORDER BY e.occurred_at ASC, e.source_seq ASC) AS raw_payload
			FROM partition_signals t
			JOIN cog_experience e
			  ON e.scope = t.scope
			 AND e.owner_person_id = t.owner_person_id
			 AND e.channel = t.channel
			 AND e.thread_id = t.thread_id
			 AND e.status = 'active'
			LEFT JOIN enqueued_exp q ON q.exp_id = e.id
			WHERE q.exp_id IS NULL
			  AND `+growthPrivatePartitionAuthorizedSQL("e")+`
			GROUP BY t.scope, t.owner_person_id, t.channel, t.thread_id, t.trigger_kind, t.last_signal_key, t.sig_tokens
			ORDER BY max(e.occurred_at) ASC, t.scope ASC, t.owner_person_id ASC, t.channel ASC, t.thread_id ASC
			LIMIT ?`,
			pgTextArray(emittedExpIDs), pgTextArray(emittedSigTokens), rem,
		).Rows()
		if err != nil {
			return err
		}
		defer func() { _ = sRows.Close() }()

		for sRows.Next() {
			var scopeStr, ownerID, chStr, threadID, kindStr, signalKey, payload string
			var winStart, winEnd time.Time
			var sigRaw, idsRaw []byte
			if err := sRows.Scan(&scopeStr, &ownerID, &chStr, &threadID, &kindStr, &signalKey, &sigRaw, &winStart, &winEnd, &idsRaw, &payload); err != nil {
				return err
			}
			var expIDs, sigTokens []string
			if len(idsRaw) > 0 {
				if err := json.Unmarshal(idsRaw, &expIDs); err != nil {
					return err
				}
			}
			if len(sigRaw) > 0 {
				if err := json.Unmarshal(sigRaw, &sigTokens); err != nil {
					return err
				}
			}
			setKey := triggerExpSetKey(scopeStr, ownerID, chStr, threadID, expIDs)
			if _, dup := seenExpSets[setKey]; dup {
				continue
			}
			seenExpSets[setKey] = struct{}{}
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
				TriggerSignalKeys:   sigTokens,
				RawPayload:          payload,
				TriggerKind:         c.TriggerKind(kindStr),
			})
		}
		return sRows.Err()
	})
	return out, err
}

func triggerExpSetKey(scope, ownerID, channel, threadID string, expIDs []string) string {
	sorted := slices.Clone(expIDs)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	return strings.Join([]string{scope, ownerID, channel, threadID, strings.Join(sorted, ",")}, "|")
}
