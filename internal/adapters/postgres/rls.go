package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

// ScopedContext 表示经数据库复核后的事务局部 RLS 受众上下文。
type ScopedContext struct {
	PersonID        string
	Scope           event.Scope
	Channel         event.Channel
	ThreadID        string
	PrivateVerified bool
}

// WithScopedTx 在显式只读事务内切换至非特权角色 companion_app，
// 复核通道私聊授权并仅通过 set_config(..., true) 注入事务局部 RLS 上下文。
// 严禁使用连接级 SET 或 BeforeAcquire，确保连接池复用零跨租户串味。
func WithScopedTx(ctx context.Context, db *gorm.DB, audience p.Audience, fn func(tx *gorm.DB) error) error {
	return withScopedTx(ctx, db, audience, nil, func(tx *gorm.DB, _ ScopedContext) error {
		return fn(tx)
	})
}

// WithScopedTx 在 ShadowStore 连接上开启带 FORCE RLS 事务局部上下文的非特权只读事务。
func (s *ShadowStore) WithScopedTx(ctx context.Context, audience p.Audience, fn func(tx *gorm.DB) error) error {
	return WithScopedTx(ctx, s.db, audience, fn)
}

func (s *ShadowStore) withScopedTx(ctx context.Context, audience p.Audience, opts *sql.TxOptions, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	return withScopedTx(ctx, s.db, audience, opts, fn)
}

func withScopedTx(ctx context.Context, db *gorm.DB, audience p.Audience, opts *sql.TxOptions, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	if db == nil {
		return errors.New("数据库未初始化")
	}
	if opts == nil {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return fmt.Errorf("切换非特权角色 companion_app 失败: %w", err)
		}
		sc, err := resolveScopedContext(tx, audience)
		if err != nil {
			return err
		}
		if err := applyScopedContext(tx, sc); err != nil {
			return err
		}
		return fn(tx, sc)
	}, opts)
}

func (s *ShadowStore) withScopedVectorTx(ctx context.Context, audience p.Audience, vector bool, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	return s.withScopedTx(ctx, audience, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB, sc ScopedContext) error {
		if vector {
			var supported bool
			if err := tx.Raw("SELECT string_to_array(extversion,'.')::int[] >= ARRAY[0,8,0] FROM pg_extension WHERE extname='vector'").Row().Scan(&supported); err != nil {
				return err
			}
			if supported {
				if err := tx.Exec("SET LOCAL hnsw.iterative_scan = 'relaxed_order'").Error; err != nil {
					return err
				}
			}
		}
		return fn(tx, sc)
	})
}

// withSystemTx 在受控后台/维护事务内设置事务局部系统上下文，满足表所有者在 FORCE RLS 下的合法访问。
func (s *ShadowStore) withSystemTx(ctx context.Context, opts *sql.TxOptions, fn func(tx *gorm.DB) error) error {
	if opts == nil {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT set_config('app.system_context','shadow_write',true)").Error; err != nil {
			return err
		}
		return fn(tx)
	}, opts)
}

func resolveScopedContext(tx *gorm.DB, audience p.Audience) (ScopedContext, error) {
	sc := ScopedContext{
		PersonID: strings.TrimSpace(audience.PersonID),
		Scope:    event.ScopePublic,
		Channel:  audience.Channel,
		ThreadID: strings.TrimSpace(audience.ThreadID),
	}
	if audience.Channel.Valid() && sc.ThreadID != "" {
		sc.Scope = event.ScopeRoom
	}
	if audience.PrivateSession() && audience.AllowPrivateChannel &&
		sc.PersonID != "" && audience.Channel.Valid() && strings.TrimSpace(audience.ExternalUserID) != "" {
		var ok bool
		if err := tx.Raw(`SELECT EXISTS(
 SELECT 1 FROM person_channel_identity a
 WHERE a.channel=? AND a.external_user_id=? AND a.person_id=? AND a.allow_private_channel
)`, audience.Channel, audience.ExternalUserID, sc.PersonID).Row().Scan(&ok); err != nil {
			return ScopedContext{}, fmt.Errorf("复核受众私聊授权失败: %w", err)
		}
		if ok {
			sc.PrivateVerified = true
			if sc.PersonID == p.OwnerID {
				sc.Scope = event.ScopeSystem
			} else {
				sc.Scope = event.ScopeUserPrivate
			}
		}
	}
	return sc, nil
}

func applyScopedContext(tx *gorm.DB, sc ScopedContext) error {
	privateFlag := "false"
	if sc.PrivateVerified {
		privateFlag = "true"
	}
	return tx.Exec(`SELECT
 set_config('app.person_id', ?, true),
 set_config('app.scope', ?, true),
 set_config('app.channel', ?, true),
 set_config('app.thread_id', ?, true),
 set_config('app.private_verified', ?, true)`,
		sc.PersonID, string(sc.Scope), string(sc.Channel), sc.ThreadID, privateFlag,
	).Error
}
