package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestA2Growth(t *testing.T) {
	b, err := os.ReadFile("../../config/fishd.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, k := range []string{"[shadow_memory]", "[self_perception]"} {
		if !strings.Contains(s, k) {
			t.Error(k)
		}
	}
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(strings.Replace(s, "[growth]\nenabled = false", "[growth]\nenabled = true", 1)), 0600); err != nil { //nolint:gosec // 仅写入测试临时目录
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil || !c.Growth.Enabled || !c.ShadowMemory.Enabled {
		t.Fatal("成长未联动", err)
	}
}
