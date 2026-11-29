package postgres

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
)

//go:embed schema/*.sql
var schemaFiles embed.FS

type migration struct {
	Version  int64
	Name     string
	SQL      string
	Checksum string
}

// Migrate 只允许对名字含 _refactor/_test 的数据库执行 baseline DDL。
func Migrate(ctx context.Context, db *gorm.DB) error {
	if err := ensureSafeDatabase(ctx, db); err != nil {
		return err
	}
	steps, err := migrations()
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "refactor:migrate").Error; err != nil {
			return err
		}
		if err := tx.Exec(`CREATE TABLE IF NOT EXISTS refactor_schema_migrations (
			version BIGINT PRIMARY KEY,
			name TEXT NOT NULL,
			checksum TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`).Error; err != nil {
			return err
		}
		var rows []struct {
			Version  int64
			Checksum string
		}
		if err := tx.Raw("SELECT version, checksum FROM refactor_schema_migrations ORDER BY version").Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) > len(steps) {
			return errors.New("迁移账本包含未知版本")
		}
		for i, row := range rows {
			if row.Version != steps[i].Version || row.Checksum != steps[i].Checksum {
				return fmt.Errorf("迁移 %d checksum 不匹配", row.Version)
			}
		}
		for _, step := range steps[len(rows):] {
			if err := tx.Exec(step.SQL).Error; err != nil {
				return fmt.Errorf("应用迁移 %d 失败：%w", step.Version, err)
			}
			if err := tx.Exec("INSERT INTO refactor_schema_migrations(version,name,checksum) VALUES (?,?,?)",
				step.Version, step.Name, step.Checksum).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// Ready 验证 baseline 已应用且核心表存在。
func Ready(ctx context.Context, db *gorm.DB) error {
	var count int
	if err := db.WithContext(ctx).Raw(`
		SELECT count(*) FROM information_schema.tables
		WHERE table_schema = current_schema()
		  AND table_name IN ('event_log','room_scene','action','receipt','memory_item','presence_interval')
	`).Scan(&count).Error; err != nil {
		return fmt.Errorf("检查数据库表失败：%w", err)
	}
	if count != 6 {
		return errors.New("数据库尚未迁移到新 baseline")
	}
	var applied int
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM refactor_schema_migrations").Scan(&applied).Error; err != nil {
		return errors.New("迁移账本不存在")
	}
	steps, err := migrations()
	if err != nil {
		return err
	}
	if applied != len(steps) {
		return errors.New("数据库迁移版本不完整")
	}
	return nil
}

// LegacyImportReady 验证旧记忆增量迁移所需的最小表集已就绪，
// 不要求目标库提前应用与长期记忆无关的后续通道/游标迁移。
func LegacyImportReady(ctx context.Context, db *gorm.DB) error {
	var count int
	if err := db.WithContext(ctx).Raw(`
		SELECT count(*) FROM information_schema.tables
		WHERE table_schema = current_schema()
		  AND table_name IN ('memory_item','memory_evidence','viewer_profile','legacy_import_record')
	`).Scan(&count).Error; err != nil {
		return fmt.Errorf("检查旧记忆迁移目标表失败：%w", err)
	}
	if count != 4 {
		return errors.New("数据库缺少旧记忆迁移所需的目标表")
	}
	return nil
}

func ensureSafeDatabase(ctx context.Context, db *gorm.DB) error {
	var name string
	if err := db.WithContext(ctx).Raw("SELECT current_database()").Scan(&name).Error; err != nil {
		return errors.New("无法确认当前数据库名")
	}
	if !strings.Contains(name, "_refactor") && !strings.Contains(name, "_test") {
		return fmt.Errorf("拒绝对非 _refactor/_test 数据库执行迁移：%s", name)
	}
	return nil
}

func migrations() ([]migration, error) {
	entries, err := schemaFiles.ReadDir("schema")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	out := make([]migration, 0, len(names))
	for i, name := range names {
		data, err := schemaFiles.ReadFile("schema/" + name)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		out = append(out, migration{
			Version: int64(i + 1), Name: name, SQL: string(data),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	return out, nil
}
