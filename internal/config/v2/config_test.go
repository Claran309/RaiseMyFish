package v2

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaultsAndEnv(t *testing.T) {
	t.Setenv("FISH_REFACTOR_DSN", "postgres://refactor")
	t.Setenv("FISH_LOG_LEVEL", "debug")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Level != "debug" || cfg.ConfigVersion != 2 {
		t.Fatalf("默认/环境覆盖失败：%+v", cfg)
	}
	dsn, err := cfg.DSN()
	if err != nil || dsn != "postgres://refactor" {
		t.Fatalf("DSN 解析失败：%v %s", err, dsn)
	}
}

func TestLoadRejectsUnknownFieldsAndOldVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fishd.toml")
	if err := os.WriteFile(path, []byte("config_version=2\n[unknown]\nx=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("未知字段应被拒绝")
	}
	if err := os.WriteFile(path, []byte("config_version=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("旧版本应被拒绝")
	}
}
