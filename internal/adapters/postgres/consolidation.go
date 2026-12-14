package postgres

import (
	"context"
	"encoding/json"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/runtime/jobs"
	"gorm.io/gorm"
)

func lockJob(tx *gorm.DB, l c.Lease) error {
	var raw []byte
	err := tx.Raw(`SELECT payload FROM job WHERE id=? AND kind='shadow_cognition_consolidate' AND status='running' AND generation=? AND lease_owner=? AND lease_until>? FOR UPDATE`, l.JobID, l.Generation, l.Owner, time.Now().UTC()).Row().Scan(&raw)
	if err != nil {
		return err
	}
	if !l.Matches(raw) {
		return jobs.ErrLeaseLost
	}
	return nil
}
func finishJob(tx *gorm.DB, l c.Lease) error {
	now := time.Now().UTC()
	res := tx.Exec(`UPDATE job SET status='done',lease_owner='',lease_until=NULL,updated_at=? WHERE id=? AND kind='shadow_cognition_consolidate' AND status='running' AND lease_owner=? AND generation=? AND lease_until>?`, now, l.JobID, l.Owner, l.Generation, now)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return jobs.ErrLeaseLost
	}
	return nil
}
func (s *ShadowStore) Converge(ctx context.Context, l c.Lease) (bool, error) {
	var done bool
	err := s.write(ctx, func(tx *gorm.DB) error {
		var matches bool
		err := tx.Raw(`SELECT count(*)>0,coalesce(bool_and(level=? AND trigger_kind=? AND scope=? AND owner_person_id=? AND thread_id=? AND channel=?),false)
 FROM cog_consolidation_run WHERE run_id=? AND status IN ('committed','noop')`, l.Level, l.Trigger, l.Scope, l.OwnerPersonID, l.ThreadID, l.Channel, l.RunID).Row().Scan(&done, &matches)
		if err != nil {
			return err
		}
		if done {
			if !matches {
				return c.ErrConflict
			}
			var payload []byte
			var status string
			if err := tx.Raw("SELECT status,payload FROM job WHERE id=? AND generation=? AND kind='shadow_cognition_consolidate' FOR UPDATE", l.JobID, l.Generation).Row().Scan(&status, &payload); err != nil {
				return err
			}
			if !l.Matches(payload) {
				return jobs.ErrLeaseLost
			}
			if status == "done" {
				return nil
			}
			return finishJob(tx, l)
		}
		return lockJob(tx, l)
	})
	return done && err == nil, err
}
func insertAudit(tx *gorm.DB, a c.RunAudit) error {
	ids, err := json.Marshal(a.IDs)
	if err != nil {
		return err
	}
	ops, err := json.Marshal(a.Ops)
	if err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO cog_consolidation_run(run_id,attempt_id,job_id,job_generation,level,trigger_kind,scope,owner_person_id,thread_id,channel,
 from_seq,to_seq,cursor_version_before,status,error_code,input_evidence_ids,applied_ops,prompt_tokens,completion_tokens,estimated_cost_micros,duration_ms)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,ARRAY(SELECT jsonb_array_elements_text(?::jsonb)),?::jsonb,?,?,?,?)`,
		a.RunID, a.AttemptID, a.JobID, a.Generation, a.Level, a.Trigger, a.Scope, a.OwnerPersonID, a.ThreadID, a.Channel, a.From, a.To, a.Version, a.Status, a.ErrorCode, string(ids), string(ops), a.Usage.Prompt, a.Usage.Completion, a.Usage.Cost, a.DurationMS).Error
}
func (s *ShadowStore) AuditFailure(ctx context.Context, x c.ConsolidationCommit, code string) error {
	a, err := x.Audit(code, nil)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *gorm.DB) error {
		if err := lockJob(tx, x.Lease); err != nil {
			return err
		}
		return insertAudit(tx, a)
	})
}
func applyChange(tx *gorm.DB, ch c.Change, ids []string) error {
	u := ch.Value
	if ch.Op == "expire" {
		const expire = `UPDATE cog_unit SET status='expired',body='',embedding=NULL,version=version+1 WHERE id=? AND kind=? AND version=? AND status='active' AND governed=false AND ` + partitionFilter
		return shadowCAS(tx.Exec(expire, u.ID, u.Kind, u.Version, u.Scope, u.OwnerPersonID, u.ThreadID, u.Channel))
	}
	const protected = "SELECT EXISTS(SELECT 1 FROM cog_episode WHERE id=? AND governed AND NOT ? UNION ALL SELECT 1 FROM cog_unit WHERE id=? AND governed AND ?)"
	var blocked bool
	if err := tx.Raw(protected, u.ID, u.Kind != "", u.ID, u.Kind != "").Row().Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return c.ErrConflict
	}
	if err := upsertShadow(tx, u); err != nil {
		return err
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO cog_privacy_dependency(is_unit,target_id,experience_id)
 SELECT ?,?,jsonb_array_elements_text(?::jsonb) ON CONFLICT DO NOTHING`, u.Kind != "", u.ID, string(raw)).Error
}
func advanceCursor(tx *gorm.DB, a c.RunAudit) error {
	if err := tx.Exec("INSERT INTO cog_consolidation_cursor(scope,owner_person_id,thread_id,channel) VALUES(?,?,?,?) ON CONFLICT DO NOTHING", a.Scope, a.OwnerPersonID, a.ThreadID, a.Channel).Error; err != nil {
		return err
	}
	const guard = " AND " + partitionFilter + " AND ?<=coalesce((SELECT safe_seq FROM cog_shadow_watermark),0)"
	const l2 = `UPDATE cog_consolidation_cursor SET l2_watermark_seq=?,l2_version=l2_version+1,l2_last_run_at=now(),updated_at=now() WHERE l2_watermark_seq=? AND l2_version=?` + guard
	const l3 = `UPDATE cog_consolidation_cursor SET l3_watermark_seq=?,l3_version=l3_version+1,l3_last_run_at=now(),updated_at=now() WHERE l3_watermark_seq=? AND l3_version=?` + guard
	query := l2
	if a.Level == "l3" {
		query = l3
	}
	return shadowCAS(tx.Exec(query, a.To, a.From, a.Version, a.Scope, a.OwnerPersonID, a.ThreadID, a.Channel, a.To))
}
func (s *ShadowStore) CommitConsolidation(ctx context.Context, x c.ConsolidationCommit) (c.ConsolidationResult, error) {
	var result c.ConsolidationResult
	err := s.write(ctx, func(tx *gorm.DB) error {
		if err := lockJob(tx, x.Lease); err != nil {
			return err
		}
		snap, err := readSnapshot(tx, x.Request, x.Snapshot.Limits, &x.Snapshot.CoveredToSeq)
		if err != nil {
			return err
		}
		ops, err := x.Validate(snap)
		if err != nil {
			return err
		}
		a, err := x.Audit("", ops)
		if err != nil {
			return err
		}
		for _, ch := range x.Proposal.Changes {
			if err := applyChange(tx, ch, snap.Dependencies.Privacy); err != nil {
				return err
			}
		}
		if err := insertAudit(tx, a); err != nil {
			return err
		}
		if err := advanceCursor(tx, a); err != nil {
			return err
		}
		result = c.ConsolidationResult{Status: a.Status, ToSeq: a.To}
		if err := finishSignal(tx, x); err != nil {
			return err
		}
		return finishJob(tx, x.Lease)
	})
	if err != nil {
		return c.ConsolidationResult{}, err
	}
	return result, nil
}
func (s *ShadowStore) ConsolidationStatus(ctx context.Context) (c.ConsolidationStats, error) {
	var stats c.ConsolidationStats
	err := s.db.WithContext(ctx).Raw(`SELECT count(*) FILTER(WHERE status IN ('committed','noop')),count(*) FILTER(WHERE status NOT IN ('committed','noop')),
 (SELECT count(*) FROM cog_budget_reservation WHERE state IN ('reserved','in_flight')),
 (SELECT coalesce(sum(used_tokens),0) FROM cog_budget_ledger WHERE window_kind='daily') FROM cog_consolidation_run`).Row().Scan(&stats.Success, &stats.Failures, &stats.Pending, &stats.UsedTokens)
	return stats, err
}
