package postgres

import (
	"context"
	"database/sql"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	p "RaiseMyFish/internal/core/person"
	"gorm.io/gorm"
)

// moveMemory 在原件锁内切换层级。相同分区、主题、自然日共享一条摘要，
// 先通过唯一键串行化，再在新语句快照中汇总，避免多个维护者覆盖来源。
func moveMemory(tx *gorm.DB, id, tier string) error {
	if err := shadowCAS(tx.Exec("UPDATE cog_experience SET storage_tier=? WHERE id=?", tier, id)); err != nil {
		return err
	}
	if err := shadowCAS(tx.Exec("UPDATE episode_access_stats SET storage_tier=? WHERE experience_id=?", tier, id)); err != nil {
		return err
	}
	var key string
	if err := tx.Raw(`WITH bucket AS (
 SELECT owner_person_id,channel,thread_id,scope,coalesce(nullif(topic_key,''),source_type) AS topic,
 date_trunc('day',occurred_at,'Asia/Shanghai') AS start_at FROM cog_experience WHERE id=?
 )
 INSERT INTO episodic_rollups(id,owner_person_id,channel,thread_id,scope,topic_key,window_start,window_end,summary_text)
 SELECT 'growth:'||encode(sha256(convert_to(jsonb_build_array(owner_person_id,channel,thread_id,scope,topic,
 extract(epoch from start_at))::text,'UTF8')),'hex'),owner_person_id,channel,thread_id,scope,topic,start_at,start_at+interval '24 hours',topic
 FROM bucket ON CONFLICT(id) DO UPDATE SET updated_at=rmf_now() RETURNING id`, id).Row().Scan(&key); err != nil {
		return err
	}
	if err := tx.Exec(`WITH sources AS (
 SELECT e.id,e.body,e.source_seq,e.occurred_at,row_number() OVER(ORDER BY e.occurred_at,e.source_seq) AS n
 FROM episodic_rollups r JOIN cog_experience e
 ON (e.owner_person_id,e.channel,e.thread_id,e.scope)=(r.owner_person_id,r.channel,r.thread_id,r.scope)
 AND e.occurred_at>=r.window_start AND e.occurred_at<r.window_end
 AND coalesce(nullif(e.topic_key,''),e.source_type)=r.topic_key
 WHERE r.id=? AND e.status='active' AND e.storage_tier='cold_archive' AND `+growthBound+`
 ), summary AS (
 SELECT coalesce(array_agg(id ORDER BY n),'{}'::text[]) AS ids,
 count(*)::text||' 条经历 '||coalesce(string_agg(left(body,80),' / ' ORDER BY n) FILTER (WHERE n<=3),'') AS brief FROM sources
 )
 UPDATE episodic_rollups SET source_experience_ids=summary.ids,summary_text=summary.brief,updated_at=rmf_now()
 FROM summary WHERE id=?`, key, key).Error; err != nil {
		return err
	}
	return tx.Exec("DELETE FROM episodic_rollups WHERE id=? AND cardinality(source_experience_ids)=0", key).Error
}

// FetchIntentSignals 是内部只读投影。使用单条语句的快照，禁止向受众直接转发。
func (g *GrowthStore) FetchIntentSignals(ctx context.Context, ownerPersonID string, now time.Time) ([]c.IntentSignal, error) {
	if ownerPersonID != p.OwnerID {
		return nil, c.ErrGrowthScopeViolation
	}
	var out []c.IntentSignal
	err := WithSystemTxOptions(ctx, g.db, ScopedTxOptions{TxOpts: &sql.TxOptions{ReadOnly: true}}, func(tx *gorm.DB) error {
		if now.IsZero() {
			if err := tx.Raw("SELECT rmf_now()").Row().Scan(&now); err != nil {
				return err
			}
		}
		return tx.Raw(`WITH params AS (SELECT ?::text AS principal, ?::timestamptz AS at_time),
 ledger AS (
 SELECT l.* FROM persona_ledger l CROSS JOIN params p
 WHERE l.scope='self' AND l.owner_person_id IN ('',p.principal) AND l.status='active'
 AND l.created_at<=p.at_time AND l.updated_at<=p.at_time
 ), signals AS (
 SELECT 'commitment' AS kind,'cog_commitment' AS source_table,k.id AS source_id,k.action_summary AS detail
 FROM cog_commitment k JOIN cog_experience e ON e.id=k.source_experience_id
 AND (e.scope,e.owner_person_id,e.channel,e.thread_id)=(k.scope,k.owner_person_id,k.channel,k.thread_id)
 AND (e.original_channel,e.external_user_id,e.binding_version,e.person_id)=(k.original_channel,k.external_user_id,k.binding_version,k.person_id)
 CROSS JOIN params p
 WHERE k.person_id=p.principal AND k.status IN ('active','proposed') AND k.superseded_by IS NULL
 AND k.created_at<=p.at_time AND e.status='active' AND e.occurred_at<=p.at_time
 AND k.scope IN ('public','room','user_private') AND `+growthBound+`
 UNION ALL
 SELECT 'curiosity','persona_ledger',l.id,l.statement FROM ledger l CROSS JOIN params p
 WHERE l.layer='L2_PREF' AND l.confidence>=0.8 AND l.curiosity_valence>0
 AND coalesce(l.last_acted_at,l.created_at)<p.at_time-interval '168 hours'
 UNION ALL
 SELECT 'unshared','cog_experience',e.id,e.body FROM cog_experience e
 JOIN episode_access_stats s ON s.experience_id=e.id AND s.scope=e.scope AND s.owner_person_id=e.owner_person_id
 CROSS JOIN params p
 WHERE e.scope='self' AND e.owner_person_id='' AND e.person_id=p.principal AND e.status='active' AND e.shared_at IS NULL
 AND s.importance>=0.6 AND e.occurred_at BETWEEN p.at_time-interval '168 hours' AND p.at_time AND `+growthBound+`
 UNION ALL
 SELECT 'state','persona_ledger',id,canonical_key||' '||statement FROM ledger
 WHERE layer='L5_STATE' AND canonical_key IN ('energy','mood')
 UNION ALL
 SELECT 'state','self_state',s.id,jsonb_build_object('energy',energy,'mood',mood)::text
 FROM self_state s CROSS JOIN params p WHERE s.id='self' AND s.updated_at<=p.at_time
 AND NOT EXISTS (SELECT 1 FROM ledger WHERE layer='L5_STATE' AND canonical_key IN ('energy','mood'))
 )
 SELECT * FROM signals ORDER BY kind,source_table,source_id`, ownerPersonID, now.UTC()).Scan(&out).Error
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
