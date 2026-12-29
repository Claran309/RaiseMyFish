package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestChannelOwners(t *testing.T) {
	p := filepath.Join(t.TempDir(), "owners.toml")
	if err := os.WriteFile(p, []byte(`[identity]
owner_ids=["legacy"]
[channels.qq]
owner_ids=["qq-owner"]
[channels.dm]
owner_ids=[]
[channels.live]
owner_ids=["live-owner"]
`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.OwnerIDsFor("qq"), []string{"qq-owner"}) || len(cfg.OwnerIDsFor("dm")) != 0 || !slices.Equal(cfg.OwnerIDsFor("live"), []string{"live-owner"}) || !slices.Equal(cfg.OwnerIDsFor("comment"), []string{"legacy"}) {
		t.Fatal("通道覆盖或回退错误")
	}
	if err := os.WriteFile(p, []byte("[channels.qq]\nowner_id=[]"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("未知字段必须拒绝")
	}
}
