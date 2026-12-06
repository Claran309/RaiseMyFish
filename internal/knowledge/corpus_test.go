package knowledge

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFirstBatchLoadsAndRecallsEveryTitle(t *testing.T) {
	dir := filepath.Join("..", "..", "personas", "dafeiyu", "knowledge")
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("本地私有知识语料不在公开工作区，跳过：%s", dir)
	}
	r, err := NewFileReader(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.current().entries) < 500 {
		t.Fatal("已审核首批500条缺失")
	}
	for _, e := range r.current().entries {
		got := recallIDs(t, r, publicScope(), e.title)
		found := false
		for _, id := range got {
			if id == e.item.ID {
				found = true
			}
		}
		if !found {
			t.Errorf("原词未召回自己的条目：%s", e.item.ID)
		}
	}
}
