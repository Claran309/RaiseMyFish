package pg

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

const stepSelectCols = `
	id, owner_person_id, scope, session_id, step_seq, idempotency_key, fencing_token,
	affordance_id, verb, params_json::text, side_effect, status, source_uri,
	fidelity_level, evidence_digest, objective_facts_json::text, error_detail,
	started_at, finished_at, created_at, updated_at`

func scanStepAttempt(row interface{ Scan(...any) error }) (StepAttempt, error) {
	var (
		st         StepAttempt
		paramsText string
		factsText  string
		finishedAt sql.NullTime
	)
	err := row.Scan(
		&st.ID, &st.OwnerPersonID, &st.Scope, &st.SessionID, &st.StepSeq, &st.IdempotencyKey, &st.FencingToken,
		&st.AffordanceID, &st.Verb, &paramsText, &st.SideEffect, &st.Status, &st.SourceURI,
		&st.FidelityLevel, &st.EvidenceDigest, &factsText, &st.ErrorDetail,
		&st.StartedAt, &finishedAt, &st.CreatedAt, &st.UpdatedAt,
	)
	if err != nil {
		return StepAttempt{}, err
	}
	st.ParamsJSON = json.RawMessage(paramsText)
	st.ObjectiveFactsJSON = json.RawMessage(factsText)
	st.StartedAt = st.StartedAt.UTC()
	st.FinishedAt = scanNullableTime(finishedAt)
	st.CreatedAt = st.CreatedAt.UTC()
	st.UpdatedAt = st.UpdatedAt.UTC()
	return st, nil
}

// BeginStepAttempt 以幂等键写入 Flight Recorder 起跑记录（in_flight），
// 同事务强制校验会话围栏、租约未过期与三级急停；同围栏重复返回 created=false，安全接管未决步骤时返回 true，授权执行该步。
func (s *Store) BeginStepAttempt(ctx context.Context, params BeginStepAttemptParams) (StepAttempt, bool, error) {
	owner, err := validateOwnerPersonID(params.OwnerPersonID)
	if err != nil {
		return StepAttempt{}, false, err
	}
	sid := strings.TrimSpace(params.SessionID)
	affordanceID := strings.TrimSpace(params.AffordanceID)
	if sid == "" || params.StepSeq <= 0 || params.FencingToken <= 0 || affordanceID == "" {
		return StepAttempt{}, false, fmt.Errorf("%w: session_id、step_seq、fencing_token 与 affordance_id 必填", ErrInvalidArgument)
	}
	idemKey := strings.TrimSpace(params.IdempotencyKey)
	expectedKey := fmt.Sprintf("%s:step:%d", sid, params.StepSeq)
	if idemKey == "" {
		idemKey = expectedKey
	}
	if idemKey != expectedKey {
		return StepAttempt{}, false, ErrInvalidArgument
	}
	sideEffect := strings.TrimSpace(params.SideEffect)
	if sideEffect == "" {
		sideEffect = SideEffectNone
	}
	switch sideEffect {
	case SideEffectNone, SideEffectIdempotent, SideEffectNonIdempotent:
	default:
		return StepAttempt{}, false, fmt.Errorf("%w: 非法 side_effect %q", ErrInvalidArgument, sideEffect)
	}
	paramsJSON, err := normalizeJSONObject(params.ParamsJSON)
	if err != nil {
		return StepAttempt{}, false, err
	}
	stepID := strings.TrimSpace(params.ID)
	if stepID == "" {
		stepID, err = generateID("astep")
		if err != nil {
			return StepAttempt{}, false, err
		}
	}

	var (
		out     StepAttempt
		created bool
	)
	err = s.withTenantWriteTx(ctx, owner, func(tx *gorm.DB) error {
		sess, err := lockSessionForUpdate(tx, owner, sid)
		if err != nil {
			return err
		}
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		if err := checkSessionLeaseGuard(sess, now, params.FencingToken, params.LeaseOwner, false); err != nil {
			return err
		}
		ks, err := checkActiveKillSwitchTx(tx, owner, sess.WorldID)
		if err != nil {
			return err
		}
		if ks.Active {
			return fmt.Errorf("%w: scope=%s reason=%s", ErrKillSwitchActive, ks.EffectiveScope, ks.Reason)
		}

		// 先按幂等键查重，确保重复重试零重复写入。
		existingRow := tx.Raw(
			"SELECT "+stepSelectCols+" FROM autonomous_step_attempts WHERE owner_person_id = ? AND idempotency_key = ?",
			owner, idemKey,
		).Row()
		existing, err := scanStepAttempt(existingRow)
		if err == nil {
			if existing.SessionID != sid || existing.AffordanceID != affordanceID || existing.SideEffect != sideEffect || existing.Verb != strings.TrimSpace(params.Verb) {
				return ErrInvalidArgument
			}
			var same bool
			if err := tx.Raw("SELECT ?::jsonb = ?::jsonb", string(existing.ParamsJSON), paramsJSON).Row().Scan(&same); err != nil {
				return err
			}
			if !same {
				return ErrInvalidArgument
			}
			// 只有可安全重试的未决动作可由新围栏继承同一记录。
			if existing.Status == StepStatusInFlight && existing.FencingToken != params.FencingToken && sideEffect != SideEffectNonIdempotent {
				if err := tx.Exec("UPDATE autonomous_step_attempts SET fencing_token=?, updated_at=? WHERE owner_person_id=? AND id=?", params.FencingToken, now, owner, existing.ID).Error; err != nil {
					return err
				}
				existing.FencingToken = params.FencingToken
				existing.UpdatedAt = now
				created = true
			} else {
				created = false
			}
			out = existing
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("查重 Flight Recorder 步骤失败: %w", err)
		}

		row := tx.Raw(`
			INSERT INTO autonomous_step_attempts (
				id, owner_person_id, scope, session_id, step_seq, idempotency_key,
				fencing_token, affordance_id, verb, params_json, side_effect, status,
				started_at, created_at, updated_at
			) VALUES (
				?, ?, 'self', ?, ?, ?,
				?, ?, ?, ?::jsonb, ?, 'in_flight',
				?, ?, ?
			)
			RETURNING `+stepSelectCols,
			stepID, owner, sid, params.StepSeq, idemKey,
			params.FencingToken, affordanceID, strings.TrimSpace(params.Verb), paramsJSON, sideEffect,
			now, now, now,
		).Row()
		inserted, err := scanStepAttempt(row)
		if err != nil {
			return fmt.Errorf("写入 Flight Recorder 步骤失败: %w", err)
		}
		out = inserted
		created = true
		return nil
	})
	if err != nil {
		return StepAttempt{}, false, err
	}
	return out, created, nil
}

// FinishStepAttempt 在校验会话租约与围栏令牌有效后写入不可变客观观测证据。
func (s *Store) FinishStepAttempt(ctx context.Context, params FinishStepAttemptParams) (StepAttempt, error) {
	owner, err := validateOwnerPersonID(params.OwnerPersonID)
	if err != nil {
		return StepAttempt{}, err
	}
	sid := strings.TrimSpace(params.SessionID)
	idemKey := strings.TrimSpace(params.IdempotencyKey)
	status := strings.TrimSpace(params.Status)
	if sid == "" || idemKey == "" || params.FencingToken <= 0 || status == "" {
		return StepAttempt{}, fmt.Errorf("%w: session_id、idempotency_key、fencing_token 与 status 必填", ErrInvalidArgument)
	}
	switch status {
	case StepStatusOK, StepStatusPartialDegraded, StepStatusRejected, StepStatusFailed, StepStatusInterruptedVerifyBeforeRetry:
	default:
		return StepAttempt{}, fmt.Errorf("%w: 非法步骤终态 %q", ErrInvalidArgument, status)
	}
	fidelity := strings.TrimSpace(params.FidelityLevel)
	if fidelity == "" {
		fidelity = FidelityMetadataOnly
	}
	switch fidelity {
	case FidelityFullText, FidelityMetadataOnly, FidelityStateDelta:
	default:
		return StepAttempt{}, fmt.Errorf("%w: 非法 fidelity_level %q", ErrInvalidArgument, fidelity)
	}
	factsJSON, err := normalizeJSONArray(params.ObjectiveFactsJSON)
	if err != nil {
		return StepAttempt{}, err
	}

	var out StepAttempt
	err = s.withTenantWriteTx(ctx, owner, func(tx *gorm.DB) error {
		sess, err := lockSessionForUpdate(tx, owner, sid)
		if err != nil {
			return err
		}
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		if err := checkSessionLeaseGuard(sess, now, params.FencingToken, params.LeaseOwner, true); err != nil {
			return err
		}

		row := tx.Raw(`
			UPDATE autonomous_step_attempts
			SET status = ?,
			    source_uri = ?,
			    fidelity_level = ?,
			    evidence_digest = ?,
			    objective_facts_json = ?::jsonb,
			    error_detail = ?,
			    finished_at = ?,
			    updated_at = ?
			WHERE owner_person_id = ?
			  AND session_id = ?
			  AND idempotency_key = ?
			  AND fencing_token = ?
 AND status='in_flight'
 RETURNING `+stepSelectCols,
			status, strings.TrimSpace(params.SourceURI), fidelity,
			strings.TrimSpace(params.EvidenceDigest), factsJSON, strings.TrimSpace(params.ErrorDetail),
			now, now,
			owner, sid, idemKey, params.FencingToken,
		).Row()
		updated, err := scanStepAttempt(row)
		if errors.Is(err, sql.ErrNoRows) {
			// 相同回执允许重放，已确认的客观记录不可改写。
			prior, readErr := scanStepAttempt(tx.Raw("SELECT "+stepSelectCols+" FROM autonomous_step_attempts WHERE owner_person_id=? AND session_id=? AND idempotency_key=?", owner, sid, idemKey).Row())
			if errors.Is(readErr, sql.ErrNoRows) {
				return ErrNotFound
			}
			if readErr != nil {
				return fmt.Errorf("读取步骤回执: %w", readErr)
			}
			if prior.FencingToken != params.FencingToken {
				return ErrStaleFencingToken
			}
			var same bool
			if err := tx.Raw(`SELECT ?::jsonb = ?::jsonb`, string(prior.ObjectiveFactsJSON), factsJSON).Row().Scan(&same); err != nil {
				return fmt.Errorf("比对步骤事实: %w", err)
			}
			if !same || prior.Status != status || prior.FidelityLevel != fidelity || prior.SourceURI != strings.TrimSpace(params.SourceURI) || prior.EvidenceDigest != strings.TrimSpace(params.EvidenceDigest) || prior.ErrorDetail != strings.TrimSpace(params.ErrorDetail) {
				return ErrInvalidTransition
			}
			out = prior
			return nil
		}
		if err != nil {
			return fmt.Errorf("更新 Flight Recorder 步骤结果失败: %w", err)
		}

		if err := tx.Exec(`
			UPDATE autonomous_sessions
			SET step_seq = GREATEST(step_seq, ?),
			    updated_at = ?
			WHERE owner_person_id = ? AND id = ? AND fencing_token = ?`,
			updated.StepSeq, now, owner, sid, params.FencingToken,
		).Error; err != nil {
			return fmt.Errorf("推进会话步骤序号失败: %w", err)
		}
		out = updated
		return nil
	})
	if err != nil {
		return StepAttempt{}, err
	}
	return out, nil
}

// ListStepAttempts 按 step_seq 升序读取会话的全部 Flight Recorder 步骤记录。
func (s *Store) ListStepAttempts(ctx context.Context, ownerPersonID, sessionID string) ([]StepAttempt, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, fmt.Errorf("%w: session_id 不能为空", ErrInvalidArgument)
	}
	var out []StepAttempt
	err := s.withTenantReadTx(ctx, ownerPersonID, func(tx *gorm.DB) error {
		rows, err := tx.Raw(
			"SELECT "+stepSelectCols+" FROM autonomous_step_attempts WHERE owner_person_id = ? AND session_id = ? ORDER BY step_seq ASC, id ASC",
			strings.TrimSpace(ownerPersonID), sid,
		).Rows()
		if err != nil {
			return fmt.Errorf("查询 Flight Recorder 步骤列表失败: %w", err)
		}
		defer func() { _ = rows.Close() }()

		for rows.Next() {
			st, err := scanStepAttempt(rows)
			if err != nil {
				return fmt.Errorf("扫描 Flight Recorder 步骤失败: %w", err)
			}
			out = append(out, st)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
