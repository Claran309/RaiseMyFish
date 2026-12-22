package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/jobs"
	"RaiseMyFish/internal/runtime/shadowcog"
	"gorm.io/gorm"
)

// Shadow 仅从进程连接池创建，栅栏不得复用调用者事务。
func (s *EventStore) Shadow() *ShadowStore { return NewShadowStore(s.db) }

func (s *ShadowStore) SequenceOK(ctx context.Context) (bool, error) {
	const query = `SELECT seqcache=1 AND seqincrement>0 AND NOT seqcycle
 AND seqrelid='event_log_seq_seq'::regclass
 FROM pg_sequence WHERE seqrelid=pg_get_serial_sequence('event_log','seq')::regclass`
	var ok bool
	err := s.db.WithContext(ctx).Raw(query).Row().Scan(&ok)
	return ok, err
}

// 使用根连接池而非嵌套的 GORM savepoint，提交失败不返回可用栅栏。
func (s *ShadowStore) Fence(ctx context.Context) (uint64, error) {
	pool, ok := s.db.Statement.ConnPool.(*sql.DB)
	if !ok {
		return 0, errors.New("栅栏须独立连接池")
	}
	tx, err := pool.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var raw string
	if err = tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text").Scan(&raw); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return strconv.ParseUint(raw, 10, 64)
}

func (s *ShadowStore) XMin(ctx context.Context) (uint64, error) {
	pool, ok := s.db.Statement.ConnPool.(*sql.DB)
	if !ok {
		return 0, errors.New("禁止复用事务快照")
	}
	var raw string
	if err := pool.QueryRowContext(ctx, "SELECT pg_snapshot_xmin(pg_current_snapshot())::text").Scan(&raw); err != nil {
		return 0, err
	}
	return strconv.ParseUint(raw, 10, 64)
}

func pageRows(tx *gorm.DB, after, through int64, limit int) ([]shadowcog.Row, error) {
	const query = `WITH page AS MATERIALIZED (
 SELECT e.id,e.seq,coalesce(m.domain,'conversation') AS domain
 FROM event_log e LEFT JOIN event_metadata m ON m.event_id=e.id
 WHERE e.seq>? AND e.seq<=? ORDER BY e.seq LIMIT ?
 ), blockers AS (
 SELECT payload->>'source_event_id' AS source_id,bool_or(status='dead') AS dead,
 bool_or(status IN ('ready','running')) AS pending FROM job
 WHERE kind=? AND status IN ('ready','running','dead') GROUP BY 1)
 SELECT e.id,e.seq,(x.id IS NOT NULL OR e.domain<>'conversation') AS projected,t.source_event_id IS NOT NULL AS tombstone,
 coalesce(b.pending,false) AS pending,coalesce(b.dead,false) AS dead
 FROM page e LEFT JOIN cog_experience x ON x.source_event_id=e.id AND x.source_seq=e.seq
 LEFT JOIN cog_redaction_tombstone t ON t.source_event_id=e.id
 LEFT JOIN blockers b ON b.source_id=e.id ORDER BY e.seq`
	var rows []shadowcog.Row
	err := tx.Raw(query, after, through, limit, shadowcog.Kind).Scan(&rows).Error
	return rows, err
}

func (s *ShadowStore) Page(ctx context.Context, after, through int64, limit int) ([]shadowcog.Row, error) {
	var rows []shadowcog.Row
	err := s.withSystemTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB) error {
		var err error
		rows, err = pageRows(tx, after, through, limit)
		return err
	})
	return rows, err
}

func (s *ShadowStore) Source(ctx context.Context, id string) (event.Event, error) {
	return (&EventStore{s.db}).Get(ctx, id)
}

func (s *ShadowStore) Covered(ctx context.Context, e event.Event) (bool, error) {
	if e.Domain != "" && e.Domain != event.Conversation {
		return true, nil
	}
	const query = `SELECT EXISTS(SELECT 1 FROM cog_experience WHERE source_event_id=? AND source_seq=?)
 OR EXISTS(SELECT 1 FROM cog_redaction_tombstone WHERE source_event_id=?)
 OR EXISTS(SELECT 1 FROM event_metadata WHERE event_id=? AND domain<>'conversation')`
	var done bool
	err := s.withSystemTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB) error {
		return tx.Raw(query, e.ID, e.Seq, e.ID, e.ID).Row().Scan(&done)
	})
	return done, err
}

func (s *ShadowStore) Verified(ctx context.Context, e event.Event, id string) (bool, error) {
	const query = `SELECT EXISTS(SELECT 1 FROM action a JOIN receipt r ON a.id=r.action_id
 WHERE a.id=? AND a.status='acked' AND r.verified AND r.received_at=a.acked_at
 AND lower(trim(r.evidence))<>'dryrun' AND trim(r.platform_msg_id) NOT LIKE 'dry-%' AND a.channel=? AND a.thread_id=?
 AND a.actor_id=? AND a.addressee_id=? AND a.text=? AND a.acked_at=? AND a.reply_to_event_id=?)`
	var ok bool
	err := s.db.WithContext(ctx).Raw(query, id, e.Channel, e.ThreadID, e.ActorID, e.AddresseeID, e.Text, e.OccurredAt, e.ReplyTo).Row().Scan(&ok)
	return ok, err
}

// 影子和常规执行器分别领取，关闭影子时遗留任务保持原状。
type scopedQueue struct {
	*JobStore
	kind string
}

func (s *JobStore) Regular() jobs.Store  { return scopedQueue{s, ""} }
func (s *ShadowStore) Queue() jobs.Store { return scopedQueue{&JobStore{s.db}, shadowcog.Kind} }
func (s *ShadowStore) ConsolidationQueue() jobs.Store {
	return scopedQueue{&JobStore{s.db}, c.ConsolidationKind}
}

func (s scopedQueue) Claim(ctx context.Context, owner string, limit int, now time.Time) ([]jobs.Job, error) {
	if limit <= 0 {
		limit = 10
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	const query = `WITH picked AS (
 SELECT id FROM job WHERE ((?='' AND kind NOT IN (?,?)) OR (?<>'' AND kind=?)) AND
 ((status='ready' AND run_at<=?) OR (status='running' AND (lease_until IS NULL OR lease_until<=?)))
 ORDER BY CASE WHEN status='running' THEN coalesce(lease_until,run_at) ELSE run_at END,created_at,id
 LIMIT ? FOR UPDATE SKIP LOCKED)
 UPDATE job j SET status='running',attempts=attempts+1,generation=generation+1,
 lease_owner=?,lease_until=?,updated_at=? FROM picked WHERE j.id=picked.id RETURNING j.*`
	var rows []jobRow
	if err := s.db.WithContext(ctx).Raw(query, s.kind, shadowcog.Kind, c.ConsolidationKind, s.kind, s.kind, now, now, limit, owner, now.Add(jobs.DefaultLeaseDuration), now).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]jobs.Job, len(rows))
	for i := range rows {
		out[i] = rows[i].toDomain()
	}
	return out, nil
}

func (s *ShadowStore) Schedule(ctx context.Context, r shadowcog.Row) error {
	const query = `INSERT INTO job(id,kind,payload,status,attempts,run_at,created_at,updated_at)
 SELECT ?,?,jsonb_build_object('source_event_id',e.id,'source_seq',e.seq),'ready',0,?,?,?
 FROM event_log e WHERE e.id=? AND e.seq=?
 AND NOT EXISTS(SELECT 1 FROM event_metadata m WHERE m.event_id=e.id AND m.domain<>'conversation')
 AND NOT EXISTS(SELECT 1 FROM job WHERE kind=? AND payload->>'source_event_id'=e.id AND status IN ('ready','running','dead'))
 AND NOT EXISTS(SELECT 1 FROM cog_experience WHERE source_event_id=e.id AND source_seq=e.seq)
 AND NOT EXISTS(SELECT 1 FROM cog_redaction_tombstone WHERE source_event_id=e.id)`
	return s.write(ctx, func(tx *gorm.DB) error {
		now := time.Now().UTC()
		res := tx.Exec(query, newJobID(), shadowcog.Kind, now, now, now, r.ID, r.Seq, shadowcog.Kind)
		if res.Error != nil || res.RowsAffected == 1 {
			return res.Error
		}
		rows, err := pageRows(tx, r.Seq-1, r.Seq, 1)
		if err != nil {
			return err
		}
		if len(rows) == 1 && rows[0].ID == r.ID && (rows[0].Projected || rows[0].Tombstone || rows[0].Pending || rows[0].Dead) {
			return nil
		}
		return errors.New("缺少补偿持久化凭证")
	})
}

func (s *ShadowStore) RetryDead(ctx context.Context, seq int64, reason string) error {
	const retry = `UPDATE job j SET status='ready',attempts=0,run_at=?,updated_at=?,last_error=''
 FROM event_log e WHERE j.kind=? AND j.status='dead' AND e.seq=? AND j.payload->>'source_event_id'=e.id
 RETURNING j.id`
	const audit = `INSERT INTO audit_log(id,actor,action,subject,decision,detail,at)
 VALUES (?,'person:owner','shadow_dead_retry',?,'ready',jsonb_build_object('reason',?::text,'source_seq',?::bigint)::text,now())`
	return s.write(ctx, func(tx *gorm.DB) error {
		var key string
		now := time.Now().UTC()
		if err := tx.Raw(retry, now, now, shadowcog.Kind, seq).Row().Scan(&key); err != nil {
			return err
		}
		// Dead 的主键由任务 ID 决定，归档旧记录给下一次失败留出位置。
		if err := tx.Exec("UPDATE dead_letter SET id=?,replayed_at=now() WHERE id=? AND stage=?", "dlq-"+newJobID(), "dlq-"+key, shadowcog.Kind).Error; err != nil {
			return err
		}
		return tx.Exec(audit, newJobID(), key, reason, seq).Error
	})
}

func (s *ShadowStore) Views(ctx context.Context, u person.Audience, unit bool, limit int) ([]c.Projection, error) {
	const fields = `SELECT d.body,(SELECT jsonb_agg(jsonb_build_object('ID',experience_id,'BindingVersion',binding_version) ORDER BY ordinal)
 FROM cog_evidence_link WHERE is_unit=? AND target_id=d.id) AS refs FROM `
	const units = fields + "cog_unit d WHERE true" + visibleShadow + currentUnit + " ORDER BY d.valid_from DESC,d.id LIMIT ?"
	const episodes = fields + "cog_episode d WHERE true" + visibleShadow + " ORDER BY d.id LIMIT ?"
	query := episodes
	if unit {
		query = units
	}
	args := append([]any{unit}, audienceArgs(u)...)
	var rows []struct {
		Body string
		Refs []byte
	}
	if err := s.withSystemTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB) error {
		return tx.Raw(query, append(args, limit)...).Scan(&rows).Error
	}); err != nil {
		return nil, err
	}
	out := make([]c.Projection, len(rows))
	for i, r := range rows {
		out[i].Body = r.Body
		if err := json.Unmarshal(r.Refs, &out[i].EvidenceIDs); err != nil {
			return nil, err
		}
	}
	return out, nil
}
