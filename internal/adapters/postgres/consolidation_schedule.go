package postgres

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"context"
	"encoding/json"
	"gorm.io/gorm"
	"time"
)

// 仅在影子事务锁内读取信号。无事件时间的旧记录按已静默处理。
const signalSQL = `WITH sources AS (
 SELECT d.scope,d.owner_person_id,d.thread_id,d.channel,'experience' AS kind,
 min(d.source_seq)::text AS signal,min(d.source_seq) AS oldest
 FROM cog_experience d LEFT JOIN cog_consolidation_cursor w USING(scope,owner_person_id,thread_id,channel)
 LEFT JOIN event_log e ON e.id=d.source_event_id AND e.seq=d.source_seq
 WHERE d.status='active' AND d.source_seq>coalesce(w.l2_watermark_seq,0)
 AND d.source_seq<=coalesce((SELECT safe_seq FROM cog_shadow_watermark),0)
 GROUP BY d.scope,d.owner_person_id,d.thread_id,d.channel
 HAVING count(*)>=? OR coalesce(max(e.occurred_at),'-infinity')<=?
 UNION ALL
 SELECT scope,owner_person_id,thread_id,channel,kind,
 encode(sha256(convert_to(string_agg(item,',' ORDER BY item),'UTF8')),'hex'),NULL
 FROM (
 SELECT scope,owner_person_id,thread_id,channel,'state' AS kind,'e:'||id||':'||status AS item
 FROM cog_experience WHERE status<>'active'
 UNION ALL SELECT scope,owner_person_id,thread_id,channel,'state','p:'||id||':'||version||':'||status
 FROM cog_episode WHERE governed OR status<>'active'
 UNION ALL SELECT scope,owner_person_id,thread_id,channel,'state','u:'||id||':'||version||':'||status
 FROM cog_unit WHERE governed OR status<>'active'
 UNION ALL SELECT scope,owner_person_id,thread_id,channel,'intent',id||':'||version
 FROM cog_unit d WHERE kind='open_intent' AND status='active' AND NOT governed` + currentUnit + `
 ) signals GROUP BY scope,owner_person_id,thread_id,channel,kind
)
SELECT a.*,coalesce(t.last_signal_key,'') AS last_signal_key,t.cooldown_until,
 coalesce(t.consecutive_noops,0) AS consecutive_noops,coalesce(t.intent_chain_depth,0) AS intent_chain_depth
 FROM sources a LEFT JOIN cog_consolidation_trigger_state t ON
 (a.scope,a.owner_person_id,a.thread_id,a.channel,a.kind)=(t.scope,t.owner_person_id,t.thread_id,t.channel,t.trigger_kind) AND t.level='l2'
 WHERE NOT EXISTS (SELECT 1 FROM job j WHERE j.kind='shadow_cognition_consolidate' AND j.status IN ('ready','running')
 AND j.payload->>'Level'='l2' AND j.payload->>'Scope'=a.scope AND j.payload->>'OwnerPersonID'=a.owner_person_id
 AND j.payload->>'ThreadID'=a.thread_id AND j.payload->>'Channel'=a.channel)
 AND (a.scope<>'user_private' OR NOT EXISTS (
 SELECT 1 FROM cog_experience x LEFT JOIN person_channel_identity i ON i.channel=x.original_channel AND i.external_user_id=x.external_user_id
 WHERE (x.scope,x.owner_person_id,x.thread_id,x.channel)=(a.scope,a.owner_person_id,a.thread_id,a.channel)
 AND NOT coalesce(i.allow_private_channel AND i.person_id=x.person_id AND i.version=x.binding_version,false)))
 ORDER BY oldest NULLS LAST,kind DESC,a.scope,a.owner_person_id,a.thread_id,a.channel`

func (s *ShadowStore) ScheduleConsolidation(ctx context.Context, cfg c.Schedule) error {
	if !cfg.L2Enabled || cfg.L3Enabled {
		return nil
	}
	cfg = cfg.Defaults()
	return s.write(ctx, func(tx *gorm.DB) error {
		now := time.Now().UTC()
		var rows []struct {
			Scope                           event.Scope
			Channel                         event.Channel
			OwnerPersonID, ThreadID, Signal string
			Kind                            c.TriggerKind
			c.TriggerState
		}
		if err := tx.Raw(signalSQL, cfg.Backlog, now.Add(-cfg.Quiet)).Scan(&rows).Error; err != nil {
			return err
		}
		seen := map[c.Partition]bool{}
		for _, v := range rows {
			r := c.Request{RunID: id.New("run"), Trigger: v.Kind}
			r.Scope, r.OwnerPersonID, r.ThreadID, r.Channel, r.Level = v.Scope, v.OwnerPersonID, v.ThreadID, v.Channel, "l2"
			next, ok := v.Admit(cfg, v.Kind, v.Signal, now)
			if !ok || seen[r.Partition] {
				continue
			}
			raw, err := json.Marshal(r)
			if err != nil {
				return err
			}
			const save = `INSERT INTO cog_consolidation_trigger_state(scope,owner_person_id,thread_id,channel,level,trigger_kind,last_signal_key,last_triggered_at,cooldown_until,intent_chain_depth)
 VALUES(?,?,?,?,'l2',?,?,?,?,?) ON CONFLICT(scope,owner_person_id,thread_id,channel,level,trigger_kind)
 DO UPDATE SET last_signal_key=excluded.last_signal_key,last_triggered_at=excluded.last_triggered_at,cooldown_until=excluded.cooldown_until,intent_chain_depth=excluded.intent_chain_depth,updated_at=now()`
			if err := tx.Exec(save, r.Scope, r.OwnerPersonID, r.ThreadID, r.Channel, r.Trigger, next.LastSignalKey, now, next.CooldownUntil, next.IntentChainDepth).Error; err != nil {
				return err
			}
			if _, err := (&JobStore{tx}).Enqueue(ctx, c.ConsolidationKind, raw, now); err != nil {
				return err
			}
			seen[r.Partition] = true
			if len(seen) == 2 {
				break
			}
		}
		return nil
	})
}
func finishSignal(tx *gorm.DB, x c.ConsolidationCommit) error {
	if x.Level != "l2" || !x.ExternalProgress() && x.Trigger != c.IntentTrigger {
		return nil
	}
	const update = `UPDATE cog_consolidation_trigger_state SET intent_chain_depth=CASE WHEN ? THEN 0 ELSE intent_chain_depth END,
 consecutive_noops=CASE WHEN ? THEN consecutive_noops+1 ELSE 0 END,updated_at=now() WHERE level='l2' AND trigger_kind='intent' AND ` + partitionFilter
	return tx.Exec(update, x.ExternalProgress(), !x.ExternalProgress() && x.Proposal.Noop, x.Scope, x.OwnerPersonID, x.ThreadID, x.Channel).Error
}
