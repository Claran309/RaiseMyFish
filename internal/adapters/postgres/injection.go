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
	return s.db.WithContext(ctx).Exec(`INSERT INTO temporary_injection(
		id,thread_id,kind,content,actor,created_at,updated_at,expires_at,revoked_at
	) VALUES (?,?,?,?,?,?,?,?,?)
	ON CONFLICT (id) DO UPDATE SET
		thread_id=EXCLUDED.thread_id,kind=EXCLUDED.kind,content=EXCLUDED.content,
		actor=EXCLUDED.actor,updated_at=EXCLUDED.updated_at,expires_at=EXCLUDED.expires_at,
		revoked_at=EXCLUDED.revoked_at`,
		inj.ID, inj.ThreadID, string(inj.Kind), inj.Content, inj.Actor,
		inj.CreatedAt, inj.UpdatedAt, inj.ExpiresAt, inj.RevokedAt).Error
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
		WHERE thread_id=? AND revoked_at IS NULL AND expires_at > ?
		ORDER BY created_at ASC, id ASC LIMIT 20`, threadID, now.UTC()).Scan(&rows).Error; err != nil {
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
	result := s.db.WithContext(ctx).Exec(`UPDATE temporary_injection
		SET revoked_at=COALESCE(revoked_at, ?), updated_at=?
		WHERE id=?`, at, at, id)
	if result.Error != nil {
		return corecontext.TemporaryInjection{}, result.Error
	}
	if result.RowsAffected == 0 {
		return corecontext.TemporaryInjection{}, corecontext.ErrInjectionNotFound
	}
	return s.GetInjection(ctx, id)
}

var _ corecontext.InjectionStore = (*InjectionStore)(nil)
