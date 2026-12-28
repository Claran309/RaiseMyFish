package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"math"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

var (
	_ c.ExperienceRetriever = (*ShadowStore)(nil)
	_ c.IdentityReader      = (*ShadowStore)(nil)
)

const experienceFieldsD = `d.id,d.source_event_id,d.source_seq,d.original_channel,d.external_user_id,d.person_id,d.binding_version,
 d.scope,d.owner_person_id,d.thread_id,d.channel,d.authenticity,d.veracity,d.source_type,d.status,d.receipt_id,d.supersedes_id,d.body,d.occurred_at`

// LookupIdentity 只读查询通道账号绑定，不产生写入副作用。
func (s *ShadowStore) LookupIdentity(ctx context.Context, account p.Account) (p.ChannelIdentity, bool, error) {
	if !account.Channel.Valid() || strings.TrimSpace(account.ExternalUserID) == "" {
		return p.ChannelIdentity{}, false, nil
	}
	ident, err := identity(s.db.WithContext(ctx), account)
	if errors.Is(err, sql.ErrNoRows) {
		return p.ChannelIdentity{}, false, nil
	}
	if err != nil {
		return p.ChannelIdentity{}, false, fmt.Errorf("查询通道身份失败: %w", err)
	}
	return ident, true, nil
}

// RecallExperiences 执行隐私下推的 PG17 混合检索（向量分支 Top-20 + 文本分支 Top-20，归一化加权融合 + 时间衰减）。
// 隐私过滤（status='active' + visibleShadow）严格下推至两个 CTE 内部；无向量或行向量为空时优雅退化为纯文本检索，绝不产生 NaN。
func (s *ShadowStore) RecallExperiences(ctx context.Context, audience p.Audience, q c.RecallQuery) ([]c.RecalledExperience, error) {
	queryText := strings.TrimSpace(q.Query)
	personID := strings.TrimSpace(q.PersonID)
	limit := q.NormalizedLimit()
	now := q.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var vectorLiteral string
	if len(q.Embedding) > 0 {
		var err error
		vectorLiteral, err = shadowVector(q.Embedding)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", c.ErrInvalidEmbedding, err)
		}
	}
	if queryText == "" && vectorLiteral == "" {
		return []c.RecalledExperience{}, nil
	}

	var since time.Time
	if hours := q.NormalizedTimeWindowHours(); hours > 0 {
		since = now.Add(-time.Duration(hours) * time.Hour)
	}

	likePattern := "%" + escapeLikePattern(queryText) + "%"
	var sb strings.Builder
	args := make([]any, 0, 32)

	appendBaseFilter := func() {
		sb.WriteString(" WHERE d.storage_tier='hot'")
		sb.WriteString(visibleShadow)
		args = append(args, audienceArgs(audience)...)
		if personID != "" {
			sb.WriteString(" AND d.person_id=?")
			args = append(args, personID)
		}
		if !since.IsZero() {
			sb.WriteString(" AND d.occurred_at>=?")
			args = append(args, since)
		}
	}

	if vectorLiteral == "" {
		sb.WriteString(`WITH text_raw AS (
 SELECT d.id,
  GREATEST(
   COALESCE(similarity(d.body, ?), 0.0)::double precision,
   CASE WHEN d.body ILIKE ? ESCAPE '\' THEN 0.65::double precision ELSE 0.0::double precision END
  ) AS raw_text_score,
  d.occurred_at,
  d.source_seq
 FROM cog_experience d`)
		args = append(args, queryText, likePattern)
		appendBaseFilter()
		sb.WriteString(` AND (d.body ILIKE ? ESCAPE '\' OR similarity(d.body, ?) > 0)
 ORDER BY raw_text_score DESC, d.occurred_at DESC, d.source_seq DESC
 LIMIT ?
),
text_norm AS (
 SELECT id,
  COALESCE(raw_text_score / NULLIF(MAX(raw_text_score) OVER (), 0.0), 0.0)::double precision AS text_score
 FROM text_raw
)
SELECT `)
		args = append(args, likePattern, queryText, c.RecallBranchTopK)
		sb.WriteString(experienceFieldsD)
		sb.WriteString(`,
 0.0::double precision AS vec_score,
 t.text_score,
 (0.5 + 0.5 * EXP(-LN(2.0) * LEAST(GREATEST(EXTRACT(EPOCH FROM (?::timestamptz - d.occurred_at)) / 3600.0, 0.0), 100000.0) / ?))::double precision AS decay_factor,
 (t.text_score * (0.5 + 0.5 * EXP(-LN(2.0) * LEAST(GREATEST(EXTRACT(EPOCH FROM (?::timestamptz - d.occurred_at)) / 3600.0, 0.0), 100000.0) / ?)))::double precision AS final_score
FROM text_norm t
JOIN cog_experience d ON d.id = t.id
ORDER BY final_score DESC, d.occurred_at DESC, d.source_seq DESC
LIMIT ?`)
		args = append(args, now, c.DefaultRecallDecayHalfLifeHours, now, c.DefaultRecallDecayHalfLifeHours, limit)
	} else {
		sb.WriteString(`WITH vec_raw AS (
 SELECT id, raw_vec_score, occurred_at, source_seq
 FROM (
  SELECT d.id,
   (d.embedding <=> ?::vector)::double precision AS dist,
   GREATEST(0.0::double precision, LEAST(1.0::double precision, 1.0::double precision - ((d.embedding <=> ?::vector)::double precision / 2.0))) AS raw_vec_score,
   d.occurred_at,
   d.source_seq
  FROM cog_experience d`)
		args = append(args, vectorLiteral, vectorLiteral)
		appendBaseFilter()
		sb.WriteString(` AND d.embedding IS NOT NULL AND vector_norm(d.embedding) > 0
 ) ranked
 WHERE dist BETWEEN 0 AND 2
 ORDER BY dist ASC, occurred_at DESC, source_seq DESC
 LIMIT ?
),
vec_norm AS (
 SELECT id,
  COALESCE(raw_vec_score / NULLIF(MAX(raw_vec_score) OVER (), 0.0), 0.0)::double precision AS vec_score
 FROM vec_raw
),
text_raw AS (`)
		args = append(args, c.RecallBranchTopK)

		if queryText != "" {
			sb.WriteString(`
 SELECT d.id,
  GREATEST(
   COALESCE(similarity(d.body, ?), 0.0)::double precision,
   CASE WHEN d.body ILIKE ? ESCAPE '\' THEN 0.65::double precision ELSE 0.0::double precision END
  ) AS raw_text_score,
  d.occurred_at,
  d.source_seq
 FROM cog_experience d`)
			args = append(args, queryText, likePattern)
			appendBaseFilter()
			sb.WriteString(` AND (d.body ILIKE ? ESCAPE '\' OR similarity(d.body, ?) > 0)
 ORDER BY raw_text_score DESC, d.occurred_at DESC, d.source_seq DESC
 LIMIT ?`)
			args = append(args, likePattern, queryText, c.RecallBranchTopK)
		} else {
			sb.WriteString(`
 SELECT ''::text AS id, 0.0::double precision AS raw_text_score, now() AS occurred_at, 0::bigint AS source_seq WHERE false`)
		}

		sb.WriteString(`
),
text_norm AS (
 SELECT id,
  COALESCE(raw_text_score / NULLIF(MAX(raw_text_score) OVER (), 0.0), 0.0)::double precision AS text_score
 FROM text_raw
),
flags AS (
 SELECT EXISTS(SELECT 1 FROM vec_norm) AS has_vec,
  EXISTS(SELECT 1 FROM text_norm) AS has_text
),
fused AS (
 SELECT COALESCE(v.id, t.id) AS id,
  COALESCE(v.vec_score, 0.0)::double precision AS vec_score,
  COALESCE(t.text_score, 0.0)::double precision AS text_score,
  CASE
   WHEN fl.has_vec AND fl.has_text THEN (?::double precision * COALESCE(v.vec_score, 0.0) + ?::double precision * COALESCE(t.text_score, 0.0))
   WHEN fl.has_vec THEN COALESCE(v.vec_score, 0.0)
   ELSE COALESCE(t.text_score, 0.0)
  END::double precision AS base_score
 FROM vec_norm v
 FULL OUTER JOIN text_norm t ON t.id = v.id
 CROSS JOIN flags fl
)
SELECT `)
		args = append(args, c.DefaultRecallVectorWeight, c.DefaultRecallTextWeight)
		sb.WriteString(experienceFieldsD)
		sb.WriteString(`,
 f.vec_score,
 f.text_score,
 (0.5 + 0.5 * EXP(-LN(2.0) * LEAST(GREATEST(EXTRACT(EPOCH FROM (?::timestamptz - d.occurred_at)) / 3600.0, 0.0), 100000.0) / ?))::double precision AS decay_factor,
 (f.base_score * (0.5 + 0.5 * EXP(-LN(2.0) * LEAST(GREATEST(EXTRACT(EPOCH FROM (?::timestamptz - d.occurred_at)) / 3600.0, 0.0), 100000.0) / ?)))::double precision AS final_score
FROM fused f
JOIN cog_experience d ON d.id = f.id
ORDER BY final_score DESC, d.occurred_at DESC, d.source_seq DESC
LIMIT ?`)
		args = append(args, now, c.DefaultRecallDecayHalfLifeHours, now, c.DefaultRecallDecayHalfLifeHours, limit)
	}

	var out []c.RecalledExperience
	err := s.withScopedVectorTx(ctx, audience, vectorLiteral != "", func(tx *gorm.DB, _ ScopedContext) error {
		var err error
		out, err = scanRecallRows(tx, sb.String(), args, limit)
		return err
	})
	return out, err
}

func scanRecallRows(tx *gorm.DB, query string, args []any, limit int) ([]c.RecalledExperience, error) {
	rows, err := tx.Raw(query, args...).Rows()
	if err != nil {
		return nil, fmt.Errorf("混合检索影子经历失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]c.RecalledExperience, 0, limit)
	for rows.Next() {
		item, err := scanRecalledExperience(rows)
		if err != nil {
			return nil, fmt.Errorf("扫描混合检索结果失败: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历混合检索结果失败: %w", err)
	}
	return out, nil
}

func scanRecalledExperience(row interface{ Scan(...any) error }) (c.RecalledExperience, error) {
	var item c.RecalledExperience
	e := &item.Experience
	err := row.Scan(
		&e.ID, &e.SourceEventID, &e.SourceSeq, &e.Original.Channel, &e.Original.ExternalUserID, &e.PersonID, &e.BindingVersion,
		&e.Scope, &e.OwnerPersonID, &e.ThreadID, &e.Channel, &e.EventAuthenticity, &e.ClaimVeracity, &e.SourceType, &e.Status, &e.ReceiptID, &e.SupersedesID, &e.Body, &e.OccurredAt,
		&item.VectorScore, &item.TextScore, &item.DecayFactor, &item.Score,
	)
	if err != nil {
		return c.RecalledExperience{}, err
	}
	e.OccurredAt = e.OccurredAt.UTC()
	item.VectorScore = sanitizeFinite(item.VectorScore, 0)
	item.TextScore = sanitizeFinite(item.TextScore, 0)
	item.DecayFactor = sanitizeFinite(item.DecayFactor, 1)
	item.Score = sanitizeFinite(item.Score, 0)
	return item, nil
}

func sanitizeFinite(v, fallback float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	return v
}

// PersonContext 读取当前受众可见的人物关系快照与最近可见经历，严禁向公开场合泄露私聊关系或经历。
func (s *ShadowStore) PersonContext(ctx context.Context, audience p.Audience, q c.PersonContextQuery) (c.PersonContextResult, error) {
	var out c.PersonContextResult
	err := s.withScopedTx(ctx, audience, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, func(tx *gorm.DB, sc ScopedContext) error {
		verifiedPrivate := sc.PrivateVerified

		targetPersonID := strings.TrimSpace(q.PersonID)
		handle := strings.TrimSpace(q.NameOrHandle)
		if targetPersonID == "" && handle != "" {
			if strings.HasPrefix(handle, "person:") {
				targetPersonID = handle
			} else {
				resolved, found, err := resolveVisiblePersonByHandle(tx, audience, verifiedPrivate, handle)
				if err != nil {
					return err
				}
				if !found {
					out = c.PersonContextResult{Found: false}
					return nil
				}
				targetPersonID = resolved
			}
		}
		if targetPersonID == "" {
			out = c.PersonContextResult{Found: false}
			return nil
		}

		allowPrivateRel := verifiedPrivate && (audience.PersonID == targetPersonID || audience.PersonID == p.OwnerID)

		limit := q.NormalizedLimit()
		expSQL := "SELECT " + experienceFieldsD + " FROM cog_experience d WHERE d.person_id=?" + visibleShadow +
			" ORDER BY d.occurred_at DESC, d.source_seq DESC LIMIT ?"
		expArgs := append([]any{targetPersonID}, audienceArgs(audience)...)
		expArgs = append(expArgs, limit)
		rows, err := tx.Raw(expSQL, expArgs...).Rows()
		if err != nil {
			return fmt.Errorf("查询人物最近经历失败: %w", err)
		}
		defer func() { _ = rows.Close() }()

		recent := make([]c.ExperienceEvent, 0, limit)
		for rows.Next() {
			ev, err := scanExperience(rows)
			if err != nil {
				return fmt.Errorf("扫描人物最近经历失败: %w", err)
			}
			recent = append(recent, ev)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("遍历人物最近经历失败: %w", err)
		}

		// 公开场合或非本人私域查询时，若该主体没有任何可见经历，直接返回未找到，避免暴露纯私聊主体的存在。
		if !allowPrivateRel && len(recent) == 0 {
			out = c.PersonContextResult{Found: false}
			return nil
		}

		var rel p.Relationship
		if allowPrivateRel {
			rel, err = relationship(tx, targetPersonID)
		} else {
			rel, err = publicRelationship(tx, targetPersonID)
		}
		if errors.Is(err, sql.ErrNoRows) {
			if len(recent) == 0 {
				out = c.PersonContextResult{Found: false}
				return nil
			}
			rel = p.Relationship{PersonID: targetPersonID}
		} else if err != nil {
			return fmt.Errorf("读取人物关系快照失败: %w", err)
		}

		if !allowPrivateRel {
			rel = redactPublicRelationship(rel)
		}

		var channels []p.Account
		if allowPrivateRel {
			chRows, err := tx.Raw("SELECT channel, external_user_id FROM person_channel_identity WHERE person_id=? ORDER BY channel, external_user_id", targetPersonID).Rows()
			if err != nil {
				return fmt.Errorf("查询主体关联账号失败: %w", err)
			}
			defer func() { _ = chRows.Close() }()
			for chRows.Next() {
				var acc p.Account
				if err := chRows.Scan(&acc.Channel, &acc.ExternalUserID); err != nil {
					return fmt.Errorf("扫描主体关联账号失败: %w", err)
				}
				channels = append(channels, acc)
			}
			if err := chRows.Err(); err != nil {
				return fmt.Errorf("遍历主体关联账号失败: %w", err)
			}
		} else {
			seen := make(map[p.Account]struct{}, len(recent))
			for _, ev := range recent {
				if _, ok := seen[ev.Original]; !ok {
					seen[ev.Original] = struct{}{}
					channels = append(channels, ev.Original)
				}
			}
		}

		out = c.PersonContextResult{
			Found:             true,
			PersonID:          targetPersonID,
			Relationship:      rel,
			Channels:          channels,
			RecentExperiences: recent,
		}
		return nil
	})
	if err != nil {
		return c.PersonContextResult{}, err
	}
	return out, nil
}

func resolveVisiblePersonByHandle(tx *gorm.DB, audience p.Audience, verifiedPrivate bool, handle string) (string, bool, error) {
	query := `SELECT a.person_id
 FROM person_channel_identity a
 WHERE LOWER(a.external_user_id) = LOWER(?)
  AND (
   (? AND (a.person_id = ? OR ? = ?))
   OR EXISTS (
    SELECT 1 FROM cog_experience d
    WHERE d.person_id = a.person_id
     AND d.original_channel = a.channel
     AND d.external_user_id = a.external_user_id` + visibleShadow + `
   )
  )
 ORDER BY CASE WHEN a.channel = ? THEN 0 ELSE 1 END, a.person_id
 LIMIT 1`
	args := []any{handle, verifiedPrivate, audience.PersonID, audience.PersonID, p.OwnerID}
	args = append(args, audienceArgs(audience)...)
	args = append(args, audience.Channel)

	var personID string
	err := tx.Raw(query, args...).Row().Scan(&personID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("按账号标识解析可见主体失败: %w", err)
	}
	return personID, true, nil
}

func publicRelationship(tx *gorm.DB, key string) (p.Relationship, error) {
	var r p.Relationship
	r.PersonID = key
	var rawLastSeen sql.NullString
	err := tx.Raw("SELECT version, role, disputed, public_last_seen::text FROM cog_public_relationship(?)", key).Row().Scan(
		&r.Version, &r.Role, &r.Disputed, &rawLastSeen,
	)
	if err != nil {
		return p.Relationship{}, err
	}
	if rawLastSeen.Valid && strings.TrimSpace(rawLastSeen.String) != "" && rawLastSeen.String != "null" {
		var seen map[event.Channel]time.Time
		if err := json.Unmarshal([]byte(rawLastSeen.String), &seen); err != nil {
			return p.Relationship{}, err
		}
		if len(seen) > 0 {
			r.LastSeenByChannel = seen
		}
	}
	return r, nil
}

func redactPublicRelationship(rel p.Relationship) p.Relationship {
	out := p.Relationship{
		PersonID: rel.PersonID,
		Role:     rel.Role,
		Version:  rel.Version,
		Disputed: rel.Disputed,
	}
	if len(rel.LastSeenByChannel) > 0 {
		filtered := make(map[event.Channel]time.Time)
		for ch, ts := range rel.LastSeenByChannel {
			if ch != event.ChannelLive && ch != event.ChannelComment {
				continue
			}
			filtered[ch] = ts
		}
		if len(filtered) > 0 {
			out.LastSeenByChannel = filtered
		}
	}
	return out
}

// RecentTimeline 按隐私下推返回指定时间窗内可见的最近真实经历（occurred_at DESC, source_seq DESC）。
func (s *ShadowStore) RecentTimeline(ctx context.Context, audience p.Audience, q c.TimelineQuery) ([]c.ExperienceEvent, error) {
	now := q.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	since := now.Add(-time.Duration(q.NormalizedHours()) * time.Hour)
	limit := q.NormalizedLimit()
	threadID := strings.TrimSpace(q.ThreadID)

	var sb strings.Builder
	sb.WriteString("SELECT ")
	sb.WriteString(experienceFieldsD)
	sb.WriteString(" FROM cog_experience d WHERE d.occurred_at>=?")
	sb.WriteString(visibleShadow)

	args := make([]any, 0, 10)
	args = append(args, since)
	args = append(args, audienceArgs(audience)...)
	if threadID != "" {
		sb.WriteString(" AND (d.scope IN ('public','user_private') OR (d.scope='room' AND d.thread_id=?))")
		args = append(args, threadID)
	}
	sb.WriteString(" ORDER BY d.occurred_at DESC, d.source_seq DESC LIMIT ?")
	args = append(args, limit)

	out := make([]c.ExperienceEvent, 0, limit)
	err := s.WithScopedTx(ctx, audience, func(tx *gorm.DB) error {
		rows, err := tx.Raw(sb.String(), args...).Rows()
		if err != nil {
			return fmt.Errorf("查询最近时间线失败: %w", err)
		}
		defer func() { _ = rows.Close() }()

		for rows.Next() {
			ev, err := scanExperience(rows)
			if err != nil {
				return fmt.Errorf("扫描最近时间线失败: %w", err)
			}
			out = append(out, ev)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("遍历最近时间线失败: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 && audience.ThreadID != "" && (threadID == "" || threadID == audience.ThreadID) {
		return s.timelineEventFallback(ctx, audience, since, now, limit)
	}
	return out, nil
}

// event_log 不在 companion_app 授权表内。仅补当前线程未投影的入站消息，
// 在同一条只读 SQL 内复核账号、撤权和删除标记，禁止把用户陈述当作已核实事实。
func (s *ShadowStore) timelineEventFallback(ctx context.Context, u p.Audience, since, now time.Time, limit int) ([]c.ExperienceEvent, error) {
	const query = `SELECT e.id,e.seq,e.actor_id,e.scope,e.text,e.occurred_at
 FROM event_log e
 WHERE e.channel=? AND e.thread_id=? AND e.kind=? AND e.occurred_at BETWEEN ? AND ?
 AND (e.scope IN ('public','room') OR (e.scope='user_private' AND ? AND e.actor_id=? AND EXISTS (
 SELECT 1 FROM person_channel_identity i WHERE i.channel=e.channel AND i.external_user_id=e.actor_id
 AND i.person_id=? AND i.allow_private_channel)))
 AND NOT EXISTS (SELECT 1 FROM cog_redaction_tombstone t WHERE t.source_event_id=e.id)
 AND NOT EXISTS (SELECT 1 FROM cog_experience x WHERE x.source_event_id=e.id)
 ORDER BY e.occurred_at DESC,e.seq DESC LIMIT ?`
	rows, err := s.db.WithContext(ctx).Raw(query, u.Channel, u.ThreadID, event.KindMessage, since, now, u.PrivateSession() && u.AllowPrivateChannel && u.PersonID != "" && u.ExternalUserID != "", u.ExternalUserID, u.PersonID, limit).Rows()
	if err != nil {
		return nil, fmt.Errorf("读取线程事件失败: %w", err)
	}
	defer rows.Close()
	var out []c.ExperienceEvent
	for rows.Next() {
		e := c.ExperienceEvent{EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active}
		if err := rows.Scan(&e.SourceEventID, &e.SourceSeq, &e.Original.ExternalUserID, &e.Scope, &e.Body, &e.OccurredAt); err != nil {
			return nil, err
		}
		e.ID = "event:" + e.SourceEventID
		e.Original.Channel = u.Channel
		switch e.Scope {
		case event.ScopeRoom:
			e.ThreadID, e.Channel = u.ThreadID, u.Channel
		case event.ScopeUserPrivate:
			e.OwnerPersonID, e.PersonID = u.PersonID, u.PersonID
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
