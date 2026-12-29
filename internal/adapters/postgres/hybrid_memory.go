package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
		v, err := m.PrepareCoreMemory(u, in, now)
		if err != nil {
			return err
		}
		account, err := identity(tx, u.Account)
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
	err := s.WithScopedTx(ctx, u, func(tx *gorm.DB) error {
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
