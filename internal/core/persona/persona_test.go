package persona

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRealPersona(t *testing.T) {
	pack, err := Load(context.Background(), filepath.Join("..", "..", "..", "personas", "dafeiyu"))
	if err != nil {
		t.Skipf("真实人格包不在公开工作区：%v", err)
	}
	if pack.Meta.Name == "" || pack.SystemPrompt() == "" {
		t.Fatalf("人格包不完整：%+v", pack.Meta)
	}
	if _, err := pack.ContextFor("live", false); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRejectsUnknownChannel(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"meta.yaml":  "name: x\nversion: v1\nchannels: [live]\n",
		"soul.md":    "s",
		"rules.md":   "r",
		"samples.md": "a",
		"context.md": "## live\nbody\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Load(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.yaml"), []byte("name: x\nversion: v1\nchannels: [weird]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), dir); err == nil {
		t.Fatal("未知通道应失败")
	}
}
