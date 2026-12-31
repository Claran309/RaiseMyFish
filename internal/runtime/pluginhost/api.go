// Package pluginhost 统一装配和调度插件。
package pluginhost

import (
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/plugin"
	"RaiseMyFish/internal/skills"
	"context"
)

type Options struct {
	Embed      func(context.Context, []string) ([][]float32, error)
	OnError    func(error)
	Config     config.Plugins
	KV         plugin.KVStore
	Prototypes plugin.PrototypeStore
	LLM        plugin.LLMProxy
	Skills     *skills.Registry
	Builtins   []plugin.Plugin
	OnSchedule func(ctx context.Context, id, args string)
}
type Match struct{ ID, Command, Args string }
type Snapshot struct {
	Generation uint64
	Manifests  []plugin.Manifest
	Prototypes map[string][]plugin.Prototype
}
type Host interface {
	Generation() uint64
	Snapshot() Snapshot
	InvokeEvent(context.Context, string, plugin.Request) (plugin.Result, error)
	CleanupExpired(context.Context) (int64, error)
	Enable(string) error
	Disable(string) error
	Reload(string) error
	ReloadAll() error
	List() []plugin.Manifest
	Help(plugin.Access) string
	Match(plugin.Access, string) (Match, bool)
	Invoke(context.Context, string, plugin.Request) (plugin.Result, error)
	Register(plugin.Plugin) error
	Close()
}
