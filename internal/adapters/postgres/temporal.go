package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	p "RaiseMyFish/internal/core/person"
)

var _ c.TemporalStore = (*ShadowStore)(nil)

// 同一语句重验原经历、原账号及其绑定。派生字段不能自行扩大受众。
const sourceJoin = ` JOIN cog_experience d ON d.id=x.source_experience_id
 AND (d.person_id,d.original_channel,d.external_user_id,d.binding_version,d.scope,d.owner_person_id,d.channel,d.thread_id)=
 (x.person_id,x.original_channel,x.external_user_id,x.binding_version,x.scope,x.owner_person_id,x.channel,x.thread_id)
 JOIN person_channel_identity a ON a.channel=d.original_channel AND a.external_user_id=d.external_user_id
 AND a.person_id=d.person_id AND a.version=d.binding_version `
const audienceJoin = sourceJoin + ` WHERE d.person_id=? AND EXISTS(SELECT 1 FROM person_channel_identity r WHERE
 r.channel=? AND r.external_user_id=? AND r.person_id=d.person_id)` + visibleShadow

func temporalArgs(u p.Audience) []any {
	return append([]any{u.PersonID, u.Channel, u.ExternalUserID}, audienceArgs(u)...)
}

func checkOrigin(tx *gorm.DB, o c.Origin) (c.ExperienceEvent, error) {
	e, err := scanExperience(tx.Raw(experienceByID, o.SourceExperienceID).Row())
	if err != nil {
		return e, err
	}
	a, err := identity(tx, o.Original)
	if err != nil {
		return e, err
	}
	if !o.Matches(e, a) {
		return e, c.ErrConflict
	}
	return e, nil
}
func columns(o c.Origin, id, status string) map[string]any {
	return map[string]any{"id": id, "status": status, "source_experience_id": o.SourceExperienceID, "person_id": o.PersonID, "original_channel": o.Original.Channel, "external_user_id": o.Original.ExternalUserID, "binding_version": o.BindingVersion, "scope": o.Scope, "owner_person_id": o.OwnerPersonID, "channel": o.Channel, "thread_id": o.ThreadID}
}

const originFields = `x.id,x.status,x.source_experience_id,x.person_id,x.original_channel,x.external_user_id,x.binding_version,x.scope,x.owner_person_id,x.channel,x.thread_id,`

func originDest(o *c.Origin, id, status *string) []any {
	return []any{id, status, &o.SourceExperienceID, &o.PersonID, &o.Original.Channel, &o.Original.ExternalUserID, &o.BindingVersion, &o.Scope, &o.OwnerPersonID, &o.Channel, &o.ThreadID}
}

const edgeQuery = `SELECT ` + originFields + `x.slot_key,x.tier,x.cardinality_mode,x.value_json::text,x.summary_text,x.confidence,x.valid_from,x.valid_until,x.recorded_at,coalesce(x.disputed_with,'') FROM cog_state_edge x `

func readEdges(tx *gorm.DB, filter string, args ...any) ([]c.StateEdge, error) {
	rows, err := tx.Raw(edgeQuery+filter, args...).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []c.StateEdge
	for rows.Next() {
		var e c.StateEdge
		var until sql.NullTime
		err = rows.Scan(append(originDest(&e.Origin, &e.ID, &e.Status), &e.SlotKey, &e.Tier, &e.CardinalityMode, &e.ValueJSON, &e.SummaryText, &e.Confidence, &e.ValidFrom, &until, &e.RecordedAt, &e.DisputedWith)...)
		if err != nil {
			return nil, err
		}
		e.ValidUntil = until.Time.UTC()
		e.ValidFrom = e.ValidFrom.UTC()
		e.RecordedAt = e.RecordedAt.UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
func insertEdge(tx *gorm.DB, e c.StateEdge) error {
	m := columns(e.Origin, e.ID, e.Status)
	m["slot_key"] = e.SlotKey
	m["tier"] = e.Tier
	m["cardinality_mode"] = e.CardinalityMode
	m["value_json"] = e.ValueJSON
	m["summary_text"] = e.SummaryText
	m["confidence"] = e.Confidence
	m["valid_from"] = e.ValidFrom
	m["recorded_at"] = e.RecordedAt
	if !e.ValidUntil.IsZero() {
		m["valid_until"] = e.ValidUntil
	}
	if e.DisputedWith != "" {
		m["disputed_with"] = e.DisputedWith
	}
	return tx.Table("cog_state_edge").Create(m).Error
}

func (s *ShadowStore) PutState(ctx context.Context, in c.StateInput) (c.StateEdge, error) {
	var n c.StateEdge
	var err error
	for range 3 {
		err = s.write(ctx, func(tx *gorm.DB) error {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(? || ':' || ?,0))", in.PersonID, in.SlotKey).Error; err != nil {
				return err
			}
			e, err := checkOrigin(tx, in.Origin)
			if err != nil {
				return err
			}
			var now time.Time
			if err = tx.Raw("SELECT clock_timestamp()").Row().Scan(&now); err != nil {
				return err
			}
			n, err = in.NewEdge(e.OccurredAt, now)
			if err != nil {
				return err
			}
			// 失效来源不应继续占用单值区间。
			if err = tx.Exec(`UPDATE cog_state_edge x SET status='retracted' WHERE x.person_id=? AND x.slot_key=? AND x.status='active'
 AND NOT EXISTS(SELECT 1 FROM cog_experience d JOIN person_channel_identity a ON a.channel=d.original_channel AND a.external_user_id=d.external_user_id
 WHERE d.id=x.source_experience_id AND d.status='active' AND d.person_id=x.person_id AND d.binding_version=x.binding_version AND a.person_id=x.person_id AND a.version=x.binding_version)`, n.PersonID, n.SlotKey).Error; err != nil {
				return err
			}
			old, err := readEdges(tx, sourceJoin+` WHERE x.person_id=? AND x.slot_key=? AND x.status='active' AND d.status='active' ORDER BY x.valid_from`, n.PersonID, n.SlotKey)
			if err != nil {
				return err
			}
			closed, parts, err := n.Overlay(old)
			if err != nil {
				return err
			}
			for _, o := range closed {
				if err = shadowCAS(tx.Exec("UPDATE cog_state_edge SET status='superseded',superseded_at=?,superseded_reason='user_update' WHERE id=? AND status='active'", n.RecordedAt, o.ID)); err != nil {
					return err
				}
			}
			if err = insertEdge(tx, n); err != nil {
				return err
			}
			for _, o := range closed {
				if err = tx.Exec("UPDATE cog_state_edge SET superseded_by=? WHERE id=?", n.ID, o.ID).Error; err != nil {
					return err
				}
			}
			for _, part := range parts {
				if err = insertEdge(tx, part); err != nil {
					return err
				}
			}
			return nil
		})
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "23P01" {
			break
		}
	}
	if err != nil {
		return c.StateEdge{}, err
	}
	return n, nil
}

func (s *ShadowStore) TruthAt(ctx context.Context, u p.Audience, at time.Time) (c.Truth, error) {
	t := c.Truth{Covered: map[string]time.Time{}}
	args := temporalArgs(u)
	// 从当前活跃、未 superseded、覆盖 at 且可见的边向上回溯 Overlay 残段，仅当冲突目标仍在有效谱系内时保留 disputed。
	liveTargetSQL := `WITH RECURSIVE live_target AS (
 SELECT x.id,x.person_id,x.source_experience_id,x.original_channel,x.external_user_id,x.binding_version,
 x.scope,x.owner_person_id,x.channel,x.thread_id,x.slot_key,x.tier,x.cardinality_mode,x.value_json,
 x.summary_text,x.confidence,x.valid_from,x.valid_until,x.valid_range,x.recorded_at
 FROM cog_state_edge x ` + audienceJoin + ` AND x.status='active' AND x.superseded_at IS NULL AND x.valid_range @> ?::timestamptz
 UNION
 SELECT p.id,p.person_id,p.source_experience_id,p.original_channel,p.external_user_id,p.binding_version,
 p.scope,p.owner_person_id,p.channel,p.thread_id,p.slot_key,p.tier,p.cardinality_mode,p.value_json,
 p.summary_text,p.confidence,p.valid_from,p.valid_until,p.valid_range,p.recorded_at
 FROM live_target c
 JOIN cog_state_edge p ON p.person_id=c.person_id AND p.slot_key=c.slot_key
  AND p.status='superseded' AND p.superseded_at=c.recorded_at
  AND p.superseded_by IS NOT NULL AND p.id<>c.id AND p.superseded_by<>c.id
  AND (p.source_experience_id,p.original_channel,p.external_user_id,p.binding_version,
       p.scope,p.owner_person_id,p.channel,p.thread_id,
       p.tier,p.cardinality_mode,p.value_json,p.summary_text,p.confidence)=
      (c.source_experience_id,c.original_channel,c.external_user_id,c.binding_version,
       c.scope,c.owner_person_id,c.channel,c.thread_id,
       c.tier,c.cardinality_mode,c.value_json,c.summary_text,c.confidence)
  AND p.valid_range @> c.valid_range AND p.valid_range<>c.valid_range
 JOIN cog_state_edge s ON s.id=p.superseded_by AND s.person_id=p.person_id
 WHERE NOT EXISTS(SELECT 1 FROM cog_state_edge o WHERE o.person_id=c.person_id AND o.superseded_by=c.id)
  AND ((p.valid_from<s.valid_from AND c.valid_from=p.valid_from AND c.valid_until=s.valid_from)
    OR (s.valid_until IS NOT NULL AND p.valid_from<s.valid_until AND c.valid_from=s.valid_until AND c.valid_until IS NOT DISTINCT FROM p.valid_until))
) SELECT id FROM live_target`
	queryArgs := make([]any, 0, len(args)*2+2)
	queryArgs = append(queryArgs, args...)
	queryArgs = append(queryArgs, at)
	queryArgs = append(queryArgs, args...)
	queryArgs = append(queryArgs, at)
	err := s.withScopedTx(ctx, u, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, func(tx *gorm.DB, _ ScopedContext) error {
		var err error
		t.Edges, err = readEdges(tx, audienceJoin+` AND x.superseded_at IS NULL AND x.valid_range @> ?::timestamptz AND
 (x.status='active' OR (x.status='disputed' AND x.disputed_with IN (`+liveTargetSQL+`)))`, queryArgs...)
		if err != nil {
			return err
		}
		t.Commitments, err = readPromises(tx, promiseQuery+audienceJoin+" AND x.status='active' ORDER BY x.id", args...)
		if err != nil {
			return err
		}
		rows, err := tx.Raw(`WITH visible AS (SELECT x.source_experience_id,x.status,x.slot_key,x.valid_from,x.valid_range FROM cog_state_edge x `+audienceJoin+`
 AND x.cardinality_mode='exclusive' AND x.status IN ('active','superseded'))
 SELECT o.source_experience_id,max(n.valid_from) FROM visible o JOIN visible n USING(slot_key)
 WHERE n.status='active' AND n.valid_range @> ?::timestamptz AND o.valid_from<=n.valid_from
 AND o.source_experience_id<>n.source_experience_id GROUP BY o.source_experience_id`, append(args, at)...).Rows()
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var key string
			var date time.Time
			if err := rows.Scan(&key, &date); err != nil {
				return err
			}
			t.Covered[key] = date.UTC()
		}
		return rows.Err()
	})
	if err != nil {
		return c.Truth{}, err
	}
	t.Order()
	return t, nil
}

// StatesAsOf 读取记录时点当时认为有效的权威事实。授权和墓碑永远以当前快照为准。
func (s *ShadowStore) StatesAsOf(ctx context.Context, u p.Audience, valid, known time.Time) ([]c.StateEdge, error) {
	var edges []c.StateEdge
	err := s.WithScopedTx(ctx, u, func(tx *gorm.DB) error {
		var err error
		edges, err = readEdges(tx, audienceJoin+` AND x.valid_range @> ?::timestamptz AND x.recorded_at<=?
	AND (x.status='active' OR (x.status='superseded' AND x.superseded_reason<>'unmerge_isolation' AND x.superseded_at>?)) ORDER BY x.id`, append(temporalArgs(u), valid, known, known)...)
		return err
	})
	for i := range edges {
		edges[i].Status = "active"
	}
	return edges, err
}
