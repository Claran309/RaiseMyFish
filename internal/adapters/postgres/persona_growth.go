package postgres

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
)

type personaPartition struct{ scope, owner string }

func lockPersona(tx *gorm.DB, owner, scope string) (personaPartition, error) {
	p := personaPartition{string(c.GrowthScopeSelf), ""}
	if c.IsPrivateDMScope(scope) {
		p = personaPartition{string(event.ScopeUserPrivate), owner}
	}
	return p, tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,0))`, "persona:"+scope).Error
}

const personaPartitionSQL = ` scope=? AND owner_person_id=? AND channel='' AND thread_id='' `

func (p personaPartition) ledger(tx *gorm.DB) ([]c.PersonaLedgerEntry, error) {
	rows, err := tx.Raw(`SELECT id,layer,canonical_key,target_person_id,statement,stance,confidence,curiosity_valence,status,
 version,last_acted_at,to_json(evidence_episode_ids),to_json(conflict_evidence_ids) FROM persona_ledger WHERE `+personaPartitionSQL+`
 ORDER BY layer,canonical_key,target_person_id,version FOR UPDATE`, p.scope, p.owner).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []c.PersonaLedgerEntry
	for rows.Next() {
		e := c.PersonaLedgerEntry{Scope: event.Scope(p.scope), OwnerPersonID: p.owner}
		var evidence, conflicts []byte
		if err := rows.Scan(&e.ID, &e.Layer, &e.CanonicalKey, &e.TargetPersonID, &e.Statement, &e.Stance, &e.Confidence, &e.CuriosityValence, &e.Status, &e.Version, &e.LastActedAt, &evidence, &conflicts); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(evidence, &e.EvidenceEpisodeIDs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(conflicts, &e.ConflictEvidenceIDs); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (p personaPartition) bans(tx *gorm.DB) ([]c.PersonaBan, error) {
	var out []c.PersonaBan
	err := tx.Raw(`SELECT canonical_key AS key,statement_key AS statement,target_person_id AS target
 FROM persona_tombstones WHERE `+personaPartitionSQL, p.scope, p.owner).Scan(&out).Error
	return out, err
}

const personaBindingSQL = ` FROM cog_experience x JOIN person_channel_identity i
 ON i.channel=x.original_channel AND i.external_user_id=x.external_user_id
 AND i.person_id=x.person_id AND i.version=x.binding_version
 WHERE x.status='active' AND x.occurred_at<=rmf_now()
 AND ((x.scope IN ('public','room') AND x.owner_person_id='')
 OR (x.scope='self' AND x.owner_person_id='' AND x.person_id='person:owner' AND i.allow_private_channel)
 OR (x.scope='user_private' AND i.allow_private_channel AND x.owner_person_id=x.person_id)) `

// 只读取来源元数据，锁定证据及绑定直到提交。重复入队不能把同一经历重算为独立窗口。
func loadPersonaEvidence(tx *gorm.DB, ctx *c.PersonaContext, p c.PersonaLedgerEntry, jobs []string) error {
	ids := append([]string{}, p.EvidenceEpisodeIDs...)
	if ctx.Previous != nil {
		ids = append(ids, ctx.Previous.ConflictEvidenceIDs...)
	}
	rows, err := tx.Raw(`SELECT x.id,x.owner_person_id,x.person_id,x.original_channel,x.thread_id,x.scope,
 x.source_type,x.authenticity,x.modality,x.occurred_at,j.window_start,j.window_end,j.id=ANY(?::text[])
 FROM growth_extraction_jobs j JOIN LATERAL (
 SELECT x.id,x.owner_person_id,x.person_id,x.original_channel,x.thread_id,x.scope,x.source_type,x.authenticity,x.modality,x.occurred_at `+personaBindingSQL+`
 AND x.id=ANY(?::text[]) AND x.id=ANY(j.source_experience_ids)
 AND (x.scope,x.channel,x.thread_id)=(j.scope,j.channel,j.thread_id)
 AND x.owner_person_id=j.owner_person_id
 AND x.occurred_at BETWEEN j.window_start AND j.window_end
 FOR SHARE OF x,i) x ON true
 WHERE j.status='consolidated' AND j.consolidation_scope=? AND j.owner_person_id=?
 AND j.source_experience_ids && ?::text[] AND j.window_end<=rmf_now()
 ORDER BY j.consolidated_at,j.id`, pgTextArray(jobs), pgTextArray(ids), ctx.ConsolidationScope, p.OwnerPersonID, pgTextArray(ids)).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	ctx.Evidence = map[string]c.PersonaEvidence{}
	var start time.Time
	for rows.Next() {
		var e c.PersonaEvidence
		if err := rows.Scan(&e.ID, &e.Owner, &e.Person, &e.Channel, &e.Thread, &e.Scope, &e.Source, &e.Authenticity, &e.Modality, &e.At, &e.Start, &e.End, &e.Current); err != nil {
			return err
		}
		if _, ok := ctx.Evidence[e.ID]; ok {
			continue
		}
		ctx.Evidence[e.ID] = e
		if start.IsZero() || e.At.Before(start) {
			start = e.At
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if p.Layer != c.LayerL1Trait || start.IsZero() {
		return nil
	}
	return tx.Raw(`SELECT count(DISTINCT ((x.occurred_at AT TIME ZONE 'Asia/Shanghai')::date,x.original_channel,x.thread_id))`+personaBindingSQL+`
 AND x.scope IN ('public','room','self') AND x.occurred_at >= date_trunc('day',?::timestamptz,'Asia/Shanghai')`, start).Row().Scan(&ctx.ActiveSessions)
}

func livePersona(status string) bool {
	return status == "active" || status == "contested" || status == "pending_approval" || status == "tentative"
}

func applyPersonaGrowth(tx *gorm.DB, owner, scope string, jobs []string, entries []c.PersonaLedgerEntry, written *int, skips *[]c.PersonaGateSkip) error {
	part, err := lockPersona(tx, owner, scope)
	if err != nil {
		return err
	}
	ledger, err := part.ledger(tx)
	if err != nil {
		return err
	}
	bans, err := part.bans(tx)
	if err != nil {
		return err
	}
	seen := map[[3]string]bool{}
	seenTargetID := map[string]bool{}
	explicitKeys := map[[3]string]bool{}
	explicitTargetIDs := map[string]bool{}
	for _, e := range entries {
		if k := c.PersonaKey(e.CanonicalKey); k != "" {
			explicitKeys[[3]string{string(e.Layer), k, e.TargetPersonID}] = true
		}
		if tid := strings.TrimSpace(e.TargetLedgerID); tid != "" {
			explicitTargetIDs[tid] = true
			if e.Layer == c.LayerL3Relation {
				for i := range ledger {
					old := ledger[i]
					if old.ID == tid && old.Layer == c.LayerL3Relation && old.Status == "active" &&
						old.TargetPersonID == e.TargetPersonID && old.Scope == e.Scope && old.OwnerPersonID == e.OwnerPersonID {
						explicitKeys[[3]string{string(old.Layer), c.PersonaKey(old.CanonicalKey), old.TargetPersonID}] = true
						break
					}
				}
			}
		}
	}
	var changes []c.PersonaChange
	type batchRelationRef struct {
		changeIdx     int
		batchEvidence []string
	}
	var batchRelations []batchRelationRef
	var skipped []c.PersonaGateSkip
	for _, p := range entries {
		batchEvidence := slices.Clone(p.EvidenceEpisodeIDs)
		ctx := c.PersonaContext{Owner: owner, ConsolidationScope: scope, Tombstones: bans}
		targetID := strings.TrimSpace(p.TargetLedgerID)
		if targetID != "" {
			if p.Layer != c.LayerL3Relation {
				return c.ErrGrowthScopeViolation
			}
			if seenTargetID[targetID] {
				return c.ErrGrowthInvalidPayload
			}
			var matched *c.PersonaLedgerEntry
			for i := range ledger {
				if ledger[i].ID == targetID {
					matched = &ledger[i]
					break
				}
			}
			// 目标行必须严格归属当前已锁分区、为活跃 L3_RELATION 且主体完全一致，杜绝跨域或伪造 target_ledger_id。
			if matched == nil || matched.Layer != c.LayerL3Relation || matched.Status != "active" ||
				matched.TargetPersonID != p.TargetPersonID || matched.Scope != p.Scope || matched.OwnerPersonID != p.OwnerPersonID {
				return c.ErrGrowthScopeViolation
			}
			seenTargetID[targetID] = true
			p.CanonicalKey = matched.CanonicalKey
			ctx.Previous = matched
		}
		key := c.PersonaKey(p.CanonicalKey)
		if ctx.Previous == nil && p.Layer == c.LayerL3Relation {
			hasExact := false
			for i := range ledger {
				old := ledger[i]
				if old.Layer == p.Layer && c.PersonaKey(old.CanonicalKey) == key && old.TargetPersonID == p.TargetPersonID {
					hasExact = true
					break
				}
			}
			if !hasExact {
				var simMatch *c.PersonaLedgerEntry
				simCount := 0
				for i := range ledger {
					old := ledger[i]
					if old.Layer != c.LayerL3Relation || old.Status != "active" || old.TargetPersonID != p.TargetPersonID {
						continue
					}
					if c.PersonaStatementVerySimilar(old.Statement, p.Statement) {
						simMatch = &ledger[i]
						simCount++
					}
				}
				if simCount == 1 && simMatch != nil {
					simKey := c.PersonaKey(simMatch.CanonicalKey)
					simTuple := [3]string{string(p.Layer), simKey, p.TargetPersonID}
					if !seen[simTuple] && !explicitKeys[simTuple] && !explicitTargetIDs[simMatch.ID] {
						p.CanonicalKey = simMatch.CanonicalKey
						key = simKey
						ctx.Previous = simMatch
					}
				}
			}
		}
		k := [3]string{string(p.Layer), key, p.TargetPersonID}
		if seen[k] {
			return c.ErrGrowthInvalidPayload
		}
		seen[k] = true
		p.Version = 1
		for i, old := range ledger {
			if old.Layer != p.Layer || c.PersonaKey(old.CanonicalKey) != key || old.TargetPersonID != p.TargetPersonID {
				continue
			}
			p.Version = max(p.Version, old.Version+1)
			if ctx.Previous == nil && livePersona(old.Status) {
				ctx.Previous = &ledger[i]
			}
		}
		if err := loadPersonaEvidence(tx, &ctx, p, jobs); err != nil {
			return err
		}
		change, err := c.DecidePersona(ctx, p)
		if err != nil {
			var deferred *c.PersonaGateDeferredError
			if errors.As(err, &deferred) {
				skipped = append(skipped, c.PersonaGateSkip{
					Layer:  deferred.Layer,
					Reason: deferred.Reason,
				})
				continue
			}
			return err
		}
		if change.Insert == nil && change.Update == nil {
			if change.SkipReason != "" {
				skipped = append(skipped, c.PersonaGateSkip{
					Layer:  p.Layer,
					Reason: change.SkipReason,
				})
			}
			continue
		}
		// 仅对已逐条通过 DecidePersona（含证据、权限、作用域与墓碑校验）的 L3_RELATION 执行同批去重归并。
		if p.Layer == c.LayerL3Relation && change.Insert != nil {
			merged := false
			for i := range batchRelations {
				ref := &batchRelations[i]
				existing := changes[ref.changeIdx]
				if existing.Insert == nil {
					continue
				}
				if !c.ShouldMergeBatchL3Relation(*existing.Insert, *change.Insert, ref.batchEvidence, batchEvidence) {
					continue
				}
				if combined, ok := c.MergeBatchL3RelationChange(existing, change); ok {
					changes[ref.changeIdx] = combined
					ref.batchEvidence = c.MergePersonaEvidenceIDs(ref.batchEvidence, batchEvidence)
					merged = true
					break
				}
			}
			if merged {
				continue
			}
			batchRelations = append(batchRelations, batchRelationRef{
				changeIdx:     len(changes),
				batchEvidence: batchEvidence,
			})
		}
		changes = append(changes, change)
	}
	*written = len(changes)
	if skips != nil {
		*skips = skipped
	}
	if len(changes) == 0 {
		return nil
	}
	parent, err := part.current(tx)
	if err != nil {
		return err
	}
	if parent == "" {
		parent, err = part.snapshot(tx, "", ledger)
		if err != nil {
			return err
		}
	}
	for _, change := range changes {
		if u := change.Update; u != nil {
			if err := setPersonaStatus(tx, u.ID, u.Status, u.ConflictEvidenceIDs); err != nil {
				return err
			}
		}
		if v := change.Insert; v != nil {
			if err := insertPersonaLedgerRow(tx, *v); err != nil {
				return err
			}
		}
	}
	ledger, err = part.ledger(tx)
	if err != nil {
		return err
	}
	for _, key := range c.ExcessPersonaHabits(ledger) {
		if err := setPersonaStatus(tx, key, "archived", nil); err != nil {
			return err
		}
		for i := range ledger {
			if ledger[i].ID == key {
				ledger[i].Status = "archived"
			}
		}
	}
	_, err = part.snapshot(tx, parent, ledger)
	return err
}

func setPersonaStatus(tx *gorm.DB, key, status string, conflicts []string) error {
	r := tx.Exec(`UPDATE persona_ledger SET status=?,conflict_evidence_ids=?::text[],updated_at=rmf_now()
 WHERE id=? AND layer<>'L0_CORE'`, status, pgTextArray(conflicts), key)
	return personaCAS(r)
}

func personaCAS(r *gorm.DB) error {
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected != 1 {
		return c.ErrFencingTokenMismatch
	}
	return nil
}

func (p personaPartition) current(tx *gorm.DB) (string, error) {
	var key string
	err := tx.Raw(`SELECT snapshot_id FROM persona_snapshots WHERE is_current AND `+personaPartitionSQL+` FOR UPDATE`, p.scope, p.owner).Row().Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return key, err
}
