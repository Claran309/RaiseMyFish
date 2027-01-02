package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCtlGrowthCommands(t *testing.T) {
	var gotPath, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			gotBody = string(raw)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"growth":[]}`))
	}))
	defer server.Close()
	cfgPath := filepath.Join(t.TempDir(), "fishd.toml")
	if err := os.WriteFile(cfgPath, []byte("config_version = 2\n"), 0600); err != nil {
		t.Fatal(err)
	}

	output, code := captureStdout(t, func() int {
		return CtlMain([]string{"-config", cfgPath, "--url", server.URL, "growth"}, "test")
	})
	if code != 0 || gotPath != "/api/growth/pending" || !strings.Contains(output, "growth") {
		t.Fatalf("growth 列表命令失败：code=%d path=%s out=%s", code, gotPath, output)
	}
	output, code = captureStdout(t, func() int {
		return CtlMain([]string{"-config", cfgPath, "--url", server.URL, "growth-approve", "g1", "证据", "充分"}, "test")
	})
	if code != 0 || gotPath != "/api/growth/g1/approve" || !strings.Contains(gotBody, "证据 充分") ||
		!strings.Contains(output, "growth") {
		t.Fatalf("growth 批准命令失败：code=%d path=%s body=%s out=%s", code, gotPath, gotBody, output)
	}
}

func TestStripImportFlags(t *testing.T) {
	args, flags := stripImportFlags([]string{
		"import-legacy", "-config", "x.toml", "-dry-run", "-report", "out.json",
		"-persona-memory", "a.md,b.md",
	})
	if !flags.dryRun || flags.reportPath != "out.json" ||
		strings.Join(flags.personaFiles, ",") != "a.md,b.md" ||
		strings.Join(args, " ") != "import-legacy -config x.toml" {
		t.Fatalf("import flags 解析错误：%+v flags=%+v", args, flags)
	}
}

func captureStdout(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = old
	raw, _ := io.ReadAll(r)
	_ = r.Close()
	return string(raw), code
}

func TestCtlResponseLimit(t *testing.T) {
	const limit = 4 << 20
	for _, size := range []int{limit, limit + 1} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, strings.Repeat("x", size))
		}))
		_, data, err := doJSON(t.Context(), srv.Client(), http.MethodGet, srv.URL, "", nil)
		srv.Close()
		if size == limit && (err != nil || len(data) != limit) || size > limit && (err == nil || len(data) != 0) {
			t.Errorf("响应 %d 字节，返回 %d 字节，错误 %v", size, len(data), err)
		}
	}
}

func TestFreezeCtl(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/plugins/dice/disable" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fixture" && r.Header.Get("X-Operator-Token") != "fixture" {
			t.Error("请求未鉴权或路径错误")
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "test.toml")
	shadowCheck(t, os.WriteFile(file, []byte("config_version = 2\n"), 0600))
	if CtlMain([]string{"--config", file, "--url", srv.URL, "--token", "fixture", "plugin", "disable", "dice"}, "test") != 0 {
		t.Fatal("插件控制失败")
	}
}
