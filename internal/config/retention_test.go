package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRetentionConfig(t *testing.T) {
	cfg, err := Load("")
	if err != nil || cfg.Retention != (Retention{ContextSnapshotDays: 30, GateDecisionDays: 14, DeliveryAttemptDays: 30}) {
		t.Fatalf("旧配置默认值 %+v %v", cfg.Retention, err)
	}
	p := filepath.Join(t.TempDir(), "test.toml")
	for _, v := range []string{"7", "0", "-1", "999999", "false"} {
		if err := os.WriteFile(p, []byte("[retention]\ncontext_snapshot_days = "+v), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); (err == nil) != (v == "7") {
			t.Errorf("配置 %s: %v", v, err)
		}
	}
}
