package pluginhost

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestOverridesAndCleanup(t *testing.T) {
	kv := inmem.NewPluginStore()
	disabled := false
	cfg := config.Plugins{Enabled: true, Dir: t.TempDir(), Items: map[string]config.PluginOptions{
		"calc": {Enabled: &disabled},
		"system_status": {OutputStyle: p.Direct, Permission: &p.PermissionSpec{
			AllowedChannels: []string{"qq"}, AllowedScopes: []string{"group"}, MinRole: "trusted", RequireAtInGroup: true, Capabilities: []string{"local_sys"},
		}},
	}}
	r, err := NewRegistry(Options{Config: cfg, KV: kv})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	a := p.Access{Channel: "qq", Scope: "group", Role: "trusted"}
	if r.Help(a) != "" {
		t.Fatal("帮助越权")
	}
	a.At = true
	result, err := r.Invoke(t.Context(), "system_status", p.Request{Access: a})
	if err != nil || result.OutputMode != p.Direct || !strings.Contains(result.Text, "goroutine") || strings.Contains(result.Text, "PATH") {
		t.Fatal(result, err)
	}
	for _, m := range r.List() {
		if m.ID != "system_status" || !json.Valid(m.Parameters) || string(m.Parameters) != ArgsSchema {
			t.Fatal(m.ID)
		}
	}
	expired := time.Now().Add(-time.Second)
	if err := kv.Put(t.Context(), "calc", "sample", []byte("1"), &expired); err != nil {
		t.Fatal(err)
	}
	if n, err := r.CleanupExpired(t.Context()); n != 1 || err != nil {
		t.Fatal(n, err)
	}
}

func TestCron(t *testing.T) {
	j, err := parseJob(p.ScheduleSpec{Cron: "*/5 8-9 * * 1,3"})
	at := time.Date(2026, 1, 5, 9, 10, 0, 0, time.UTC)
	if err != nil || !j.matches(at) || j.matches(at.Add(time.Minute)) || j.matches(at.AddDate(0, 0, 1)) {
		t.Fatal(err)
	}
	for _, spec := range []string{"@every 0s", "* * * *", "*/0 * * * *", "* * * * 9"} {
		if _, err := parseJob(p.ScheduleSpec{Cron: spec}); err == nil {
			t.Fatal(spec)
		}
	}
}

func TestHot(t *testing.T) {
	calls := 0
	r, err := NewRegistry(Options{Config: config.Plugins{Enabled: true, Dir: "../../../plugins"}, Prototypes: inmem.NewPluginStore(), Embed: func(_ context.Context, s []string) ([][]float32, error) {
		calls++
		v := make([][]float32, len(s))
		for i := range v {
			v[i] = make([]float32, 1024)
		}
		return v, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	a := p.Access{Channel: "qq", Scope: "private", Role: "anyone"}
	m, ok := r.Match(a, "/dice 2d6")
	if !ok || m.ID != "dice" || strings.Contains(r.Help(a), "system_status") {
		t.Fatal(m, r.Help(a))
	}
	got, err := r.Invoke(t.Context(), m.ID, p.Request{Access: a, Args: m.Args})
	if err != nil || !strings.Contains(got.Text, "2d6") {
		t.Fatal(got, err)
	}
	for input, want := range map[string]string{"帮我掷骰子": "1d6", "来抽个签": "抽签结果", "请帮我掷两个骰子": "2d6", "随机一个数": "1d6"} {
		v, err := r.Invoke(t.Context(), "dice", p.Request{Access: a, Args: input})
		if err != nil || !strings.Contains(v.Text, want) {
			t.Fatal(input, v, err)
		}
	}
	s := r.Snapshot()
	if len(s.Prototypes["dice"]) == 0 {
		t.Fatal("原型")
	}
	if r.Disable("dice") != nil || strings.Contains(r.Help(a), "dice") || len(r.Snapshot().Prototypes["dice"]) != 0 {
		t.Fatal("禁用")
	}
	if r.Enable("dice") != nil || r.Reload("dice") != nil || r.ReloadAll() != nil || r.Snapshot().Generation <= s.Generation || calls == 0 {
		t.Fatal("重载")
	}
	if _, err := r.Invoke(t.Context(), "dice", p.Request{Access: a}); err != nil {
		t.Fatal(err)
	}
	n := calls
	if r.Reload("dice") != nil || calls != n {
		t.Fatal("重复嵌入")
	}
	if _, err = r.Invoke(t.Context(), "system_status", p.Request{Access: a}); err == nil {
		t.Fatal("权限")
	}
}
func TestCalculate(t *testing.T) {
	for expr, want := range map[string]string{"-2^2": "-4", "2^3^2": "512", "sqrt(16)+50%": "4.5", "(2+3)*2": "10"} {
		if v, e := calculate(expr); e != nil || v != want {
			t.Fatal(expr, v, e)
		}
	}
	for _, expr := range []string{"1/0", "sqrt(-1)", "1e308*2", "exec(1)", strings.Repeat("-", 200) + "1", strings.Repeat("1", 1025)} {
		if _, e := calculate(expr); e == nil {
			t.Fatal(expr)
		}
	}
}
