package postgres

import (
	"context"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"gorm.io/gorm"
)

// InjectionStore 实现 corecontext.InjectionStore。
type InjectionStore struct{ db *gorm.DB }

type injectionRow struct {
	ID        string
	ThreadID  string
	Kind      string
	Content   string
	Actor     string
	CreatedAt time.Time
	UpdatedAt time.Time
	ExpiresAt time.Time
	RevokedAt *time.Time
}

func (r injectionRow) toDomain() corecontext.TemporaryInjection {
	return corecontext.TemporaryInjection{
		ID:        r.ID,
		ThreadID:  r.ThreadID,
		Kind:      corecontext.InjectionKind(r.Kind),
		Content:   r.Content,
		Actor:     r.Actor,
		CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt,
		ExpiresAt: r.ExpiresAt,
		RevokedAt: r.RevokedAt,
	}
}

// SaveInjection 保存或更新临时注入。
func (s *InjectionStore) SaveInjection(ctx context.Context, inj corecontext.TemporaryInjection) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		previous, err := lockInjection(tx, inj.ID)
		if err != nil {
			return err
		}
		if previous.ID == "" {
			return tx.Exec(`INSERT INTO temporary_injection(
				id,thread_id,kind,content,actor,created_at,updated_at,expires_at,revoked_at
			) VALUES (?,?,?,?,?,?,?,?,?)`,
				inj.ID, inj.ThreadID, string(inj.Kind), inj.Content, inj.Actor, inj.CreatedAt,
				inj.UpdatedAt, inj.ExpiresAt, inj.RevokedAt).Error
		}
		if previous.RevokedAt != nil || inj.UpdatedAt.Before(previous.UpdatedAt) {
			return corecontext.ErrInjectionConflict
		}
		if err := archiveInjection(tx, previous, inj.UpdatedAt, "edited"); err != nil {
			return err
		}
		return tx.Exec(`UPDATE temporary_injection
			SET thread_id=?, kind=?, content=?, actor=?, updated_at=?, expires_at=? WHERE id=?`,
			inj.ThreadID, string(inj.Kind), inj.Content, inj.Actor, inj.UpdatedAt, inj.ExpiresAt, inj.ID).Error
	})
}

func lockInjection(tx *gorm.DB, id string) (corecontext.TemporaryInjection, error) {
	var row injectionRow
	err := tx.Raw(`SELECT id,thread_id,kind,content,actor,created_at,updated_at,expires_at,revoked_at
		FROM temporary_injection WHERE id=? FOR UPDATE`, id).Scan(&row).Error
	return row.toDomain(), err
}

func archiveInjection(tx *gorm.DB, previous corecontext.TemporaryInjection, until time.Time, reason string) error {
	version, ok := previous.ClosedVersion(until, reason)
	if !ok {
		return nil
	}
	return tx.Exec(`INSERT INTO temporary_injection_history
		(injection_id,thread_id,kind,content,started_at,ended_at,end_reason) VALUES (?,?,?,?,?,?,?)`,
		version.InjectionID, version.ThreadID, string(version.Kind), version.Content,
		version.StartedAt, version.EndedAt, version.EndReason).Error
}

// GetInjection 返回单条临时注入。
func (s *InjectionStore) GetInjection(ctx context.Context, id string) (corecontext.TemporaryInjection, error) {
	var row injectionRow
	if err := s.db.WithContext(ctx).Raw(`SELECT id,thread_id,kind,content,actor,created_at,updated_at,expires_at,revoked_at
		FROM temporary_injection WHERE id=?`, id).Scan(&row).Error; err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	if row.ID == "" {
		return corecontext.TemporaryInjection{}, corecontext.ErrInjectionNotFound
	}
	return row.toDomain(), nil
}

// ListActiveInjections 按 thread_id 严格返回当前生效中的临时注入。
func (s *InjectionStore) ListActiveInjections(ctx context.Context, threadID string, now time.Time) ([]corecontext.TemporaryInjection, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return []corecontext.TemporaryInjection{}, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var rows []injectionRow
	if err := s.db.WithContext(ctx).Raw(`SELECT id,thread_id,kind,content,actor,created_at,updated_at,expires_at,revoked_at
		FROM temporary_injection
		WHERE thread_id=? AND revoked_at IS NULL AND updated_at <= ? AND expires_at > ?
		ORDER BY created_at ASC, id ASC LIMIT 20`, threadID, now.UTC(), now.UTC()).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]corecontext.TemporaryInjection, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

// ListInjections 返回临时注入列表，可选按 thread_id 过滤。
func (s *InjectionStore) ListInjections(ctx context.Context, threadID string, limit int) ([]corecontext.TemporaryInjection, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	threadID = strings.TrimSpace(threadID)
	sql := `SELECT id,thread_id,kind,content,actor,created_at,updated_at,expires_at,revoked_at FROM temporary_injection`
	args := []any{}
	if threadID != "" {
		sql += " WHERE thread_id=?"
		args = append(args, threadID)
	}
	sql += " ORDER BY updated_at DESC, id DESC LIMIT ?"
	args = append(args, limit)
	var rows []injectionRow
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]corecontext.TemporaryInjection, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

// RevokeInjection 立即撤回临时注入。
func (s *InjectionStore) RevokeInjection(ctx context.Context, id string, at time.Time) (corecontext.TemporaryInjection, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = at.UTC()
	var result corecontext.TemporaryInjection
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = lockInjection(tx, id)
		if err != nil {
			return err
		}
		if result.ID == "" {
			return corecontext.ErrInjectionNotFound
		}
		if result.RevokedAt != nil {
			return nil
		}
		if err := archiveInjection(tx, result, at, "revoked"); err != nil {
			return err
		}
		result.RevokedAt, result.UpdatedAt = &at, at
		return tx.Exec(`UPDATE temporary_injection SET revoked_at=?, updated_at=? WHERE id=?`, at, at, id).Error
	})
	return result, err
}

// ListInjectionHistory 返回指定场景的归档版本和尚未编辑的自然到期版本。
func (s *InjectionStore) ListInjectionHistory(ctx context.Context, threadID string, now time.Time, limit int) ([]corecontext.InjectionVersion, error) {
	threadID = strings.TrimSpace(threadID)
	out := []corecontext.InjectionVersion{}
	if threadID == "" {
		return out, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	err := s.db.WithContext(ctx).Raw(`
		SELECT injection_id,thread_id,kind,content,started_at,ended_at,end_reason
		FROM temporary_injection_history WHERE thread_id=? AND ended_at <= ?
		UNION ALL
		SELECT id,thread_id,kind,content,updated_at,expires_at,'expired'
		FROM temporary_injection WHERE thread_id=? AND revoked_at IS NULL AND expires_at <= ? AND expires_at > updated_at
		ORDER BY ended_at DESC, injection_id DESC LIMIT ?
	`, threadID, now.UTC(), threadID, now.UTC(), limit).Scan(&out).Error
	return out, err
}

var _ corecontext.InjectionStore = (*InjectionStore)(nil)
