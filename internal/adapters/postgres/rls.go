package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

// 装配期设置。独立 GORM 会话携带配置，不改变共享连接池或其他仓储的默认值。
type modeKey struct{}

func (s *ShadowStore) SetCrossChannelMode(mode string) {
	s.db = s.db.Session(&gorm.Session{NewDB: true, Context: context.WithValue(s.db.Statement.Context, modeKey{}, mode == "shared_all")})
}

func (s *ShadowStore) SharedAll() bool {
	if s == nil || s.db == nil || s.db.Statement == nil || s.db.Statement.Context == nil {
		return false
	}
	return s.db.Statement.Context.Value(modeKey{}) == true
}

type txContextKey int

const (
	txSimNowKey txContextKey = iota + 1
	txActorKey
)

// ScopedTxOptions 控制事务级可选仿真时钟（app.sim_now）与执行主体（app.actor）注入。
// 生产环境下保持零值，事务内均清空为空串（rmf_now() 自动退化为 now()）。
type ScopedTxOptions struct {
	SimNow *time.Time
	Actor  string
	TxOpts *sql.TxOptions
}

// WithSimNow 在测试/仿真上下文中附着虚拟时钟，由 WithScopedTx / WithGrowthTx 以事务级 set_config 注入。
func WithSimNow(ctx context.Context, now time.Time) context.Context {
	if now.IsZero() {
		return ctx
	}
	u := now.UTC()
	return context.WithValue(ctx, txSimNowKey, u)
}

// SimNowFromContext 从上下文读取测试/仿真虚拟时钟（未设置返回 nil）。
func SimNowFromContext(ctx context.Context) *time.Time {
	if ctx == nil {
		return nil
	}
	if t, ok := ctx.Value(txSimNowKey).(time.Time); ok && !t.IsZero() {
		u := t.UTC()
		return &u
	}
	return nil
}

// effectiveNow 返回上下文虚拟时钟（若存在），否则回退为真实 UTC 当前时间。
func effectiveNow(ctx context.Context) time.Time {
	if t := SimNowFromContext(ctx); t != nil {
		return t.UTC()
	}
	return time.Now().UTC()
}

// WithTxActor 在测试/系统上下文中附着事务级 app.actor 标识。
func WithTxActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, txActorKey, strings.TrimSpace(actor))
}

// TxActorFromContext 从上下文读取事务级 app.actor（未设置返回空串）。
func TxActorFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(txActorKey).(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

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
	return WithScopedTxOptions(ctx, db, audience, ScopedTxOptions{}, fn)
}

// WithScopedTxOptions 在 WithScopedTx 基础上支持可选事务级 app.sim_now 与 app.actor 注入。
func WithScopedTxOptions(ctx context.Context, db *gorm.DB, audience p.Audience, cfg ScopedTxOptions, fn func(tx *gorm.DB) error) error {
	return withScopedTxOptions(ctx, db, audience, cfg, func(tx *gorm.DB, _ ScopedContext) error {
		return fn(tx)
	})
}

// WithScopedTx 在 ShadowStore 连接上开启带 FORCE RLS 事务局部上下文的非特权只读事务。
func (s *ShadowStore) WithScopedTx(ctx context.Context, audience p.Audience, fn func(tx *gorm.DB) error) error {
	return WithScopedTx(ctx, s.db, audience, fn)
}

// WithScopedTxOptions 在 ShadowStore 连接上开启带可选 sim_now/actor 注入的非特权只读事务。
func (s *ShadowStore) WithScopedTxOptions(ctx context.Context, audience p.Audience, cfg ScopedTxOptions, fn func(tx *gorm.DB) error) error {
	return WithScopedTxOptions(ctx, s.db, audience, cfg, fn)
}

func (s *ShadowStore) withScopedTx(ctx context.Context, audience p.Audience, opts *sql.TxOptions, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	return withScopedTxCore(ctx, s.db, audience, ScopedTxOptions{TxOpts: opts}, false, fn)
}

func (s *ShadowStore) withScopedMemoryTx(ctx context.Context, audience p.Audience, opts *sql.TxOptions, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	return withScopedTxCore(ctx, s.db, audience, ScopedTxOptions{TxOpts: opts}, true, fn)
}

func withScopedTxOptions(ctx context.Context, db *gorm.DB, audience p.Audience, cfg ScopedTxOptions, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	return withScopedTxCore(ctx, db, audience, cfg, false, fn)
}

func withScopedTxCore(ctx context.Context, db *gorm.DB, audience p.Audience, cfg ScopedTxOptions, allowSharedAllRole bool, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	if db == nil {
		return errors.New("数据库未初始化")
	}
	opts := cfg.TxOpts
	if opts == nil {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}
	}
	simNow := cfg.SimNow
	if simNow == nil {
		simNow = SimNowFromContext(ctx)
	}
	actor := strings.TrimSpace(cfg.Actor)
	if actor == "" {
		actor = TxActorFromContext(ctx)
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return fmt.Errorf("切换非特权角色 companion_app 失败: %w", err)
		}
		sc, err := resolveScopedContext(tx, audience)
		if err != nil {
			return err
		}
		if err := applyScopedContext(tx, sc, simNow, actor); err != nil {
			return err
		}
		mode := "scheme_c"
		privateQQ := audience.PrivateSession() && audience.Channel == event.ChannelQQ && sc.ThreadID != "" && strings.TrimSpace(audience.ExternalUserID) != ""
		// 直播和评论仅在有真实线程的公开房间中启用共享角色。
		publicAudience := !audience.IsPrivate && (sc.Channel != event.ChannelLive && sc.Channel != event.ChannelComment || sc.Scope == event.ScopeRoom)
		if allowSharedAllRole && db.Statement.Context.Value(modeKey{}) == true && (publicAudience || sc.PrivateVerified || privateQQ) {
			mode = "shared_all"
		}
		var sharedDMPersonID string
		if mode == "shared_all" && privateQQ && !sc.PrivateVerified {
			var pid string
			err := tx.Raw(`SELECT person_id FROM person_channel_identity WHERE channel=? AND external_user_id=?`,
				event.ChannelQQ, strings.TrimSpace(audience.ExternalUserID)).Row().Scan(&pid)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("复核普通 QQ 私聊身份失败: %w", err)
			}
			pid = strings.TrimSpace(pid)
			if pid != "" && pid != p.OwnerID {
				sharedDMPersonID = pid
			}
		}
		if err := tx.Exec("SELECT set_config('app.cross_channel_mode',?,true),set_config('app.is_private',?::boolean::text,true),set_config('app.shared_dm_person_id',?,true)", mode, privateQQ, sharedDMPersonID).Error; err != nil {
			return fmt.Errorf("设置跨渠道模式: %w", err)
		}
		if err := tx.Exec(`SELECT set_config('app.trusted_owner_room', EXISTS(SELECT 1 FROM trusted_owner_rooms WHERE enabled AND channel=? AND thread_id=?)::text,true)`, sc.Channel, sc.ThreadID).Error; err != nil {
			return fmt.Errorf("复核可信房间失败: %w", err)
		}
		if allowSharedAllRole && mode == "shared_all" {
			if err := tx.Exec("SET LOCAL ROLE NONE").Error; err != nil {
				return fmt.Errorf("重置事务角色失败: %w", err)
			}
			if err := tx.Exec("SET LOCAL ROLE companion_shared_all").Error; err != nil {
				return fmt.Errorf("切换非特权角色 companion_shared_all 失败: %w", err)
			}
		}
		return fn(tx, sc)
	}, opts)
}

func (s *ShadowStore) withScopedVectorTx(ctx context.Context, audience p.Audience, vector bool, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	return s.withScopedVectorTxCore(ctx, audience, vector, false, fn)
}

func (s *ShadowStore) withScopedMemoryVectorTx(ctx context.Context, audience p.Audience, vector bool, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	return s.withScopedVectorTxCore(ctx, audience, vector, true, fn)
}

func (s *ShadowStore) withScopedVectorTxCore(ctx context.Context, audience p.Audience, vector, allowSharedAllRole bool, fn func(tx *gorm.DB, sc ScopedContext) error) error {
	return withScopedTxCore(ctx, s.db, audience, ScopedTxOptions{TxOpts: &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}}, allowSharedAllRole, func(tx *gorm.DB, sc ScopedContext) error {
		if vector {
			var supported bool
			if err := tx.Raw("SELECT string_to_array(extversion,'.')::int[] >= ARRAY[0,8,0] FROM pg_extension WHERE extname='vector'").Row().Scan(&supported); err != nil {
				return err
			}
			if supported {
				if err := tx.Exec("SET LOCAL hnsw.ef_search = 150").Error; err != nil {
					return err
				}
				if err := tx.Exec("SET LOCAL hnsw.iterative_scan = 'relaxed_order'").Error; err != nil {
					return err
				}
			}
		}
		return fn(tx, sc)
	})
}

// WithSystemTxOptions 在受控后台/维护事务内设置 app.system_context='shadow_write' 及可选 sim_now/actor。
func WithSystemTxOptions(ctx context.Context, db *gorm.DB, cfg ScopedTxOptions, fn func(tx *gorm.DB) error) error {
	if db == nil {
		return errors.New("数据库未初始化")
	}
	opts := cfg.TxOpts
	if opts == nil {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	simNow := cfg.SimNow
	if simNow == nil {
		simNow = SimNowFromContext(ctx)
	}
	actor := strings.TrimSpace(cfg.Actor)
	if actor == "" {
		actor = TxActorFromContext(ctx)
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT
 set_config('app.system_context', 'shadow_write', true),
 set_config('app.sim_now', ?, true),
 set_config('app.actor', ?, true)`,
			formatSimNow(simNow), actor,
		).Error; err != nil {
			return err
		}
		return fn(tx)
	}, opts)
}

// WithGrowthTx 在受控成长服务事务内强制设置 app.system_context='shadow_write' 与 app.actor='growth_service'，
// 触发数据库层 trg_guard_l0_persona 物理保护，并支持可选测试/仿真时钟注入。
func WithGrowthTx(ctx context.Context, db *gorm.DB, simNow *time.Time, fn func(tx *gorm.DB) error) error {
	return WithSystemTxOptions(ctx, db, ScopedTxOptions{
		SimNow: simNow,
		Actor:  "growth_service",
	}, fn)
}

// withSystemTx 在受控后台/维护事务内设置事务局部系统上下文，满足表所有者在 FORCE RLS 下的合法访问。
func (s *ShadowStore) withSystemTx(ctx context.Context, opts *sql.TxOptions, fn func(tx *gorm.DB) error) error {
	return WithSystemTxOptions(ctx, s.db, ScopedTxOptions{TxOpts: opts}, fn)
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

func formatSimNow(simNow *time.Time) string {
	if simNow == nil || simNow.IsZero() {
		return ""
	}
	return simNow.UTC().Format(time.RFC3339Nano)
}

func applyScopedContext(tx *gorm.DB, sc ScopedContext, simNow *time.Time, actor string) error {
	privateFlag := "false"
	if sc.PrivateVerified {
		privateFlag = "true"
	}
	return tx.Exec(`SELECT
 set_config('app.person_id', ?, true),
 set_config('app.scope', ?, true),
 set_config('app.channel', ?, true),
 set_config('app.thread_id', ?, true),
 set_config('app.private_verified', ?, true),
 set_config('app.sim_now', ?, true),
 set_config('app.actor', ?, true)`,
		sc.PersonID, string(sc.Scope), string(sc.Channel), sc.ThreadID, privateFlag,
		formatSimNow(simNow), strings.TrimSpace(actor),
	).Error
}
