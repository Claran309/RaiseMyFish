package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestShadowConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fixture.toml")
	load := func(body string) (Config, error) {
		if err := os.WriteFile(file, []byte("config_version=2\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	cfg, err := load("")
	if err != nil || cfg.ShadowMemory != (ShadowMemory{WorkerConcurrency: 1, BatchSize: 50, QueryTimeoutMS: 3000, TxTimeoutMS: 3000}) {
		t.Fatal("旧配置默认值异常", err)
	}
	cfg, err = load("[shadow_memory]\nenabled=true\nconsolidation_enabled=true")
	if err != nil || !cfg.ShadowMemory.Enabled || !cfg.ShadowMemory.ConsolidationEnabled {
		t.Fatal(err)
	}
	for _, item := range []string{"worker_concurrency=2", "batch_size=0", "unexpected=true"} {
		if _, err = load("[shadow_memory]\nenabled=true\n" + item); err == nil {
			t.Fatal(item)
		}
	}
}
