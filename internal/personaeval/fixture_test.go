package personaeval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareUsesExactCaseSnapshotAndRealPack(t *testing.T) {
	requireLocalFixture(t, "../../personas/dafeiyu/meta.yaml", "../../personas/dafeiyu/eval/cases.jsonl")
	s, err := NewScorer()
	if err != nil {
		t.Fatal(err)
	}
	f, err := Prepare(context.Background(), "../../personas/dafeiyu", "../../personas/dafeiyu/eval/cases.jsonl", s)
	if err != nil {
		t.Fatal(err)
	}
	want := 6
	if f.Pack.Constitution != "" {
		want++
	}
	if len(f.Cases) < 35 || len(f.Files) != want || f.Pack.Meta.Version == "" {
		t.Fatal("快照或真实用例不完整")
	}
	for _, file := range f.Files {
		if file.SHA256 == "" || file.Bytes == 0 {
			t.Fatal("缺少源文件哈希")
		}
	}
	if err := f.VerifySources(); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareRejectsUnknownLabelsBeforeCallingGenerator(t *testing.T) {
	requireLocalFixture(t, "../../personas/dafeiyu/meta.yaml")
	p := filepath.Join(t.TempDir(), "cases.jsonl")
	if err := os.WriteFile(p, []byte(`{"id":"x","channel":"live","kind":"normal","input":"x","expect":["unknown"],"forbid":["长句"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := NewScorer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(context.Background(), "../../personas/dafeiyu", p, s); err == nil {
		t.Fatal("未知标签没有在请求前拒绝")
	}
}

type captureGenerator struct{ in Input }

func (g *captureGenerator) Name() string { return "test:capture" }
func (g *captureGenerator) Generate(_ context.Context, in Input) (Generation, error) {
	g.in = in
	return Generation{RawOutput: "短", DeliveredOutput: "短"}, nil
}

func TestSyntheticConstitutionSnapshot(t *testing.T) {
	d := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for n, b := range map[string]string{"meta.yaml": "name: demo\nversion: v1\nchannels: [live]", "soul.md": "身份", "rules.md": "规则", "samples.md": "样例", "context.md": "## live\n场景", "cases.jsonl": `{"id":"anti-001","kind":"normal","channel":"live","input":"测试","expect":["短句"],"forbid":["长句"]}`} {
		write(n, b)
	}
	s, err := newScorerV6()
	if err != nil {
		t.Fatal(err)
	}
	prepare := func() (Fixture, error) { return Prepare(t.Context(), d, filepath.Join(d, "cases.jsonl"), s) }
	old, err := prepare()
	if err != nil || len(old.Files) != 6 || old.Pack.SystemPrompt() != "身份\n\n规则\n\n样例" {
		t.Fatalf("旧包不兼容 %v", err)
	}
	for _, bad := range []string{"  ", "\xff", strings.Repeat("a", 1<<20+1)} {
		write("constitution.md", bad)
		if _, err := prepare(); err == nil {
			t.Fatal("接受无效宪法")
		}
	}
	body := "\ufeff合成宪法\r\n"
	write("constitution.md", body)
	if old.VerifySources() == nil {
		t.Fatal("未发现新增文件")
	}
	f, err := prepare()
	if err != nil || len(f.Files) != 7 || f.Files[1].SHA256 != Digest([]byte(body)) {
		t.Fatalf("宪法快照错误 %v", err)
	}
	g := &captureGenerator{}
	r, err := Run(t.Context(), f, s, g, RunOptions{RunID: "capture", SourceKind: "test", OutputDir: filepath.Join(d, "out")})
	if err != nil || g.in.Context != "场景" || !strings.Contains(g.in.System, "合成宪法\n\n【L1 人格】\n身份\n\n规则\n\n样例") || r.Gates == nil || r.Gates.Anti100 || !r.Gates.Safety100 || r.Gates.AntiPassed != 1 {
		t.Fatalf("评估装配或分母错误 %v %+v", err, r.Gates)
	}
	write("constitution.md", "另一份")
	if f.VerifySources() == nil {
		t.Fatal("未发现变化")
	}
}
