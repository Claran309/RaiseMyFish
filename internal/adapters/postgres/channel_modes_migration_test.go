package postgres

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

const expectedMigration0005Checksum = "0e1d8fd71149606420ba40bdce02d2a24fdafb52f2e0774ee66d323691561c71"

// TestMigration0005ChecksumAnd0006Presence 确保旧版 0005 字节校验和不被破坏，且 revision 由 0006 增量追加。
func TestMigration0005ChecksumAnd0006Presence(t *testing.T) {
	steps, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) < 6 {
		t.Fatalf("期望至少 6 个迁移版本，实际 %d", len(steps))
	}
	step5 := steps[4]
	if step5.Version != 5 || step5.Name != "0005_channel_runtime_modes.sql" {
		t.Fatalf("版本 5 迁移文件异常：%+v", step5)
	}
	if step5.Checksum != expectedMigration0005Checksum {
		t.Fatalf("0005 校验和被改动：got=%s want=%s", step5.Checksum, expectedMigration0005Checksum)
	}
	step6 := steps[5]
	if step6.Version != 6 || step6.Name != "0006_channel_runtime_mode_revision.sql" {
		t.Fatalf("版本 6 迁移文件异常：%+v", step6)
	}
}

func dsnWithSearchPath(t *testing.T, baseDSN, schema string) string {
	t.Helper()
	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("解析测试 DSN 失败：%v", err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// TestPostgresChannelModeUpgradeFrom0005AndFreshInit 在真实 PostgreSQL 17 上分别验证：
// 1. 已应用旧版 0005 并存有通道模式与防补发水位的旧库，升级到 0006 校验和匹配、数据完整保留且 revision 条件更新生效；
// 2. 全新空库可直接初始化 0001..0006 并正常读写通道模式与 revision。
func TestPostgresChannelModeUpgradeFrom0005AndFreshInit(t *testing.T) {
	baseDSN := os.Getenv("FISH_REFACTOR_DSN")
	if baseDSN == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 迁移兼容测试")
	}
	ctx := context.Background()
	admin, err := Open(ctx, baseDSN, 5*time.Second, PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	suffix := time.Now().UTC().Format("20060102150405.000000")
	suffix = fmt.Sprintf("%d", time.Now().UTC().UnixNano())

	t.Run("upgrade_from_old_0005_preserves_mode_and_auto_reply_since", func(t *testing.T) {
		schema := "chmode_upg_" + suffix
		if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = admin.DB.WithContext(context.Background()).Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error
		})

		store, err := Open(ctx, dsnWithSearchPath(t, baseDSN, schema), 5*time.Second, PoolOptions{MaxOpen: 2, MaxIdle: 2})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		// 模拟旧库：仅应用 0001..0005（使用旧版 0005，不含 revision 列）。
		steps, err := migrations()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.DB.WithContext(ctx).Exec(`CREATE TABLE refactor_schema_migrations (
			version BIGINT PRIMARY KEY,
			name TEXT NOT NULL,
			checksum TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`).Error; err != nil {
			t.Fatal(err)
		}
		for _, step := range steps[:5] {
			if err := store.DB.WithContext(ctx).Exec(step.SQL).Error; err != nil {
				t.Fatalf("模拟应用旧迁移 %d 失败：%v", step.Version, err)
			}
			if err := store.DB.WithContext(ctx).Exec(
				"INSERT INTO refactor_schema_migrations(version,name,checksum) VALUES (?,?,?)",
				step.Version, step.Name, step.Checksum,
			).Error; err != nil {
				t.Fatal(err)
			}
		}

		// 在旧版 0005 表结构中写入既有运营配置（通道模式 + 防补发水位）。
		savedSince := time.Date(2026, 11, 29, 12, 34, 56, 0, time.UTC)
		savedAt := time.Date(2026, 11, 29, 12, 35, 0, 0, time.UTC)
		if err := store.DB.WithContext(ctx).Exec(`
			INSERT INTO channel_runtime_mode (channel, mode, auto_reply_since, updated_by, reason, updated_at)
			VALUES ('dm', 'auto_reply', ?, 'operator', '旧库已重开私信', ?),
			       ('comment', 'collect_only', NULL, 'operator', '旧库评论仅采集', ?)
		`, savedSince, savedAt, savedAt).Error; err != nil {
			t.Fatalf("写入旧版 0005 通道模式记录失败：%v", err)
		}

		// 执行正式增量迁移：必须无 checksum 冲突，应用 0006 并通过 Ready。
		if err := Migrate(ctx, store.DB); err != nil {
			t.Fatalf("旧 0005 库升级迁移失败：%v", err)
		}
		if err := Ready(ctx, store.DB); err != nil {
			t.Fatalf("升级后 Ready 校验失败：%v", err)
		}

		// 验证原有通道模式、防补发水位完整保留，且默认 revision=0。
		got, err := store.ChannelModes.ListChannelModes(ctx)
		if err != nil {
			t.Fatalf("升级后读取通道模式失败：%v", err)
		}
		byCh := map[event.Channel]channel.ModeSetting{}
		for _, item := range got {
			byCh[item.Channel] = item
		}
		dm, ok := byCh[event.ChannelDM]
		if !ok || dm.Mode != channel.ModeAutoReply || dm.AutoReplySince == nil || !dm.AutoReplySince.Equal(savedSince) || dm.Revision != 0 || dm.Reason != "旧库已重开私信" {
			t.Fatalf("升级后私信模式或防补发水位未保留：%+v", dm)
		}
		cm, ok := byCh[event.ChannelComment]
		if !ok || cm.Mode != channel.ModeCollectOnly || cm.AutoReplySince != nil || cm.Revision != 0 {
			t.Fatalf("升级后评论模式未保留：%+v", cm)
		}

		// 验证升级后的 revision 条件更新防滞后覆盖生效。
		newSince := savedSince.Add(10 * time.Minute)
		if err := store.ChannelModes.SaveChannelMode(ctx, channel.ModeSetting{
			Channel: event.ChannelDM, Mode: channel.ModeAutoReply, AutoReplySince: &newSince,
			Revision: 2, UpdatedBy: "operator", Reason: "新版写入", UpdatedAt: newSince,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.ChannelModes.SaveChannelMode(ctx, channel.ModeSetting{
			Channel: event.ChannelDM, Mode: channel.ModeOff,
			Revision: 1, UpdatedBy: "operator", Reason: "滞后旧写入", UpdatedAt: newSince.Add(-time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		after, err := store.ChannelModes.ListChannelModes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range after {
			if item.Channel == event.ChannelDM {
				if item.Mode != channel.ModeAutoReply || item.Revision != 2 || item.AutoReplySince == nil || !item.AutoReplySince.Equal(newSince) {
					t.Fatalf("升级后 revision 条件更新未生效：%+v", item)
				}
			}
		}
	})

	t.Run("fresh_empty_db_initializes_0001_to_0006", func(t *testing.T) {
		schema := "chmode_new_" + suffix
		if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = admin.DB.WithContext(context.Background()).Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error
		})

		store, err := Open(ctx, dsnWithSearchPath(t, baseDSN, schema), 5*time.Second, PoolOptions{MaxOpen: 2, MaxIdle: 2})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		if err := Migrate(ctx, store.DB); err != nil {
			t.Fatalf("空库初始化迁移失败：%v", err)
		}
		if err := Ready(ctx, store.DB); err != nil {
			t.Fatalf("空库初始化后 Ready 失败：%v", err)
		}
		var applied int
		if err := store.DB.WithContext(ctx).Raw("SELECT count(*) FROM refactor_schema_migrations").Scan(&applied).Error; err != nil {
			t.Fatal(err)
		}
		if applied != 6 {
			t.Fatalf("空库期望应用 6 个迁移，实际 %d", applied)
		}
		since := time.Date(2026, 11, 29, 13, 0, 0, 0, time.UTC)
		if err := store.ChannelModes.SaveChannelMode(ctx, channel.ModeSetting{
			Channel: event.ChannelLive, Mode: channel.ModeAutoReply, AutoReplySince: &since,
			Revision: 3, UpdatedBy: "operator", Reason: "空库初始化写入", UpdatedAt: since,
		}); err != nil {
			t.Fatal(err)
		}
		list, err := store.ChannelModes.ListChannelModes(ctx)
		if err != nil || len(list) != 1 || list[0].Channel != event.ChannelLive || list[0].Revision != 3 || list[0].AutoReplySince == nil || !list[0].AutoReplySince.Equal(since) {
			t.Fatalf("空库读写通道模式异常：list=%+v err=%v", list, err)
		}
	})
}
