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
	p "RaiseMyFish/internal/core/person"
)

var _ c.ExperienceService = (*ShadowStore)(nil)

// ExperienceService 为 cog_experience 提供带反回声室门禁与隐私下推的 PG17 读写服务。
type ExperienceService struct {
	*ShadowStore
}

// NewExperienceService 基于共享事务边界的 ShadowStore 构造经历读写服务。
func NewExperienceService(store *ShadowStore) *ExperienceService {
	return &ExperienceService{ShadowStore: store}
}

// IngestExperience 在同一事务内完成墓碑核查、身份外键幂等确保、幂等写入与水位线单调推进。
func (s *ShadowStore) IngestExperience(ctx context.Context, in c.ExperienceIngestInput) (c.ExperienceIngestResult, error) {
	norm, err := in.Validate()
	if err != nil {
		return c.ExperienceIngestResult{}, err
	}
	var vectorLiteral string
	if len(norm.Embedding) > 0 {
		vectorLiteral, err = shadowVector(norm.Embedding)
		if err != nil {
			return c.ExperienceIngestResult{}, fmt.Errorf("%w: %w", c.ErrInvalidEmbedding, err)
		}
	}

	var result c.ExperienceIngestResult
	err = s.write(ctx, func(tx *gorm.DB) error {
		var blocked bool
		if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM cog_redaction_tombstone WHERE source_event_id=?)", norm.SourceEventID).Row().Scan(&blocked); err != nil {
			return fmt.Errorf("检查墓碑状态失败: %w", err)
		}
		if blocked {
			return fmt.Errorf("%w: %s", c.ErrTombstoneBlocked, norm.SourceEventID)
		}

		existing, found, err := findExperienceBySourceOrSeq(tx, norm.SourceEventID, norm.SourceSeq)
		if err != nil {
			return err
		}
		if found {
			if existing.Status != c.Active {
				return fmt.Errorf("%w: 经历 %s 已非活跃状态(%s)", c.ErrTombstoneBlocked, existing.ID, existing.Status)
			}
			if err := norm.MatchExistingExperience(existing); err != nil {
				return err
			}
			wm, err := advanceFastWatermarkTx(tx, existing.SourceSeq)
			if err != nil {
				return err
			}
			result = c.ExperienceIngestResult{
				Experience: existing,
				Inserted:   false,
				Watermark:  wm,
			}
			return nil
		}

		var idExists bool
		if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM cog_experience WHERE id=?)", norm.ID).Row().Scan(&idExists); err != nil {
			return fmt.Errorf("检查经历 ID 唯一性失败: %w", err)
		}
		if idExists {
			return fmt.Errorf("经历 ID 冲突: %w", c.ErrConflict)
		}

		ident, err := ensureIdentityTx(tx, norm.Original, norm.PersonID, norm.BindingVersion)
		if err != nil {
			return err
		}

		access := norm.Access
		if access.Scope == event.ScopeUserPrivate && access.OwnerPersonID == "" {
			access.OwnerPersonID = ident.PersonID
		}
		if access.Scope == event.ScopeRoom && access.Channel == "" {
			access.Channel = norm.Original.Channel
		}
		occurredAt := norm.OccurredAt
		if occurredAt.IsZero() {
			occurredAt = time.Now().UTC().Truncate(time.Microsecond)
		}

		ev := c.ExperienceEvent{
			ID:                norm.ID,
			SourceEventID:     norm.SourceEventID,
			SourceSeq:         norm.SourceSeq,
			OccurredAt:        occurredAt,
			Original:          norm.Original,
			PersonID:          ident.PersonID,
			BindingVersion:    ident.Version,
			Access:            access,
			EventAuthenticity: norm.EventAuthenticity,
			ClaimVeracity:     norm.ClaimVeracity,
			SourceType:        norm.SourceType,
			Status:            c.Active,
			ReceiptID:         norm.ReceiptID,
			SupersedesID:      norm.SupersedesID,
			Body:              norm.Body,
		}
		if !ev.Valid() {
			return errors.New("经历字段组合无效")
		}
		if ev.SupersedesID != "" {
			var ok bool
			if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM cog_experience WHERE id=? AND source_seq<? AND scope=? AND owner_person_id=? AND thread_id=? AND channel=?)`,
				ev.SupersedesID, ev.SourceSeq, ev.Scope, ev.OwnerPersonID, ev.ThreadID, ev.Channel).Row().Scan(&ok); err != nil {
				return fmt.Errorf("校验更正链失败: %w", err)
			}
			if !ok {
				return errors.New("更正链无效")
			}
		}

		if vectorLiteral != "" {
			if err := tx.Exec("INSERT INTO cog_experience ("+experienceFields+",embedding) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?::vector)",
				ev.ID, ev.SourceEventID, ev.SourceSeq, ev.Original.Channel, ev.Original.ExternalUserID, ev.PersonID, ev.BindingVersion,
				ev.Scope, ev.OwnerPersonID, ev.ThreadID, ev.Channel,
				ev.EventAuthenticity, ev.ClaimVeracity, ev.SourceType, ev.Status, ev.ReceiptID, ev.SupersedesID, ev.Body, ev.OccurredAt, vectorLiteral).Error; err != nil {
				return fmt.Errorf("写入带向量经历失败: %w", err)
			}
		} else {
			if err := tx.Exec("INSERT INTO cog_experience ("+experienceFields+",embedding) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,NULL)",
				ev.ID, ev.SourceEventID, ev.SourceSeq, ev.Original.Channel, ev.Original.ExternalUserID, ev.PersonID, ev.BindingVersion,
				ev.Scope, ev.OwnerPersonID, ev.ThreadID, ev.Channel,
				ev.EventAuthenticity, ev.ClaimVeracity, ev.SourceType, ev.Status, ev.ReceiptID, ev.SupersedesID, ev.Body, ev.OccurredAt).Error; err != nil {
				return fmt.Errorf("写入经历失败: %w", err)
			}
		}

		wm, err := advanceFastWatermarkTx(tx, ev.SourceSeq)
		if err != nil {
			return err
		}
		result = c.ExperienceIngestResult{
			Experience: ev,
			Inserted:   true,
			Watermark:  wm,
		}
		return nil
	})
	if err != nil {
		return c.ExperienceIngestResult{}, err
	}
	return result, nil
}

// findExperienceBySourceOrSeq 按 source_event_id 或 source_seq 检查既有记录，防止静默键冲突。
func findExperienceBySourceOrSeq(tx *gorm.DB, sourceEventID string, sourceSeq int64) (c.ExperienceEvent, bool, error) {
	rows, err := tx.Raw("SELECT "+experienceFields+" FROM cog_experience WHERE source_event_id=? OR source_seq=? LIMIT 2", sourceEventID, sourceSeq).Rows()
	if err != nil {
		return c.ExperienceEvent{}, false, fmt.Errorf("查询经历幂等键失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var matched []c.ExperienceEvent
	for rows.Next() {
		ev, err := scanExperience(rows)
		if err != nil {
			return c.ExperienceEvent{}, false, fmt.Errorf("扫描经历幂等记录失败: %w", err)
		}
		matched = append(matched, ev)
	}
	if err := rows.Err(); err != nil {
		return c.ExperienceEvent{}, false, fmt.Errorf("遍历经历幂等记录失败: %w", err)
	}
	if len(matched) == 0 {
		return c.ExperienceEvent{}, false, nil
	}
	if len(matched) == 1 && matched[0].SourceEventID == sourceEventID && matched[0].SourceSeq == sourceSeq {
		return matched[0], true, nil
	}
	return c.ExperienceEvent{}, false, fmt.Errorf("经历 source_event_id 或 source_seq 与既有记录冲突: %w", c.ErrConflict)
}

// ensureIdentityTx 在同一事务内幂等确保 person_entity 与 person_channel_identity 存在：
// - 既有账号严禁修改 allow_private_channel；
// - 未绑定账号禁止指定非空 personID（防止绕过治理静默合户或提权至 person:owner），仅分配全新陌生人主体。
func ensureIdentityTx(tx *gorm.DB, account p.Account, personID string, bindingVersion uint64) (p.ChannelIdentity, error) {
	existing, err := identity(tx, account)
	if err == nil {
		if personID != "" && existing.PersonID != personID {
			return p.ChannelIdentity{}, fmt.Errorf("经历归属主体与现有账号绑定不一致: %w", c.ErrConflict)
		}
		if bindingVersion != 0 && existing.Version != bindingVersion {
			return p.ChannelIdentity{}, fmt.Errorf("经历绑定版本与现有账号不一致: %w", c.ErrConflict)
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return p.ChannelIdentity{}, fmt.Errorf("读取账号身份失败: %w", err)
	}
	if personID != "" {
		return p.ChannelIdentity{}, fmt.Errorf("未绑定账号禁止直接指定主体 %s，请先经身份治理绑定: %w", personID, c.ErrConflict)
	}
	if bindingVersion != 0 && bindingVersion != 1 {
		return p.ChannelIdentity{}, fmt.Errorf("新建账号初始绑定版本必须为 1: %w", c.ErrConflict)
	}
	targetPerson := "person:" + id.New("p")
	if err := createPerson(tx, targetPerson, "stranger"); err != nil {
		return p.ChannelIdentity{}, fmt.Errorf("创建主体记录失败: %w", err)
	}
	if err := tx.Exec(`INSERT INTO person_channel_identity(channel,external_user_id,person_id,version,allow_private_channel)
 VALUES (?,?,?,1,false)`, account.Channel, account.ExternalUserID, targetPerson).Error; err != nil {
		return p.ChannelIdentity{}, fmt.Errorf("创建通道身份失败: %w", err)
	}
	created, err := identity(tx, account)
	if err != nil {
		return p.ChannelIdentity{}, fmt.Errorf("复核通道身份失败: %w", err)
	}
	if created.PersonID != targetPerson || created.Version != 1 || created.AllowPrivateChannel {
		return p.ChannelIdentity{}, fmt.Errorf("新建通道身份复核异常: %w", c.ErrConflict)
	}
	return created, nil
}

// advanceFastWatermarkTx 在事务内仅单调推进 fast_seq，保持既有 safe_seq 不变。
func advanceFastWatermarkTx(tx *gorm.DB, seq int64) (c.WatermarkState, error) {
	var wm c.WatermarkState
	err := tx.Raw(`INSERT INTO cog_shadow_watermark(fast_seq,safe_seq) VALUES (?,0)
 ON CONFLICT(singleton) DO UPDATE SET
  fast_seq = GREATEST(cog_shadow_watermark.fast_seq, excluded.fast_seq)
 RETURNING fast_seq, safe_seq`, seq).Row().Scan(&wm.FastSeq, &wm.SafeSeq)
	if err != nil {
		return c.WatermarkState{}, fmt.Errorf("推进影子 fast_seq 水位线失败: %w", err)
	}
	return wm, nil
}

// QueryExperiences 将隐私边界（status='active' + visibleShadow）直接下推至 SQL 查询内部，
// 支持按 PersonID、ThreadID、时间窗与文本子串/trgm 过滤，按 occurred_at DESC, source_seq DESC 排序。
func (s *ShadowStore) QueryExperiences(ctx context.Context, q c.ExperienceQuery) ([]c.ExperienceEvent, error) {
	var sb strings.Builder
	sb.WriteString("SELECT ")
	sb.WriteString(experienceFields)
	sb.WriteString(" FROM cog_experience d WHERE true")
	sb.WriteString(visibleShadow)

	args := audienceArgs(q.Audience)
	if personID := strings.TrimSpace(q.PersonID); personID != "" {
		sb.WriteString(" AND d.person_id=?")
		args = append(args, personID)
	}
	if threadID := strings.TrimSpace(q.ThreadID); threadID != "" {
		sb.WriteString(" AND d.thread_id=?")
		args = append(args, threadID)
	}
	if !q.Since.IsZero() {
		sb.WriteString(" AND d.occurred_at>=?")
		args = append(args, q.Since.UTC())
	}
	if !q.Until.IsZero() {
		sb.WriteString(" AND d.occurred_at<=?")
		args = append(args, q.Until.UTC())
	}
	if text := strings.TrimSpace(q.Text); text != "" {
		sb.WriteString(` AND d.body ILIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLikePattern(text)+"%")
	}
	sb.WriteString(" ORDER BY d.occurred_at DESC, d.source_seq DESC LIMIT ?")
	args = append(args, q.NormalizedLimit())

	out := make([]c.ExperienceEvent, 0)
	err := s.WithScopedTx(ctx, q.Audience, func(tx *gorm.DB) error {
		rows, err := tx.Raw(sb.String(), args...).Rows()
		if err != nil {
			return fmt.Errorf("查询影子经历失败: %w", err)
		}
		defer func() { _ = rows.Close() }()

		for rows.Next() {
			ev, err := scanExperience(rows)
			if err != nil {
				return fmt.Errorf("扫描影子经历失败: %w", err)
			}
			out = append(out, ev)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("遍历影子经历失败: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func escapeLikePattern(text string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(text)
}
