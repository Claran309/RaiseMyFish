package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"gorm.io/gorm"
)

// 来源账号和受众账号分别校验，不能用另一已授权账号替代被撤权的来源。
const growthBound = ` EXISTS (SELECT 1 FROM person_channel_identity i
 WHERE i.channel=e.original_channel AND i.external_user_id=e.external_user_id
 AND i.version=e.binding_version AND i.person_id=e.person_id
 AND (e.scope NOT IN ('user_private','self') OR
 (e.scope='user_private' AND i.person_id=e.owner_person_id AND i.allow_private_channel)
 OR (e.scope='self' AND i.person_id='person:owner' AND i.allow_private_channel)))`

func (g *GrowthStore) RecordGrowthExperience(ctx context.Context, in c.ExperienceInput) error {
	if !in.Valid() {
		return c.ErrGrowthScopeViolation
	}
	return NewShadowStore(g.db).write(ctx, func(tx *gorm.DB) error {
		var now time.Time
		if err := tx.Raw("SELECT COALESCE(NULLIF(?, '')::timestamptz,rmf_now())", formatSimNow(SimNowFromContext(ctx))).Row().Scan(&now); err != nil {
			return err
		}
		if in.OccurredAt.After(now) {
			return errors.New("经历时间晚于当前时钟")
		}
		if err := recordExperienceTx(in.ExperienceEvent)(tx); err != nil {
			return err
		}
		var topic string
		var modality c.Modality
		if err := tx.Raw("SELECT topic_key,modality FROM cog_experience e WHERE id=? AND "+growthBound, in.ID).Row().Scan(&topic, &modality); err != nil {
			return err
		}
		if topic != "" {
			var same bool
			if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM episode_access_stats WHERE experience_id=?
 AND importance=?::real AND emotional_salience=?::real AND is_emotional_milestone=?)`, in.ID, float64(in.Importance)/10, in.EmotionalSalience, in.IsEmotionalMilestone).Row().Scan(&same); err != nil {
				return err
			}
			if !same || topic != in.TopicKey || modality != in.Modality {
				return c.ErrConflict
			}
			return nil
		}
		if err := shadowCAS(tx.Exec("UPDATE cog_experience SET topic_key=?,modality=? WHERE id=?", in.TopicKey, in.Modality, in.ID)); err != nil {
			return err
		}
		if err := tx.Exec(`INSERT INTO episode_access_stats(experience_id,owner_person_id,channel,thread_id,scope,importance,emotional_salience,is_emotional_milestone,last_accessed_at)
 VALUES(?,?,?,?,?,?,?,?,?)`, in.ID, in.OwnerPersonID, in.Channel, in.ThreadID, in.Scope, float64(in.Importance)/10, in.EmotionalSalience, in.IsEmotionalMilestone, in.OccurredAt).Error; err != nil {
			return err
		}
		_, err := scoreMemory(tx, in.ID, in.OccurredAt, now, false)
		return err
	})
}

// 调用方先锁定经历。旧经历按首次发生初始化，竞争者在下一条语句锁定并读取最新侧表。
func scoreMemory(tx *gorm.DB, id string, occurred, now time.Time, hit bool) (bool, error) {
	if err := tx.Exec(`INSERT INTO episode_access_stats(experience_id,owner_person_id,channel,thread_id,scope,storage_tier,last_accessed_at)
 SELECT id,owner_person_id,channel,thread_id,scope,storage_tier,occurred_at FROM cog_experience WHERE id=?
 ON CONFLICT(experience_id) DO NOTHING`, id).Error; err != nil {
		return false, err
	}
	var scope event.Scope
	var raw []byte
	var imp, emo float64
	var milestone bool
	var last time.Time
	if err := tx.Raw(`SELECT s.scope,s.daily_access_buckets,s.importance,s.emotional_salience,s.is_emotional_milestone,s.last_accessed_at
 FROM episode_access_stats s JOIN cog_experience e ON e.id=s.experience_id
 AND (s.scope,s.owner_person_id,s.channel,s.thread_id)=(e.scope,e.owner_person_id,e.channel,e.thread_id)
 WHERE e.id=? FOR UPDATE OF s`, id).Row().Scan(&scope, &raw, &imp, &emo, &milestone, &last); err != nil {
		return false, err
	}
	days := c.AccessDays{}
	if err := json.Unmarshal(raw, &days); err != nil {
		return false, err
	}
	if len(days) == 0 {
		days.Add(occurred)
	}
	increment := 0
	if hit {
		days.Add(now)
		increment = 1
		if now.After(last) {
			last = now
		}
	}
	if last.After(now) {
		now = last
	}
	a := c.SpacedActivation(now, scope, days, imp, emo, milestone)
	data, err := json.Marshal(days)
	if err != nil {
		return false, err
	}
	err = shadowCAS(tx.Exec(`UPDATE episode_access_stats SET daily_access_buckets=?::jsonb,
 usage_count=usage_count+?,last_accessed_at=GREATEST(last_accessed_at,?),
 current_activation=?,recall_prob=?,updated_at=? WHERE experience_id=?`,
		string(data), increment, last, a.Base, a.Recall, now, id))
	return a.Archive(now, occurred, milestone), err
}

func validMemoryAccess(a p.Access) bool {
	if a.Scope == c.GrowthScopeSelf {
		return a.OwnerPersonID == "" && a.Channel == "" && a.ThreadID == ""
	}
	return a.Valid() && a.Scope != event.ScopeSystem
}

const memoryPartition = ` e.status='active' AND e.scope=? AND e.owner_person_id=? AND e.channel=? AND e.thread_id=? AND ` + growthBound

func (g *GrowthStore) SearchHotExperiences(ctx context.Context, u p.Audience, a p.Access, embedding []float32, k int) ([]c.HotExperience, error) {
	if !validMemoryAccess(a) || k < 1 || k > c.MaxExperienceQueryLimit {
		return nil, c.ErrGrowthScopeViolation
	}
	vec, err := shadowVector(embedding)
	if err != nil {
		return nil, err
	}
	var hits []c.HotExperience
	err = WithScopedTx(ctx, g.db, u, func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL hnsw.iterative_scan = relaxed_order").Error; err != nil {
			return err
		}
		return tx.Raw(`WITH nearest AS MATERIALIZED (
 SELECT e.id,e.body,e.embedding <=> ?::vector AS distance FROM cog_experience e
 WHERE e.storage_tier='hot' AND e.embedding IS NOT NULL AND `+memoryPartition+`
 ORDER BY e.embedding <=> ?::vector LIMIT ?)
 SELECT * FROM nearest ORDER BY distance+0,id`, vec, a.Scope, a.OwnerPersonID, a.Channel, a.ThreadID, vec, k).Scan(&hits).Error
	})
	if err != nil {
		return nil, err
	}
	if len(hits) == 0 {
		return hits, nil
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.ID
	}
	if err = g.touchMemory(ctx, u, a, ids, false); err != nil {
		return nil, fmt.Errorf("复核经历命中失败: %w", err)
	}
	return hits, nil
}

func (g *GrowthStore) RewarmExperience(ctx context.Context, u p.Audience, a p.Access, id string) error {
	if !validMemoryAccess(a) {
		return c.ErrGrowthScopeViolation
	}
	if err := WithScopedTx(ctx, g.db, u, func(tx *gorm.DB) error {
		var ok int
		return tx.Raw("SELECT 1 FROM cog_experience e WHERE id=? AND storage_tier='cold_archive' AND "+memoryPartition, id, a.Scope, a.OwnerPersonID, a.Channel, a.ThreadID).Row().Scan(&ok)
	}); err != nil {
		return err
	}
	return g.touchMemory(ctx, u, a, []string{id}, true)
}

func (g *GrowthStore) touchMemory(ctx context.Context, u p.Audience, a p.Access, ids []string, rewarm bool) error {
	slices.Sort(ids)
	return WithGrowthTx(ctx, g.db, nil, func(tx *gorm.DB) error {
		sc, err := resolveScopedContext(tx, u)
		if err != nil {
			return err
		}
		switch a.Scope {
		case event.ScopeRoom:
			if sc.Channel != a.Channel || sc.ThreadID != a.ThreadID {
				return c.ErrGrowthScopeViolation
			}
		case c.GrowthScopeSelf:
			if !sc.PrivateVerified || sc.PersonID != p.OwnerID {
				return c.ErrGrowthScopeViolation
			}
		case event.ScopeUserPrivate:
			if !sc.PrivateVerified || sc.PersonID != a.OwnerPersonID {
				return c.ErrGrowthScopeViolation
			}
		}
		for _, id := range ids {
			suffix := " AND e.storage_tier='hot' FOR SHARE OF e"
			if rewarm {
				suffix = " AND e.storage_tier='cold_archive' FOR UPDATE OF e"
			}
			var occurred, now time.Time
			if err := tx.Raw("SELECT occurred_at,rmf_now() FROM cog_experience e WHERE id=? AND "+memoryPartition+suffix, id, a.Scope, a.OwnerPersonID, a.Channel, a.ThreadID).Row().Scan(&occurred, &now); err != nil {
				return err
			}
			if _, err := scoreMemory(tx, id, occurred, now, true); err != nil {
				return err
			}
			if rewarm {
				if err := moveMemory(tx, id, "hot"); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// DecayGrowthMemory 按稳定 ID 分页。空游标开始，返回不足 limit 行即本轮结束。
func (g *GrowthStore) DecayGrowthMemory(ctx context.Context, after string, limit int) ([]string, error) {
	if limit < 1 || limit > c.MaxExperienceQueryLimit {
		return nil, errors.New("维护批量超限")
	}
	var ids []string
	err := WithGrowthTx(ctx, g.db, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT e.id FROM cog_experience e WHERE e.id>? AND e.status='active' AND e.storage_tier='hot'
 AND e.scope IN ('public','room','user_private','self') AND e.occurred_at<=rmf_now() AND `+growthBound+`
 ORDER BY e.id LIMIT ? FOR UPDATE OF e`, after, limit).Scan(&ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			var occurred, now time.Time
			if err := tx.Raw("SELECT occurred_at,rmf_now() FROM cog_experience WHERE id=?", id).Row().Scan(&occurred, &now); err != nil {
				return err
			}
			archive, err := scoreMemory(tx, id, occurred, now, false)
			if err != nil {
				return err
			}
			if archive {
				if err := moveMemory(tx, id, "cold_archive"); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// RunDeterministicMaintenance 执行纯确定性记忆维护（分日 ACT-R 衰减、冷归档与温层汇总，零 LLM 调用）。
// 按传入的 consolidationScope 精确缩小扫描范围（global_self 仅扫公域/自经历，private_dm:<person> 仅扫该用户私聊，空值才扫全部分区），
// 避免多作用域降级时重复全库扫描。
func (g *GrowthStore) RunDeterministicMaintenance(ctx context.Context, ownerPersonID, consolidationScope string) error {
	const (
		batchSize  = 50
		maxBatches = 20
	)
	cursor := ""
	for i := 0; i < maxBatches; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		ids, err := g.decayGrowthMemoryScoped(ctx, ownerPersonID, consolidationScope, cursor, batchSize)
		if err != nil {
			return err
		}
		if len(ids) < batchSize {
			return nil
		}
		cursor = ids[len(ids)-1]
	}
	return nil
}

func (g *GrowthStore) decayGrowthMemoryScoped(ctx context.Context, ownerPersonID, consolidationScope, after string, limit int) ([]string, error) {
	if consolidationScope == "" {
		return g.DecayGrowthMemory(ctx, after, limit)
	}
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	if limit < 1 || limit > c.MaxExperienceQueryLimit {
		return nil, errors.New("维护批量超限")
	}
	var ids []string
	err = WithGrowthTx(ctx, g.db, nil, func(tx *gorm.DB) error {
		var q *gorm.DB
		if c.IsPrivateDMScope(canonScope) {
			q = tx.Raw(`SELECT e.id FROM cog_experience e WHERE e.id>? AND e.status='active' AND e.storage_tier='hot'
 AND e.scope='user_private' AND e.owner_person_id=? AND e.occurred_at<=rmf_now() AND `+growthBound+`
 ORDER BY e.id LIMIT ? FOR UPDATE OF e`, after, canonOwner, limit)
		} else {
			q = tx.Raw(`SELECT e.id FROM cog_experience e WHERE e.id>? AND e.status='active' AND e.storage_tier='hot'
 AND e.scope IN ('public','room','self') AND e.occurred_at<=rmf_now() AND `+growthBound+`
 ORDER BY e.id LIMIT ? FOR UPDATE OF e`, after, limit)
		}
		if err := q.Scan(&ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			var occurred, now time.Time
			if err := tx.Raw("SELECT occurred_at,rmf_now() FROM cog_experience WHERE id=?", id).Row().Scan(&occurred, &now); err != nil {
				return err
			}
			archive, err := scoreMemory(tx, id, occurred, now, false)
			if err != nil {
				return err
			}
			if archive {
				if err := moveMemory(tx, id, "cold_archive"); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

var (
	_ c.GrowthStore             = (*GrowthStore)(nil)
	_ c.GrowthTriggerFeed       = (*GrowthStore)(nil)
	_ c.GrowthMaintenanceRunner = (*GrowthStore)(nil)
)
