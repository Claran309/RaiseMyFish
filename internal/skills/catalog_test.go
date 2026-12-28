package skills

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCatalogStableBound(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"z", "a"} {
		writeSkill(t, root, name, "", "secret")
	}
	r := newTestRegistry(t, root, false)
	if r.opts.AllowScripts || r.RenderCatalog(4000) != "a 测试技能\nz 测试技能" {
		t.Fatal(r.RenderCatalog(4000))
	}
	for n := 0; n < 2000; n += 17 {
		s := r.RenderCatalog(n)
		if len(s) > n*2/100 || !utf8.ValidString(s) || s != r.RenderCatalog(n) || strings.Contains(s, "secret") {
			t.Fatal(n, s)
		}
	}
}
