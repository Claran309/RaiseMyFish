package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelfPerceptionConfigBackwardCompatAndValidation(t *testing.T) {
	dir := t.TempDir()

	// 1. 旧 TOML 不含 [self_perception] 时必须 100% 向后兼容并回填安全默认值
	legacyPath := filepath.Join(dir, "legacy.toml")
	if err := os.WriteFile(legacyPath, []byte("config_version = 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("旧 TOML 应向后兼容加载成功: %v", err)
	}
	if cfg.SelfPerception.Enabled || cfg.SelfPerception.TimeZone != "Asia/Shanghai" ||
		cfg.SelfPerception.HeartbeatSeconds != 60 || cfg.SelfPerception.RestartMinDowntimeSeconds != 300 {
		t.Fatalf("默认 SelfPerception 配置不符: %+v", cfg.SelfPerception)
	}

	// 2. 显式配置合法 [self_perception]
	customPath := filepath.Join(dir, "custom.toml")
	customBody := `
config_version = 2

[self_perception]
enabled = true
timezone = "Asia/Tokyo"
heartbeat_seconds = 30
restart_min_downtime_seconds = 180
channel_debounce_seconds = 20
channel_sustained_seconds = 60
routing_window_seconds = 300
routing_sustained_seconds = 120
`
	if err := os.WriteFile(customPath, []byte(customBody), 0600); err != nil {
		t.Fatal(err)
	}
	customCfg, err := Load(customPath)
	if err != nil {
		t.Fatalf("合法 SelfPerception 配置应加载成功: %v", err)
	}
	if !customCfg.SelfPerception.Enabled || customCfg.SelfPerception.TimeZone != "Asia/Tokyo" || customCfg.SelfPerception.HeartbeatSeconds != 30 {
		t.Fatalf("自定义 SelfPerception 解析异常: %+v", customCfg.SelfPerception)
	}

	// 3. 未知键遵守 DisallowUnknownFields
	unknownPath := filepath.Join(dir, "unknown.toml")
	if err := os.WriteFile(unknownPath, []byte("config_version = 2\n[self_perception]\nunknown_key = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(unknownPath); err == nil {
		t.Fatal("未知字段应被 DisallowUnknownFields 拒绝")
	}

	// 4. 非法时区与超限防抖窗口被校验拒绝
	badTZ := Default()
	badTZ.SelfPerception.TimeZone = "Mars/Olympus"
	if err := badTZ.Validate(); err == nil || !strings.Contains(err.Error(), "timezone") {
		t.Fatalf("非法时区应被拒绝，实际 err=%v", err)
	}
	badDebounce := Default()
	badDebounce.SelfPerception.ChannelDebounceSeconds = 90
	if err := badDebounce.Validate(); err == nil || !strings.Contains(err.Error(), "channel_debounce_seconds") {
		t.Fatalf("超过 60s 的防抖窗口应被拒绝，实际 err=%v", err)
	}
}
