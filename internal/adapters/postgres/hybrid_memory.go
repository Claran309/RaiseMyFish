package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	m "RaiseMyFish/internal/core/memory"
	p "RaiseMyFish/internal/core/person"
)

var _ m.CoreMemoryStore = (*ShadowStore)(nil)

// SetTrustedOwnerRoom 仅供已鉴权的治理端使用，不注册为模型工具。
func (s *ShadowStore) SetTrustedOwnerRoom(ctx context.Context, r m.TrustedOwnerRoom) error {
	if !r.Valid() {
		return errors.New("可信房间配置无效")
	}
	return s.write(ctx, func(tx *gorm.DB) error { return setTrustedOwnerRoom(tx, r) })
}

// SyncTrustedOwnerRooms 在同一事务撤销旧权限、应用启动配置。
func (s *ShadowStore) SyncTrustedOwnerRooms(ctx context.Context, rooms []string) error {
	return s.write(ctx, func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE trusted_owner_rooms SET enabled=false WHERE enabled").Error; err != nil {
			return err
		}
		for _, room := range rooms {
			r := m.TrustedOwnerRoom{Channel: event.ChannelQQ, ThreadID: room, AddedBy: p.OwnerID, Enabled: true}
			if !r.Valid() {
				return errors.New("无效可信群")
			}
			if err := setTrustedOwnerRoom(tx, r); err != nil {
				return err
			}
		}
		return nil
	})
}
func setTrustedOwnerRoom(tx *gorm.DB, r m.TrustedOwnerRoom) error {
	return tx.Exec(`INSERT INTO trusted_owner_rooms(channel,thread_id,enabled,added_by) VALUES (?,?,?,?)
 ON CONFLICT(channel,thread_id) DO UPDATE SET enabled=excluded.enabled,added_by=excluded.added_by`, r.Channel, r.ThreadID, r.Enabled, r.AddedBy).Error
}

// UpsertCoreMemory 与身份治理共用写锁。取锁之后读取时钟，避免并发等待产生逆序版本。
func (s *ShadowStore) UpsertCoreMemory(ctx context.Context, u p.Audience, in m.CoreMemoryInput) (m.CoreMemoryReceipt, error) {
	var receipt m.CoreMemoryReceipt
	err := s.write(ctx, func(tx *gorm.DB) error {
		sc, err := resolveScopedContext(tx, u)
		if err != nil {
			return err
		}
		u.AllowPrivateChannel = sc.PrivateVerified
		var now time.Time
		if err := tx.Raw("SELECT COALESCE(NULLIF(?,'')::timestamptz,clock_timestamp())", formatSimNow(SimNowFromContext(ctx))).Row().Scan(&now); err != nil {
			return err
		}
		account, err := identity(tx, u.Account)
		if err != nil {
			return err
		}
		v, err := m.PrepareAccountMemory(u, in, now, s.SharedAll(), account)
		if err != nil {
			return err
		}
		if v.SourceEventID != "" {
			var deleted bool
			if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM cog_redaction_tombstone WHERE source_event_id=?)", v.SourceEventID).Row().Scan(&deleted); err != nil {
				return err
			}
			if deleted {
				return c.ErrConflict
			}
		}
		receiptID := id.New("receipt")
		if v.WriteKey != "" {
			var valid bool
			if err := tx.Raw(`SELECT EXISTS(
SELECT 1 FROM event_log e WHERE e.id=? AND e.actor_id=? AND e.channel=? AND e.thread_id=?
 AND e.scope='user_private' AND e.kind=?
 AND ((e.channel='qq' AND e.source='onebot') OR (e.channel='dm' AND e.source='bilibili-dm'))
)`, v.SourceEventID, u.ExternalUserID, u.Channel, u.ThreadID, event.KindMessage).Row().Scan(&valid); err != nil {
				return err
			}
			if !valid {
				return c.ErrConflict
			}
			receiptID = v.WriteKey
			row := tx.Raw("SELECT source_receipt_id,valid_from,valid_until,origin FROM core_memory_index WHERE source_receipt_id=? AND person_id=? AND canonical_key=? AND summary=? AND origin=? AND source_event_id=? AND original_channel=? AND external_user_id=? AND binding_version=?", receiptID, v.PersonID, v.CanonicalKey, v.Summary, v.Origin, v.SourceEventID, u.Channel, u.ExternalUserID, account.Version).Row()
			err := row.Scan(&receipt.ReceiptID, &receipt.ValidFrom, &receipt.ValidUntil, &receipt.Origin)
			if err == nil {
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		var vector string
		if len(v.Embedding) == c.ExperienceEmbeddingDim {
			vector, err = shadowVector(v.Embedding)
			if err != nil {
				return fmt.Errorf("%w: %w", c.ErrInvalidEmbedding, err)
			}
		}
		if err := tx.Exec(`UPDATE core_memory_index SET valid_until=LEAST(valid_until,?),updated_at=?,status='superseded'
 WHERE status='active' AND scope=? AND channel=? AND thread_id=? AND owner_person_id=? AND person_id=? AND canonical_key=?`,
			now, now, v.Scope, v.Channel, v.ThreadID, v.OwnerPersonID, v.PersonID, v.CanonicalKey).Error; err != nil {
			return err
		}
		return tx.Raw(`INSERT INTO core_memory_index(id,scope,channel,thread_id,owner_person_id,person_id,canonical_key,summary,origin,
 shared_cross_channel,valid_from,valid_until,source_receipt_id,source_event_id,original_channel,external_user_id,binding_version,embedding_half,lex_tsv,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,NULLIF(?,'')::halfvec(1024),to_tsvector('simple',?),?)
 RETURNING source_receipt_id,valid_from,valid_until,origin`, id.New("core"), v.Scope, v.Channel, v.ThreadID, v.OwnerPersonID, v.PersonID,
			v.CanonicalKey, v.Summary, v.Origin, v.SharedCrossChannel, now, v.ValidUntil, receiptID, v.SourceEventID, u.Channel, u.ExternalUserID, account.Version, vector, m.LexicalText(v.Summary), now).
			Row().Scan(&receipt.ReceiptID, &receipt.ValidFrom, &receipt.ValidUntil, &receipt.Origin)
	})
	if err != nil {
		return m.CoreMemoryReceipt{}, fmt.Errorf("提交核心记忆: %w", err)
	}
	receipt.Status = "committed"
	return receipt, nil
}

func (s *ShadowStore) ListCoreMemory(ctx context.Context, u p.Audience, limit int) ([]m.CoreMemoryIndex, error) {
	if limit <= 0 || limit > 32 {
		limit = 32
	}
	var out []m.CoreMemoryIndex
	err := s.withScopedMemoryTx(ctx, u, nil, func(tx *gorm.DB, _ ScopedContext) error {
		rows, err := tx.Raw(`SELECT id,scope,channel,thread_id,owner_person_id,person_id,canonical_key,summary,origin,
 shared_cross_channel,valid_from,valid_until,source_receipt_id,updated_at,status FROM core_memory_index d WHERE true`+visibleMemory+
			" ORDER BY updated_at DESC,id LIMIT ?", append(audienceArgs(u), limit)...).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v m.CoreMemoryIndex
			if err := rows.Scan(&v.ID, &v.Scope, &v.Channel, &v.ThreadID, &v.OwnerPersonID, &v.PersonID, &v.CanonicalKey, &v.Summary, &v.Origin, &v.SharedCrossChannel,
				&v.ValidFrom, &v.ValidUntil, &v.SourceReceiptID, &v.UpdatedAt, &v.Status); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("读取核心记忆: %w", err)
	}
	return out, nil
}

var _ m.LexicalSearcher = (*ShadowStore)(nil)

// SearchLexical 返回按词法名次排序的可见经历 ID，不调用嵌入服务。
func (s *ShadowStore) SearchLexical(ctx context.Context, u p.Audience, text string, limit int) ([]string, error) {
	hits, err := s.RecallExperiences(ctx, u, c.RecallQuery{Query: text, Limit: limit})
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.Experience.ID
	}
	return ids, nil
}

// 两表分别限量，避免一侧积压导致另一侧长期饥饿。仅扫描仍在有效期的缺向量记录。
const pendingCore = " FROM core_memory_index WHERE status='active' AND embedding_half IS NULL AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now())"
const pendingExperience = " FROM cog_experience WHERE status='active' AND embedding IS NULL AND body<>'' AND valid_from<=rmf_now() AND (valid_until IS NULL OR valid_until>rmf_now())"

func (s *ShadowStore) PendingShadowEmbeddings(ctx context.Context, limit int) ([]m.ShadowEmbeddingRef, error) {
	// 每表独立按不可变主键轮转。游标仅影响扫描顺序，重启后从头复查。
	s.embeddingScanMu.Lock()
	defer s.embeddingScanMu.Unlock()
	var out []m.ShadowEmbeddingRef
	limit = min(100, max(1, limit))
	core, experience := s.coreAfter, s.experienceAfter
	err := s.withSystemTx(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *gorm.DB) error {
		scan := func(base string, after *string) error {
			var page []m.ShadowEmbeddingRef
			if err := tx.Raw(base+" AND id>? ORDER BY id LIMIT ?", *after, limit+1).Scan(&page).Error; err != nil {
				return err
			}
			*after = ""
			if len(page) > limit {
				page = page[:limit]
				*after = page[limit-1].ID
			}
			out = append(out, page...)
			return nil
		}
		if err := scan("SELECT id,true AS core"+pendingCore, &core); err != nil {
			return err
		}
		return scan("SELECT id,false AS core"+pendingExperience, &experience)
	})
	if err != nil {
		return nil, err
	}
	s.coreAfter, s.experienceAfter = core, experience
	return out, nil
}

func (s *ShadowStore) ShadowEmbeddingText(ctx context.Context, ref m.ShadowEmbeddingRef) (string, error) {
	var text string
	err := s.withSystemTx(ctx, &sql.TxOptions{ReadOnly: true}, func(tx *gorm.DB) error {
		query := "SELECT body" + pendingExperience + " AND id=?"
		if ref.Core {
			query = "SELECT summary" + pendingCore + " AND id=?"
		}
		return tx.Raw(query, ref.ID).Row().Scan(&text)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return text, err
}

// 向量调用不持有事务。正文变化、过期、撤回或抢先回填时，旧任务直接失效。
func (s *ShadowStore) FillShadowEmbedding(ctx context.Context, ref m.ShadowEmbeddingRef, text string, v []float32) error {
	vec, err := shadowVector(v)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *gorm.DB) error {
		if ref.Core {
			return tx.Exec("UPDATE core_memory_index SET embedding_half=?::halfvec(1024) WHERE id=? AND summary=? AND id IN (SELECT id"+pendingCore+" AND id=?)", vec, ref.ID, text, ref.ID).Error
		}
		return tx.Exec("UPDATE cog_experience SET embedding=?::vector WHERE id=? AND body=? AND id IN (SELECT id"+pendingExperience+" AND id=?)", vec, ref.ID, text, ref.ID).Error
	})
}

// RecallCoreMemory 在同一受众快照内独立排序核心记忆，不能把摘要冒充原始经历。
func (s *ShadowStore) RecallCoreMemory(ctx context.Context, u p.Audience, q c.RecallQuery) ([]m.CoreMemoryIndex, error) {
	var vector string
	if len(q.Embedding) == c.ExperienceEmbeddingDim {
		var err error
		vector, err = shadowVector(q.Embedding)
		if err != nil {
			return nil, err
		}
	}
	text := strings.TrimSpace(q.Query)
	if vector == "" && text == "" {
		return nil, nil
	}
	base := " FROM core_memory_index d WHERE true" + visibleMemory
	args := audienceArgs(u)
	if pid := strings.TrimSpace(q.PersonID); pid != "" {
		base += " AND d.person_id=?"
		args = append(args, pid)
	}
	if hours := q.NormalizedTimeWindowHours(); hours > 0 {
		now := q.Now
		if now.IsZero() {
			now = effectiveNow(ctx)
		}
		base += " AND d.valid_from>=?"
		args = append(args, now.Add(-time.Duration(hours)*time.Hour))
	}
	var out []m.CoreMemoryIndex
	err := s.withScopedMemoryVectorTx(ctx, u, vector != "", func(tx *gorm.DB, _ ScopedContext) error {
		query := `WITH visible AS NOT MATERIALIZED (
 SELECT d.id,d.summary,d.embedding_half,d.updated_at,d.lex_tsv` + base + `
), semantic AS (
 SELECT id, row_number() OVER (ORDER BY embedding_half <=> NULLIF(?,'')::halfvec(1024),id) AS pos
 FROM visible WHERE ?<>'' AND embedding_half IS NOT NULL ORDER BY pos LIMIT ?
), lexical AS (
 SELECT id,row_number() OVER (ORDER BY similarity(summary,?) DESC,updated_at DESC,id) AS pos
 FROM visible WHERE ?<>'' AND (summary ILIKE ? OR lex_tsv @@ to_tsquery('simple',?)) ORDER BY pos LIMIT ?
), ranked AS (
 SELECT id,coalesce(?::float8/(?+semantic.pos),0)+coalesce(?::float8/(?+lexical.pos),0) AS score
 FROM semantic FULL JOIN lexical USING(id)
)
SELECT d.id,d.summary,d.canonical_key,d.origin,d.person_id,d.scope,d.updated_at
FROM ranked JOIN core_memory_index d USING(id) ORDER BY score DESC,d.updated_at DESC,d.id LIMIT ?`
		tokens := m.BigramTokenizer{}.Tokenize(text)
		params := make([]any, 0, len(args)+14)
		params = append(params, args...)
		params = append(params, vector, vector, c.RecallBranchTopK, text, text, "%"+escapeLikePattern(text)+"%", strings.Join(tokens[:min(len(tokens), 256)], " | "), c.RecallBranchTopK, c.DefaultRecallVectorWeight, c.RecallRRFK, c.DefaultRecallTextWeight, c.RecallRRFK, q.NormalizedLimit())
		rows, err := tx.Raw(query, params...).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v m.CoreMemoryIndex
			if err := rows.Scan(&v.ID, &v.Summary, &v.CanonicalKey, &v.Origin, &v.PersonID, &v.Scope, &v.UpdatedAt); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}
