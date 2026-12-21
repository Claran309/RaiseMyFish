package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSilenceGateConfigDefaultsAndCompat(t *testing.T) {
	cfg := Default()
	if cfg.SilenceGate.Enabled {
		t.Fatal("silence_gate 默认应关闭（由配置显式启用）")
	}
	if !cfg.SilenceGate.ShadowMode {
		t.Fatal("silence_gate.shadow_mode 默认必须为 true")
	}

	dir := t.TempDir()
	// 1. 兼容不含 [silence_gate] 小节的旧 v2 配置：默认保持 shadow_mode=true
	legacyPath := filepath.Join(dir, "legacy.toml")
	if err := os.WriteFile(legacyPath, []byte("config_version = 2\n[identity]\nself_id = \"fish\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("无 silence_gate 小节的旧配置应兼容通过：%v", err)
	}
	if loaded.SilenceGate.Enabled || !loaded.SilenceGate.ShadowMode {
		t.Fatalf("旧配置加载后应保持 enabled=false, shadow_mode=true，实际: %+v", loaded.SilenceGate)
	}

	// 2. 启用 silence_gate 且省略 shadow_mode 时，默认仍为 shadow_mode=true
	enabledDefaultShadowPath := filepath.Join(dir, "enabled_default_shadow.toml")
	if err := os.WriteFile(enabledDefaultShadowPath, []byte("config_version = 2\n[silence_gate]\nenabled = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(enabledDefaultShadowPath)
	if err != nil {
		t.Fatalf("启用 silence_gate 配置解析失败：%v", err)
	}
	if !loaded.SilenceGate.Enabled || !loaded.SilenceGate.ShadowMode {
		t.Fatalf("省略 shadow_mode 时默认应保持 true，实际: %+v", loaded.SilenceGate)
	}

	// 3. 显式切换 shadow_mode=false 与 shadow_mode=true
	activePath := filepath.Join(dir, "active.toml")
	if err := os.WriteFile(activePath, []byte("config_version = 2\n[silence_gate]\nenabled = true\nshadow_mode = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(activePath)
	if err != nil {
		t.Fatalf("显式 shadow_mode=false 解析失败：%v", err)
	}
	if !loaded.SilenceGate.Enabled || loaded.SilenceGate.ShadowMode {
		t.Fatalf("显式 shadow_mode=false 未生效: %+v", loaded.SilenceGate)
	}

	shadowExplicitPath := filepath.Join(dir, "shadow_true.toml")
	if err := os.WriteFile(shadowExplicitPath, []byte("config_version = 2\n[silence_gate]\nenabled = true\nshadow_mode = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(shadowExplicitPath)
	if err != nil {
		t.Fatalf("显式 shadow_mode=true 解析失败：%v", err)
	}
	if !loaded.SilenceGate.Enabled || !loaded.SilenceGate.ShadowMode {
		t.Fatalf("显式 shadow_mode=true 未生效: %+v", loaded.SilenceGate)
	}

	// 4. 严格遵循 DisallowUnknownFields，拒绝 [silence_gate] 下未知字段
	unknownPath := filepath.Join(dir, "unknown.toml")
	if err := os.WriteFile(unknownPath, []byte("config_version = 2\n[silence_gate]\nshadow_mode = true\nunknown_switch = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(unknownPath); err == nil {
		t.Fatal("silence_gate 下未知字段必须被 DisallowUnknownFields 拒绝")
	}
}
