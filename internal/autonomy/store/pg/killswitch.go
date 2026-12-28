package pg

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

const killSwitchSelectCols = `
	id, switch_scope, owner_person_id, world_id, scope, active, reason,
	updated_by, activated_at, created_at, updated_at`

func scanKillSwitch(row interface{ Scan(...any) error }) (KillSwitch, error) {
	var (
		ks          KillSwitch
		activatedAt sql.NullTime
	)
	err := row.Scan(
		&ks.ID, &ks.SwitchScope, &ks.OwnerPersonID, &ks.WorldID, &ks.Scope, &ks.Active,
		&ks.Reason, &ks.UpdatedBy, &activatedAt, &ks.CreatedAt, &ks.UpdatedAt,
	)
	if err != nil {
		return KillSwitch{}, err
	}
	ks.ActivatedAt = scanNullableTime(activatedAt)
	ks.CreatedAt = ks.CreatedAt.UTC()
	ks.UpdatedAt = ks.UpdatedAt.UTC()
	return ks, nil
}

// CheckKillSwitch 在 companion_app + FORCE RLS 只读事务内查询对指定 (owner, world) 生效的三级急停状态。
func (s *Store) CheckKillSwitch(ctx context.Context, ownerPersonID, worldID string) (KillSwitchState, error) {
	owner, err := validateOwnerPersonID(ownerPersonID)
	if err != nil {
		return KillSwitchState{}, err
	}
	var out KillSwitchState
	err = s.withTenantReadTx(ctx, owner, func(tx *gorm.DB) error {
		state, err := checkActiveKillSwitchTx(tx, owner, worldID)
		if err != nil {
			return err
		}
		out = state
		return nil
	})
	if err != nil {
		return KillSwitchState{}, err
	}
	return out, nil
}

// SetOwnerKillSwitch 以 companion_app 在 FORCE RLS 内更新角色级（owner）急停开关；
// 启用时同事务递增受影响活跃会话的 fencing_token、迁至 killed_switch 并广播 NOTIFY。
func (s *Store) SetOwnerKillSwitch(ctx context.Context, params SetOwnerKillSwitchParams) (KillSwitch, int64, error) {
	owner, err := validateOwnerPersonID(params.OwnerPersonID)
	if err != nil {
		return KillSwitch{}, 0, err
	}
	reason := strings.TrimSpace(params.Reason)
	updatedBy := strings.TrimSpace(params.UpdatedBy)
	if updatedBy == "" {
		updatedBy = owner
	}
	ksID := "owner:" + owner

	var (
		out      KillSwitch
		affected int64
	)
	err = s.withTenantWriteTx(ctx, owner, func(tx *gorm.DB) error {
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		var activatedAt any
		if params.Active {
			activatedAt = now
		}
		ks, err := scanKillSwitch(tx.Raw(`
			INSERT INTO autonomous_kill_switches (
				id, switch_scope, owner_person_id, world_id, scope,
				active, reason, updated_by, activated_at, created_at, updated_at
			) VALUES (
				?, 'owner', ?, '', 'self',
				?, ?, ?, ?, ?, ?
			)
			ON CONFLICT (switch_scope, owner_person_id, world_id) DO UPDATE
			SET active = EXCLUDED.active,
			    reason = EXCLUDED.reason,
			    updated_by = EXCLUDED.updated_by,
			    activated_at = CASE WHEN EXCLUDED.active THEN EXCLUDED.activated_at ELSE NULL END,
			    updated_at = EXCLUDED.updated_at
			RETURNING `+killSwitchSelectCols,
			ksID, owner, params.Active, reason, updatedBy, activatedAt, now, now,
		).Row())
		if err != nil {
			return fmt.Errorf("更新角色级急停开关失败: %w", err)
		}
		out = ks

		if params.Active {
			res := tx.Exec(`
				UPDATE autonomous_sessions
				SET status = 'killed_switch',
				    lease_owner = '',
				    lease_until = NULL,
				    fencing_token = nextval('autonomous_fence_seq'),
				    last_error = CASE WHEN ? <> '' THEN ? ELSE 'owner_kill_switch' END,
				    completed_at = ?,
				    updated_at = ?
				WHERE owner_person_id = ?
				  AND status IN ('queued','leased_running', 'preempting','paused_handoff')`,
				reason, reason, now, now, owner,
			)
			if res.Error != nil {
				return fmt.Errorf("递增急停会话围栏令牌失败: %w", res.Error)
			}
			affected = res.RowsAffected

			if err := tx.Exec("SELECT pg_notify('autonomous_kill_switch', ?)", "owner:"+owner).Error; err != nil {
				return fmt.Errorf("广播角色级急停通知失败: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return KillSwitch{}, 0, err
	}
	return out, affected, nil
}
