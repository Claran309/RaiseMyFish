package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
)

const promiseFields = originFields + `x.debtor,x.creditor,x.action_summary,x.capability_tag,x.idempotency_key,x.delivery_thread,x.due_at,x.remind_at,x.lease_locked_until,x.initially_proposed,
 (SELECT source_event_id FROM cog_experience WHERE id=x.source_experience_id)`
const promiseQuery = "SELECT " + promiseFields + " FROM cog_commitment x "

func readPromises(tx *gorm.DB, query string, args ...any) ([]c.Commitment, error) {
	rows, err := tx.Raw(query, args...).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []c.Commitment
	for rows.Next() {
		var v c.Commitment
		var due, rem, lease sql.NullTime
		err = rows.Scan(append(originDest(&v.Origin, &v.ID, &v.Status), &v.Debtor, &v.Creditor, &v.ActionSummary, &v.CapabilityTag, &v.IdempotencyKey, &v.DeliveryThread, &due, &rem, &lease, &v.Proposed, &v.SourceEventID)...)
		if err != nil {
			return nil, err
		}
		v.Final = true
		v.DueAt = due.Time.UTC()
		v.RemindAt = rem.Time.UTC()
		v.LeaseLockedUntil = lease.Time.UTC()
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *ShadowStore) PutCommitment(ctx context.Context, in c.CommitmentInput) (c.Commitment, error) {
	v, err := in.NewCommitment()
	if err != nil {
		return c.Commitment{}, err
	}
	err = s.write(ctx, func(tx *gorm.DB) error {
		source, err := checkOrigin(tx, in.Origin)
		if err != nil {
			return err
		}
		if in.Scope == event.ScopeUserPrivate {
			a, err := identity(tx, in.Original)
			if err != nil {
				return err
			}
			if !a.AllowPrivateChannel {
				return c.ErrConflict
			}
		}
		v.SourceEventID = source.SourceEventID
		old, err := readPromises(tx, promiseQuery+" WHERE x.idempotency_key=?", v.IdempotencyKey)
		if err != nil {
			return err
		}
		if len(old) > 0 {
			if old[0].CommitmentInput != v.CommitmentInput {
				return c.ErrConflict
			}
			v = old[0]
			return nil
		}
		m := columns(v.Origin, v.ID, v.Status)
		m["debtor"] = v.Debtor
		m["creditor"] = v.Creditor
		m["action_summary"] = v.ActionSummary
		m["capability_tag"] = v.CapabilityTag
		m["idempotency_key"] = v.IdempotencyKey
		m["delivery_thread"] = v.DeliveryThread
		m["initially_proposed"] = v.Proposed
		if !v.DueAt.IsZero() {
			m["due_at"] = v.DueAt
		}
		if !v.RemindAt.IsZero() {
			m["remind_at"] = v.RemindAt
		}
		return tx.Table("cog_commitment").Create(m).Error
	})
	if err != nil {
		return c.Commitment{}, err
	}
	return v, nil
}
func (s *ShadowStore) Transition(ctx context.Context, o c.Origin, id, from, to string) error {
	if !c.CanTransition(from, to) {
		return c.ErrConflict
	}
	return s.write(ctx, func(tx *gorm.DB) error {
		if _, err := checkOrigin(tx, o); err != nil {
			return err
		}
		return shadowCAS(tx.Exec("UPDATE cog_commitment SET status=? WHERE id=? AND status=? AND source_experience_id=? AND binding_version=? AND person_id=?", to, id, from, o.SourceExperienceID, o.BindingVersion, o.PersonID))
	})
}
func (s *ShadowStore) ClaimReminders(ctx context.Context, limit int) ([]c.Commitment, error) {
	const query = `WITH due AS (SELECT x.id FROM cog_commitment x ` + sourceJoin + ` WHERE d.status='active' AND (x.scope IN ('public','room') OR
 (x.scope='user_private' AND x.owner_person_id=a.person_id AND a.allow_private_channel))
 AND x.status='active' AND x.remind_at<=now() AND (x.lease_locked_until IS NULL OR x.lease_locked_until<now())
 ORDER BY x.remind_at,x.id LIMIT ? FOR UPDATE OF x SKIP LOCKED),
 claimed AS (UPDATE cog_commitment x SET lease_locked_until=now()+interval '2 minutes' FROM due WHERE x.id=due.id RETURNING x.*)
 SELECT ` + promiseFields + ` FROM claimed x ORDER BY x.remind_at,x.id`
	var out []c.Commitment
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		var err error
		out, err = readPromises(tx, query, max(0, limit))
		return err
	})
	return out, err
}

// LISTEN 独占一条连接，退出时丢弃物理连接，避免通知状态泄入连接池。
func (s *ShadowStore) ListenReminders(ctx context.Context, wake func()) error {
	pool, err := s.db.DB()
	if err != nil {
		return err
	}
	if pool.Stats().MaxOpenConnections == 1 {
		return errors.New("单连接池仅支持轮询")
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	var cause error
	err = conn.Raw(func(raw any) error {
		pg, ok := raw.(*stdlib.Conn)
		if !ok {
			return errors.New("监听需要 pgx")
		}
		q, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, cause = pg.Conn().Exec(q, "LISTEN cog_commitment_wake")
		cancel()
		for cause == nil {
			wake()
			_, cause = pg.Conn().WaitForNotification(ctx)
		}
		return driver.ErrBadConn
	})
	if cause != nil {
		return cause
	}
	return err
}
