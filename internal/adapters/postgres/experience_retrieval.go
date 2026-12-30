package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"strings"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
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

// RecallExperiences 在同一只读事务内分别取词法、语义候选，再按名次加权。
func (s *ShadowStore) RecallExperiences(ctx context.Context, audience p.Audience, q c.RecallQuery) ([]c.RecalledExperience, error) {
	text := strings.TrimSpace(q.Query)
	now := q.Now.UTC()
	if now.IsZero() {
		now = effectiveNow(ctx)
	}
	var vector string
	if len(q.Embedding) == c.ExperienceEmbeddingDim {
		var err error
		vector, err = shadowVector(q.Embedding)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", c.ErrInvalidEmbedding, err)
		}
	}
	if text == "" && vector == "" {
		return []c.RecalledExperience{}, nil
	}
	base := " FROM cog_experience d WHERE d.storage_tier='hot'" + visibleMemory
	args := audienceArgs(audience)
	if person := strings.TrimSpace(q.PersonID); person != "" {
		base += " AND d.person_id=?"
		args = append(args, person)
	}
	if hours := q.NormalizedTimeWindowHours(); hours > 0 {
		base += " AND d.occurred_at>=?"
		args = append(args, now.Add(-time.Duration(hours)*time.Hour))
	}
	var semantic, lexical []c.ExperienceEvent
	err := s.withScopedMemoryVectorTx(ctx, audience, vector != "", func(tx *gorm.DB, _ ScopedContext) error {
		read := func(dest *[]c.ExperienceEvent, query string, params ...any) error {
			rows, err := tx.Raw(query, params...).Rows()
			if err != nil {
				return fmt.Errorf("查询混合候选: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				e, err := scanExperience(rows)
				if err != nil {
					return err
				}
				*dest = append(*dest, e)
			}
			return rows.Err()
		}
		if vector != "" {
			// relaxed_order 可能轻微乱序，在已受限的小候选集上恢复精确名次。
			query := "WITH candidates AS MATERIALIZED (SELECT d.embedding_half," + experienceFieldsD + base +
				" AND d.embedding_half IS NOT NULL ORDER BY d.embedding_half <=> ?::halfvec(1024) LIMIT ?) SELECT " + experienceFieldsD +
				" FROM candidates d ORDER BY (d.embedding_half <=> ?::halfvec(1024))+0,d.occurred_at DESC,d.source_seq DESC"
			if err := read(&semantic, query, append(args, vector, c.RecallBranchTopK, vector)...); err != nil {
				return err
			}
		}
		if text == "" {
			return nil
		}
		tokens := memory.BigramTokenizer{}.Tokenize(text)
		ts := strings.Join(tokens[:min(len(tokens), 256)], " | ")
		like := "%" + escapeLikePattern(text) + "%"
		return read(&lexical, "SELECT "+experienceFieldsD+base+` AND (d.lex_tsv @@ to_tsquery('simple',?) OR d.body % ? OR d.body ILIKE ? ESCAPE '\')
 ORDER BY (d.body ILIKE ? ESCAPE '\') DESC, COALESCE(ts_rank(d.lex_tsv,to_tsquery('simple',?)),0) DESC,
 similarity(d.body,?) DESC,d.occurred_at DESC,d.source_seq DESC LIMIT ?`, append(args, ts, text, like, like, ts, text, c.RecallBranchTopK)...)
	})
	if err != nil {
		return nil, err
	}
	return c.FuseExperiences(semantic, lexical, now, q.NormalizedLimit()), nil
}

// PersonContext 读取当前受众可见的人物关系快照与最近可见经历，严禁向公开场合泄露私聊关系或经历。
func (s *ShadowStore) PersonContext(ctx context.Context, audience p.Audience, q c.PersonContextQuery) (c.PersonContextResult, error) {
	var out c.PersonContextResult
	err := s.withScopedMemoryTx(ctx, audience, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, func(tx *gorm.DB, sc ScopedContext) error {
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
		expSQL := "SELECT " + experienceFieldsD + " FROM cog_experience d WHERE d.person_id=?" + visibleMemory +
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
     AND d.external_user_id = a.external_user_id` + visibleMemory + `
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
	sb.WriteString(visibleMemory)

	args := make([]any, 0, 10)
	args = append(args, since)
	args = append(args, audienceArgs(audience)...)
	sharedDM := s.SharedAll() && audience.PrivateSession() && threadID == audience.ThreadID
	if threadID != "" && !sharedDM {
		sb.WriteString(" AND (d.scope IN ('public','user_private') OR (d.scope='room' AND d.thread_id=?))")
		args = append(args, threadID)
	}
	sb.WriteString(" ORDER BY d.occurred_at DESC, d.source_seq DESC LIMIT ?")
	args = append(args, limit)

	out := make([]c.ExperienceEvent, 0, limit)
	err := s.withScopedMemoryTx(ctx, audience, nil, func(tx *gorm.DB, _ ScopedContext) error {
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
