package pluginhost

import (
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"fmt"
	"runtime"
	"time"
)

const ArgsSchema = `{"type":"object","properties":{"args":{"type":"string"}},"required":["args"],"additionalProperties":false}`

type builtin struct {
	m  p.Manifest
	fn func(string) (string, error)
}

func (b builtin) Manifest() p.Manifest { return cloneManifest(b.m) }
func (b builtin) Invoke(_ context.Context, q p.Request) (p.Result, error) {
	text, err := b.fn(q.Args)
	return p.Result{Text: text, OutputMode: b.m.OutputMode}, err
}
func base(id, description, role string) p.Manifest {
	return p.Manifest{ID: id, Description: description, OutputMode: p.PersonaWrap, Category: p.ModelAssist, Parameters: []byte(ArgsSchema),
		Permission: p.PermissionSpec{AllowedChannels: []string{"qq", "dm", "live", "comment"}, AllowedScopes: []string{"private", "group"}, MinRole: role}}
}
func NewCalc() p.Plugin {
	m := base("calc", "计算数学表达式", "anyone")
	m.Commands = []p.CommandSpec{{Name: "/calc", Aliases: []string{"/计算"}, Usage: "<表达式>"}}
	m.Prototypes = p.PrototypeSpec{Positive: []string{"帮我算一下 2+3"}, Negative: []string{"我不想学数学"}, Hints: []string{"计算", "算一下"}}
	return builtin{m, calculate}
}
func NewSystemStatus() p.Plugin {
	start := time.Now()
	m := base("system_status", "查看运行状态", "owner")
	m.Permission.Capabilities = []string{"local_sys"}
	m.Commands = []p.CommandSpec{{Name: "/system_status", Aliases: []string{"/状态"}}}
	m.Prototypes = p.PrototypeSpec{Positive: []string{"查看系统运行状态"}, Negative: []string{"我今天状态不好"}, Hints: []string{"系统状态"}}
	return builtin{m, func(string) (string, error) {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return fmt.Sprintf("运行 %s，Go 堆内存 %.1f MiB，goroutine %d，GC 次数 %d", time.Since(start).Truncate(time.Second), float64(stats.HeapAlloc)/(1<<20), runtime.NumGoroutine(), stats.NumGC), nil
	}}
}
