package pluginrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestDirectAndPermissions(t *testing.T) {
	d := weather()
	d.Mode = Direct
	other := weather()
	other.Name = "other"
	other.Commands = nil
	r, err := New([]Descriptor{d, other})
	if err != nil {
		t.Fatal(err)
	}
	call := Call{"weather", json.RawMessage(`{"city":"甲"}`)}
	allowed := true
	runs := 0
	p := Ports{Allowed: func(name string) bool { return allowed || name == "other" }, Validate: func(Call) string { return "" }, Invoke: func(context.Context, Call) (string, error) { runs++; return "原文", nil }}
	out, err := r.Route(t.Context(), Input{Command: &call}, p)
	if err != nil || !out.Terminal || out.Direct != "原文" || out.Fact != "" || runs != 1 {
		t.Fatal(out, err)
	}
	for _, raw := range []string{`{"city":"甲","city":"乙"}`, `{"City":"甲"}`, `{"city":"甲","extra":true}`, `null`} {
		bad := Call{"weather", json.RawMessage(raw)}
		if _, err := r.Route(t.Context(), Input{Command: &bad}, p); err == nil {
			t.Fatal(raw)
		}
	}
	allowed = false
	p.Sidecar = decide(func(_ context.Context, q Request) (Call, error) {
		if len(q.Tools) != 1 || q.Tools[0].Function.Name != "other" {
			t.Fatal(q)
		}
		return call, nil
	})
	for _, in := range []Input{{Command: &call}, {Text: "天气"}} {
		if got, err := r.Route(t.Context(), in, p); err != nil || got.Plugin != "" {
			t.Fatal(got, err)
		}
	}
	p.Sidecar = decide(func(context.Context, Request) (Call, error) {
		t.Fatal("未授权命令被转给其他插件")
		return Call{}, nil
	})
	_, _ = r.Route(t.Context(), Input{Text: "/weather"}, p)
	allowed = true
	p.Validate = func(Call) string { allowed = false; return "" }
	_, _ = r.Route(t.Context(), Input{Command: &call}, p)
	if runs != 1 {
		t.Fatal("越权", runs)
	}
}
func TestTop3AndRetryLock(t *testing.T) {
	var ds []Descriptor
	for i := range 4 {
		d := weather()
		d.Name = fmt.Sprintf("tool%d", i)
		d.Threshold = .9
		ds = append(ds, d)
	}
	r, err := New(ds)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	p := Ports{Allowed: func(string) bool { return true }, Count: func(k string) { counts[k]++ }, Validate: func(Call) string { return "city 必须是字符串" }, Invoke: func(context.Context, Call) (string, error) { t.Fatal("跨工具重试"); return "", nil }, Embed: func(context.Context, string) ([]float32, error) { return []float32{1, 1}, nil },
		Sidecar: decide(func(_ context.Context, q Request) (Call, error) {
			if counts["sidecar_called"] == 1 {
				if len(q.Tools) != 3 {
					t.Fatal(q)
				}
				return Call{"tool1", json.RawMessage(`{"city":3}`)}, nil
			}
			if len(q.Tools) != 1 || q.Tools[0].Function.Name != "tool1" || !strings.Contains(q.System, "必须是字符串") {
				t.Fatal(q)
			}
			return Call{"tool2", json.RawMessage(`{"city":"甲"}`)}, nil
		})}
	if _, err := r.Route(t.Context(), Input{Text: "看看外面情况"}, p); err != nil || counts["sidecar_called"] != 2 || counts["sidecar_rejected"] != 1 || counts["schema_retry"] != 1 || counts["stage1_matched"] != 1 {
		t.Fatal(counts, err)
	}
}
func BenchmarkStages(b *testing.B) {
	var ds []Descriptor
	v := make([]float32, 768)
	v[0] = 1
	for i := range 16 {
		d := weather()
		d.Name = fmt.Sprintf("tool%d", i)
		d.Positive = [][]float32{v, v, v}
		d.Negative = [][]float32{v}
		ds = append(ds, d)
	}
	r, err := New(ds)
	if err != nil {
		b.Fatal(err)
	}
	p := Ports{Allowed: func(string) bool { return true }, Embed: func(context.Context, string) ([]float32, error) { return v, nil }}
	for _, s := range []string{"嗯", "明天要带伞吗"} {
		b.Run(s, func(b *testing.B) {
			for b.Loop() {
				r.rank(b.Context(), Input{Text: s}, p)
			}
		})
	}
}
