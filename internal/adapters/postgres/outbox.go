package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
)

var (
	_ event.Queue       = (*ShadowStore)(nil)
	_ event.DomainQueue = (*ShadowStore)(nil)
	_ event.SelfQueue   = (*ShadowStore)(nil)
)

// AppendQueued 是 V4 入口。事实与投递意图同事务提交，不改变既有 V2 Append 的行为。
func (s *EventStore) AppendQueued(ctx context.Context, owner string, input event.Event) (event.AppendResult, error) {
	var result event.AppendResult
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = (&EventStore{db: tx}).Append(ctx, input)
		if err != nil || !result.Inserted {
			return err
		}
		e := result.Event
		e.RawPayload = input.RawPayload
		return NewShadowStore(tx).Enqueue(ctx, owner, e)
	})
	if err != nil {
		return event.AppendResult{}, fmt.Errorf("四域事件入队失败: %w", err)
	}
	return result, nil
}

// Enqueue 同一分区先串行化。被折叠的行仍作为幂等凭据和审计事实保留。
func (s *ShadowStore) Enqueue(ctx context.Context, owner string, input event.Event) error {
	now := effectiveNow(ctx)
	e, err := input.Normalize(now)
	if err != nil {
		return err
	}
	if strings.TrimSpace(owner) == "" || len(e.ID) > 128 || e.OccurredAt.IsZero() {
		return errors.New("缺少事件归属、时间或事件标识过长")
	}
	raw := []byte("{}")
	if e.Scope == event.ScopeSystem && len(input.RawPayload) > 0 {
		raw = input.RawPayload
	}
	batch := event.NewBatch(e, now)
	partition, err := json.Marshal([]any{owner, e.Channel, e.ThreadID, e.Scope, e.ActorID, e.Domain, e.Kind,
		batch.Event.CoalesceKey, batch.Event.WindowSeconds, batch.Event.AfterSeconds})
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%x", sha256.Sum256(partition))
	return s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		fold := batch.Event.CoalesceKey != ""
		if fold {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", key).Error; err != nil {
				return err
			}
		}
		batch = event.NewBatch(e, effectiveNow(ctx))
		data, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		initStatus := "pending"
		initSelfStatus := "pending"
		if e.Domain == event.Conversation {
			initSelfStatus = "skipped"
		} else if event.IsContextOnlySelfKind(e.Kind) {
			// M3.5 默认 Context-Only 事件不进入 silence.Gate 发言消费队列，仅由 SelfExperienceIngestor 消费。
			initStatus = "done"
		}
		r := tx.Exec(`INSERT INTO event_outbox(id,domain,kind,scope,channel,owner_person_id,thread_id,severity,idempotency_key,
 raw_payload,public_summary,status,self_status,envelope,fold_key,available_at,occurred_at)
 VALUES(?,?,?,?,?,?,?,?,?,?::jsonb,?,?,?,?::jsonb,?,?,?) ON CONFLICT(idempotency_key) DO NOTHING`,
			e.ID, e.Domain, e.Kind, e.Scope, e.Channel, owner, e.ThreadID, e.Severity, e.DedupeKey, raw, e.PublicSummary,
			initStatus, initSelfStatus, data, key, batch.Due, e.OccurredAt)
		if r.Error != nil || r.RowsAffected == 0 {
			return r.Error
		}
		if fold {
			var prior struct {
				ID       string
				Envelope []byte
			}
			foldCond := "status='pending'"
			if e.Domain != event.Conversation {
				if event.IsContextOnlySelfKind(e.Kind) {
					foldCond = "self_status='pending'"
				} else {
					foldCond = "status='pending' AND self_status='pending'"
				}
			}
			if err := tx.Raw(`SELECT id,envelope FROM event_outbox WHERE fold_key=? AND `+foldCond+` AND NOT reconsider
 AND id<>? AND available_at>? ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, key, e.ID, batch.First).Scan(&prior).Error; err != nil {
				return err
			}
			if prior.ID != "" {
				var prev event.Batch
				if err := json.Unmarshal(prior.Envelope, &prev); err != nil {
					return err
				}
				if merged, ok := prev.Merge(batch); ok {
					data, err = json.Marshal(merged)
					if err != nil {
						return err
					}
					if err := tx.Exec(`UPDATE event_outbox SET envelope=?::jsonb,available_at=?,public_summary=?,severity=? WHERE id=?`, data, merged.Due, merged.Event.PublicSummary, merged.Event.Severity, prior.ID).Error; err != nil {
						return err
					}
					return tx.Exec("UPDATE event_outbox SET status='done',self_status='skipped' WHERE id=?", e.ID).Error
				}
			}
		}
		return tx.Exec("SELECT pg_notify('moyu_events',?)", e.ID).Error
	})
}

func (s *ShadowStore) Claim(ctx context.Context) (event.Delivery, error) {
	return s.ClaimDomains(ctx)
}

// ClaimDomains 按指定事件域集合认领一条到期 outbox 记录；未指定域时保持全量向后兼容。
func (s *ShadowStore) ClaimDomains(ctx context.Context, domains ...event.Domain) (event.Delivery, error) {
	// 每条死信单独提交，避免队首耗尽重试后把可领记录误报为空。
	// 限制连续清理数量，避免大量坏记录独占消费循环。
	for range 8 {
		if err := ctx.Err(); err != nil {
			return event.Delivery{}, err
		}
		d, err := s.claimOne(ctx, domains)
		if err != nil || d.Token != "" {
			return d, err
		}
	}
	return event.Delivery{}, event.ErrNotFound
}

func (s *ShadowStore) claimOne(ctx context.Context, domains []event.Domain) (event.Delivery, error) {
	var d event.Delivery
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		var row struct {
			ID            string
			Envelope      []byte
			OwnerPersonID string
			Reconsider    bool
			Attempts      int
		}
		// 锁定队首后在同一事务内记账，避免崩溃后重新领取时丢失次数。
		filter := ""
		var args []any
		if len(domains) > 0 {
			vals := make([]string, 0, len(domains))
			for _, dom := range domains {
				vals = append(vals, string(dom))
			}
			filter = "domain = ANY(?::text[]) AND "
			args = append(args, stringArray(vals))
		}
		if err := tx.Raw(`SELECT id,envelope,owner_person_id,reconsider,
 COALESCE((envelope->>'delivery_attempts')::int,0) AS attempts
 FROM event_outbox WHERE `+filter+`((status='pending' AND available_at<=rmf_now())
 OR (status='processing' AND lease_until<=rmf_now()))
 ORDER BY available_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, args...).Scan(&row).Error; err != nil {
			return err
		}
		if row.ID == "" {
			return event.ErrNotFound
		}
		var b event.Batch
		decodeErr := json.Unmarshal(row.Envelope, &b)
		e, err := b.Event.Normalize(effectiveNow(ctx))
		if row.Attempts >= event.MaxDeliveryAttempts || decodeErr != nil || err != nil || e.ID != row.ID {
			return tx.Exec("UPDATE event_outbox SET status='dead',lease_until=NULL,lease_token=NULL WHERE id=?", row.ID).Error
		}
		token := id.New("lease")
		row.Attempts++
		if err := tx.Exec(`UPDATE event_outbox SET status='processing',lease_until=rmf_now()+interval '2 minutes',lease_token=?,
 envelope=jsonb_set(envelope,'{delivery_attempts}',to_jsonb(?::int)) WHERE id=?`, token, row.Attempts, row.ID).Error; err != nil {
			return err
		}
		d = event.Delivery{Event: e, Owner: row.OwnerPersonID, Token: token, Reconsider: row.Reconsider, Attempts: row.Attempts}
		return nil
	})
	return d, err
}

// ClaimSelf 专供 SelfExperienceIngestor 认领非对话域（system/account/environment）到期记录，
// 独立使用 self_status/self_lease_* 列，绝不抢占或修改 silence.Gate 的 conversation 消费状态。
func (s *ShadowStore) ClaimSelf(ctx context.Context) (event.Delivery, error) {
	var d event.Delivery
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		var row struct {
			Envelope      []byte
			OwnerPersonID string
		}
		token := id.New("selflease")
		if err := tx.Raw(`WITH head AS (
 SELECT id FROM event_outbox
 WHERE domain IN ('system', 'account', 'environment')
   AND ((self_status='pending' AND available_at<=rmf_now())
     OR (self_status='processing' AND self_lease_until<=rmf_now()))
 ORDER BY available_at,id LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE event_outbox o SET self_status='processing',self_lease_until=rmf_now()+interval '2 minutes',self_lease_token=?
 FROM head WHERE o.id=head.id RETURNING envelope,owner_person_id`, token).Scan(&row).Error; err != nil {
			return err
		}
		if len(row.Envelope) == 0 {
			return event.ErrNotFound
		}
		var b event.Batch
		if err := json.Unmarshal(row.Envelope, &b); err != nil {
			return err
		}
		e, err := b.Event.Normalize(effectiveNow(ctx))
		if err != nil {
			return err
		}
		d = event.Delivery{Event: e, Owner: row.OwnerPersonID, Token: token}
		return nil
	})
	return d, err
}

// FinishSelf 确认 SelfExperienceIngestor 已完成处理，校验 self_lease_token 防止过期租约误确认。
func (s *ShadowStore) FinishSelf(ctx context.Context, d event.Delivery) error {
	return s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		r := tx.Exec(`UPDATE event_outbox SET self_status='done',self_lease_token=NULL,self_lease_until=NULL
 WHERE id=? AND self_status='processing' AND self_lease_token=? AND self_lease_until>rmf_now()`,
			d.Event.ID, d.Token)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected != 1 {
			return errors.New("自身感知消费租约失效")
		}
		return nil
	})
}

func (s *ShadowStore) Finish(ctx context.Context, d event.Delivery, again time.Time) error {
	return s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		status := "done"
		if d.Dead {
			status = "dead"
		}
		if !again.IsZero() {
			status = "pending"
		}
		r := tx.Exec(`UPDATE event_outbox SET status=?,lease_token=NULL,lease_until=NULL,
 available_at=CASE WHEN ? THEN ? ELSE available_at END,reconsider=reconsider OR ?
 WHERE id=? AND status='processing' AND lease_token=? AND lease_until>rmf_now() AND (NOT reconsider OR ?)`,
			status, !again.IsZero(), again, !again.IsZero(), d.Event.ID, d.Token, again.IsZero())
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected != 1 {
			return errors.New("租约失效或已复评")
		}
		return nil
	})
}

// Listen 使用独立连接，不在池内留下 LISTEN；通知只作唤醒信号。
func (s *ShadowStore) Listen(ctx context.Context, wake chan<- struct{}) error {
	pool, err := s.db.DB()
	if err != nil {
		return err
	}
	c, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	var cfg *pgx.ConnConfig
	err = c.Raw(func(raw any) error {
		cfg = raw.(*stdlib.Conn).Conn().Config().Copy()
		return nil
	})
	if closeErr := c.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(stop)
	}()
	if _, err = conn.Exec(ctx, "LISTEN moyu_events"); err != nil {
		return err
	}
	for {
		if _, err = conn.WaitForNotification(ctx); err != nil {
			return err
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (s *ShadowStore) NextDue(ctx context.Context) (time.Time, error) {
	return s.NextDueDomains(ctx)
}

// NextDueDomains 返回指定事件域的下次到期时间。
func (s *ShadowStore) NextDueDomains(ctx context.Context, domains ...event.Domain) (time.Time, error) {
	var next time.Time
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		if len(domains) == 0 {
			return tx.Raw("SELECT coalesce(min(available_at),rmf_now()+interval '5 seconds') FROM event_outbox WHERE status='pending'").Row().Scan(&next)
		}
		vals := make([]string, 0, len(domains))
		for _, dom := range domains {
			vals = append(vals, string(dom))
		}
		return tx.Raw("SELECT coalesce(min(available_at),rmf_now()+interval '5 seconds') FROM event_outbox WHERE status='pending' AND domain = ANY(?::text[])", stringArray(vals)).Row().Scan(&next)
	})
	return next, err
}

// NextDueSelf 返回非对话域（system/account/environment）在 self_status='pending' 下的下次到期时间。
func (s *ShadowStore) NextDueSelf(ctx context.Context) (time.Time, error) {
	var next time.Time
	err := s.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		return tx.Raw("SELECT coalesce(min(available_at),rmf_now()+interval '5 seconds') FROM event_outbox WHERE domain IN ('system','account','environment') AND self_status='pending'").Row().Scan(&next)
	})
	return next, err
}
