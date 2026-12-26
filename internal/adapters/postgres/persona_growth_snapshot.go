package postgres

import (
	"context"
	"encoding/json"
	"strings"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/id"
)

// 仅冻结有效版本，历史行继续占用版本号，回退后新分支不会复用旧号。
type personaVersion struct {
	ID        string
	Version   int
	Status    string
	Conflicts []string
}

func (p personaPartition) clearCurrent(tx *gorm.DB, current string) error {
	return personaCAS(tx.Exec(`UPDATE persona_snapshots SET is_current=false WHERE snapshot_id=? AND is_current AND `+personaPartitionSQL, current, p.scope, p.owner))
}

func (p personaPartition) snapshot(tx *gorm.DB, parent string, ledger []c.PersonaLedgerEntry) (string, error) {
	if parent != "" {
		if err := p.clearCurrent(tx, parent); err != nil {
			return "", err
		}
	}
	ids := []string{}
	versions := []personaVersion{}
	for _, e := range ledger {
		if !livePersona(e.Status) {
			continue
		}
		ids = append(ids, e.ID)
		versions = append(versions, personaVersion{e.ID, e.Version, e.Status, e.ConflictEvidenceIDs})
	}
	data, err := json.Marshal(versions)
	if err != nil {
		return "", err
	}
	block, hash := c.RenderPersona(ledger)
	key := id.New("ps")
	return key, tx.Exec(`INSERT INTO persona_snapshots(snapshot_id,parent_snapshot_id,scope,owner_person_id,
 rendered_static_block,content_sha256,ledger_ids,ledger_state,is_current)
 VALUES(?,NULLIF(?,''),?,?,?,?,?::text[],?::jsonb,true)`, key, parent, p.scope, p.owner, block, hash, pgTextArray(ids), string(data)).Error
}

// 操作与 Phase 2 按相同顺序锁租约及分区，使已经开始推理的旧持有者失效。
func (g *GrowthStore) personaOperation(ctx context.Context, owner, scope string, fn func(*gorm.DB, personaPartition) error) error {
	owner, scope, err := c.CanonicalizePhase2Scope(owner, scope)
	if err != nil {
		return err
	}
	return WithSystemTxOptions(ctx, g.db, ScopedTxOptions{SimNow: SimNowFromContext(ctx), Actor: "operator"}, func(tx *gorm.DB) error {
		if err := tx.Exec(`UPDATE growth_consolidation_leases SET status='idle',fencing_token=fencing_token+1,
 ownership_token='',lease_until=NULL,updated_at=rmf_now()
 WHERE owner_person_id=? AND consolidation_scope=? AND status='running'`, owner, scope).Error; err != nil {
			return err
		}
		p, err := lockPersona(tx, owner, scope)
		if err != nil {
			return err
		}
		return fn(tx, p)
	})
}

// RollbackPersonaSnapshot 仅允许从预期当前版本切到同分区直接父版本。
func (g *GrowthStore) RollbackPersonaSnapshot(ctx context.Context, owner, scope, expected string) error {
	return g.personaOperation(ctx, owner, scope, func(tx *gorm.DB, p personaPartition) error {
		current, err := p.current(tx)
		if err != nil {
			return err
		}
		if current == "" || current != expected {
			return c.ErrFencingTokenMismatch
		}
		var parent, block, hash string
		var raw []byte
		if err := tx.Raw(`SELECT snapshot_id,ledger_state,rendered_static_block,content_sha256
 FROM persona_snapshots WHERE snapshot_id=(SELECT parent_snapshot_id FROM persona_snapshots WHERE snapshot_id=?)
 AND NOT is_current AND `+personaPartitionSQL+` FOR UPDATE`, current, p.scope, p.owner).Row().Scan(&parent, &raw, &block, &hash); err != nil {
			return err
		}
		var versions []personaVersion
		if err := json.Unmarshal(raw, &versions); err != nil {
			return err
		}
		restore := map[string]personaVersion{}
		for _, v := range versions {
			restore[v.ID] = v
		}
		ledger, err := p.ledger(tx)
		if err != nil {
			return err
		}
		bans, err := p.bans(tx)
		if err != nil {
			return err
		}
		for i, e := range ledger {
			v, ok := restore[e.ID]
			if !ok {
				if !livePersona(e.Status) {
					continue
				}
				v.Status = "archived"
			} else {
				if v.Version != e.Version || !livePersona(v.Status) {
					return c.ErrGrowthInvalidPayload
				}
				for _, b := range bans {
					if b.Blocks(e) {
						return c.ErrGrowthInvalidPayload
					}
				}
				delete(restore, e.ID)
			}
			if e.Layer == c.LayerL0Core {
				if e.Status != v.Status {
					return c.ErrGrowthL0Immutable
				}
				continue
			}
			if err := setPersonaStatus(tx, e.ID, v.Status, v.Conflicts); err != nil {
				return err
			}
			ledger[i].Status = v.Status
		}
		rendered, digest := c.RenderPersona(ledger)
		if len(restore) != 0 || rendered != block || digest != hash {
			return c.ErrGrowthInvalidPayload
		}
		if err := p.clearCurrent(tx, current); err != nil {
			return err
		}
		return personaCAS(tx.Exec(`UPDATE persona_snapshots SET is_current=true WHERE snapshot_id=? AND NOT is_current AND `+personaPartitionSQL, parent, p.scope, p.owner))
	})
}

// TombstonePersona 由授权控制面调用。新根快照切断回退到已遗忘版本的路径。
func (g *GrowthStore) TombstonePersona(ctx context.Context, owner, scope, entryID, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return c.ErrGrowthInvalidPayload
	}
	return g.personaOperation(ctx, owner, scope, func(tx *gorm.DB, p personaPartition) error {
		ledger, err := p.ledger(tx)
		if err != nil {
			return err
		}
		var target c.PersonaLedgerEntry
		for _, e := range ledger {
			if e.ID == entryID {
				target = e
				break
			}
		}
		if target.ID == "" || target.Layer == c.LayerL0Core {
			return c.ErrGrowthInvalidPayload
		}
		b := c.PersonaBan{Key: c.PersonaKey(target.CanonicalKey), Statement: c.PersonaKey(target.Statement), Target: target.TargetPersonID}
		if err := tx.Exec(`INSERT INTO persona_tombstones(id,scope,owner_person_id,layer,canonical_key,statement_key,target_person_id,tombstone_reason)
 VALUES(?,?,?,?,?,?,?,?) ON CONFLICT ON CONSTRAINT uq_persona_tombstone_scope_key DO NOTHING`,
			id.New("pt"), p.scope, p.owner, target.Layer, b.Key, b.Statement, b.Target, reason).Error; err != nil {
			return err
		}
		for i, e := range ledger {
			if !livePersona(e.Status) || e.Layer == c.LayerL0Core || !b.Blocks(e) {
				continue
			}
			if err := setPersonaStatus(tx, e.ID, "rejected", e.ConflictEvidenceIDs); err != nil {
				return err
			}
			ledger[i].Status = "rejected"
		}
		current, err := p.current(tx)
		if err != nil {
			return err
		}
		if current != "" {
			if err := p.clearCurrent(tx, current); err != nil {
				return err
			}
		}
		_, err = p.snapshot(tx, "", ledger)
		return err
	})
}
