package postgres

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/core/silence"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
)

type GateAudit struct {
	mu      sync.RWMutex
	closed  bool
	queue   chan silence.Decision
	done    chan struct{}
	dropped atomic.Uint64
	err     error
	db      *gorm.DB
}

func NewGateAudit(db *gorm.DB) *GateAudit {
	return newGateAudit(context.Background(), db)
}

func newGateAudit(ctx context.Context, db *gorm.DB) *GateAudit {
	a := &GateAudit{
		queue: make(chan silence.Decision, 4096),
		done:  make(chan struct{}),
		db:    db,
	}
	go a.run(context.WithoutCancel(ctx))
	return a
}

// NewGateAudit 在 ShadowStore 所属连接池上创建批量门控审计器。
func (s *ShadowStore) NewGateAudit() *GateAudit { return NewGateAudit(s.db) }

// NewGateAuditWithContext 在 ShadowStore 所属连接池上创建继承上下文值且关闭刷盘不受取消打断的批量门控审计器。
func (s *ShadowStore) NewGateAuditWithContext(ctx context.Context) *GateAudit {
	return newGateAudit(ctx, s.db)
}

func (a *GateAudit) Record(d silence.Decision) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if !a.closed {
		select {
		case a.queue <- d:
			return true
		default:
		}
	}
	a.dropped.Add(1)
	return false
}

func (a *GateAudit) Dropped() uint64 { return a.dropped.Load() }

func (a *GateAudit) Close() error {
	a.mu.Lock()
	if !a.closed {
		a.closed = true
		close(a.queue)
	}
	a.mu.Unlock()
	<-a.done
	return a.err
}

func (a *GateAudit) run(baseCtx context.Context) {
	defer close(a.done)
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	batch := make([]silence.Decision, 0, 100)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := a.copy(baseCtx, batch); err != nil {
			if a.err == nil {
				a.err = err
			}
			a.dropped.Add(uint64(len(batch)))
		}
		batch = batch[:0]
	}
	for {
		select {
		case d, ok := <-a.queue:
			if !ok {
				flush()
				return
			}
			batch = append(batch, d)
			if len(batch) == 100 {
				flush()
			}
		case <-t.C:
			flush()
		}
	}
}

func (a *GateAudit) copy(baseCtx context.Context, batch []silence.Decision) error {
	ctx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()
	pool, err := a.db.DB()
	if err != nil {
		return err
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(driver any) error {
		c, ok := driver.(*stdlib.Conn)
		if !ok {
			return errors.New("审计需要 pgx 连接")
		}
		return pgx.BeginFunc(ctx, c.Conn(), func(tx pgx.Tx) error {
			// COPY FROM 不支持普通角色直接写入 RLS 表，使用事务私有暂存表。
			const fields = "event_id,domain,scope,channel,owner_person_id,thread_id,gate_stage,decision,silence_reason,utility_score,shadow_mode,latency_ms"
			if _, err := tx.Exec(ctx, `SELECT set_config('app.system_context','shadow_write',true);
 CREATE TEMP TABLE gate_batch ON COMMIT DROP AS SELECT `+fields+` FROM gate_decision_log WITH NO DATA`); err != nil {
				return err
			}
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"gate_batch"}, strings.Split(fields, ","), pgx.CopyFromSlice(len(batch), func(i int) ([]any, error) {
				d := batch[i]
				return []any{d.ID, string(d.Domain), string(d.Scope), string(d.Room.Channel), d.Owner, d.Room.Thread, d.Stage, d.Action, d.Reason, float32(d.Utility), d.Shadow, d.Latency.Milliseconds()}, nil
			}))
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "INSERT INTO gate_decision_log("+fields+") SELECT * FROM pg_temp.gate_batch")
			return err
		})
	})
}
