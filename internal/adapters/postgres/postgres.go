// Package postgres 实现新架构的 GORM/pgx repository 与 baseline migration。
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// PoolOptions 是连接池参数。
type PoolOptions struct {
	MaxOpen     int
	MaxIdle     int
	MaxLifetime time.Duration
}

// Store 汇总新架构 PostgreSQL repository。
type Store struct {
	DB           *gorm.DB
	Events       *EventStore
	Scenes       *SceneStore
	Self         *SelfStore
	Memory       *MemoryStore
	Actions      *ActionStore
	Attention    *AttentionStore
	Contexts     *ContextStore
	Injections   *InjectionStore
	Operator     *OperatorStore
	Audit        *AuditStore
	Usage        *UsageStore
	Social       *SocialStore
	Jobs         *JobStore
	Viewer       *ViewerStore
	Perception   *PerceptionStore
	LegacyImport *LegacyImportStore
	ChannelModes *ChannelModeStore
	Continuity   *ContinuityStore
	Growth       *GrowthStore
}

// Open 连接 PostgreSQL 17+；错误不包含 DSN。
func Open(ctx context.Context, dsn string, timeout time.Duration, opts PoolOptions) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("数据库 DSN 不能为空")
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if opts.MaxOpen <= 0 {
		opts.MaxOpen = 20
	}
	if opts.MaxIdle <= 0 {
		opts.MaxIdle = 10
	}
	if opts.MaxLifetime <= 0 {
		opts.MaxLifetime = 30 * time.Minute
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("解析数据库连接配置失败")
	}
	cfg.ConnectTimeout = timeout
	pool := stdlib.OpenDB(*cfg)
	pool.SetMaxOpenConns(opts.MaxOpen)
	pool.SetMaxIdleConns(opts.MaxIdle)
	pool.SetConnMaxLifetime(opts.MaxLifetime)
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent), DisableAutomaticPing: true,
	})
	if err != nil {
		_ = pool.Close()
		return nil, errors.New("初始化数据库 GORM 失败")
	}
	check, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := pool.PingContext(check); err != nil {
		_ = pool.Close()
		return nil, errors.New("连接数据库失败")
	}
	var version int
	if err := db.WithContext(check).Raw("SELECT current_setting('server_version_num')::int").Scan(&version).Error; err != nil {
		_ = pool.Close()
		return nil, errors.New("读取数据库版本失败")
	}
	if version < 170000 {
		_ = pool.Close()
		return nil, fmt.Errorf("需要 PostgreSQL 17+，当前 %d", version)
	}
	var ctype string
	if err := pool.QueryRowContext(check, "SELECT datctype FROM pg_database WHERE datname=current_database()").Scan(&ctype); err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("读取 LC_CTYPE 失败: %w", err)
	}
	if ctype != "C.UTF-8" && ctype != "zh_CN.UTF-8" {
		_ = pool.Close()
		return nil, fmt.Errorf("LC_CTYPE 必须为 C.UTF-8 或 zh_CN.UTF-8，当前 %q", ctype)
	}
	return NewStore(db), nil
}

// NewStore 从现有 GORM 连接构造 repository 集合。
func NewStore(db *gorm.DB) *Store {
	return &Store{
		DB: db, Events: &EventStore{db: db}, Scenes: &SceneStore{db: db},
		Self: &SelfStore{db: db}, Memory: &MemoryStore{db: db}, Actions: &ActionStore{db: db},
		Attention: &AttentionStore{db: db}, Contexts: &ContextStore{db: db}, Injections: &InjectionStore{db: db},
		Operator: &OperatorStore{db: db}, Audit: &AuditStore{db: db}, Usage: &UsageStore{db: db}, Social: &SocialStore{db: db},
		Jobs:         &JobStore{db: db},
		Viewer:       &ViewerStore{db: db},
		Perception:   &PerceptionStore{db: db},
		LegacyImport: &LegacyImportStore{db: db},
		ChannelModes: &ChannelModeStore{db: db},
		Continuity:   &ContinuityStore{db: db},
		Growth:       &GrowthStore{db: db},
	}
}

// Close 释放连接池。
func (s *Store) Close() error {
	if s == nil || s.DB == nil {
		return nil
	}
	pool, err := s.DB.DB()
	if err != nil {
		return errors.New("获取数据库连接池失败")
	}
	return pool.Close()
}

// Ping 检查数据库。
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.DB == nil {
		return errors.New("数据库未初始化")
	}
	pool, err := s.DB.DB()
	if err != nil {
		return errors.New("获取数据库连接池失败")
	}
	return pool.PingContext(ctx)
}
