// Package pluginhost 统一装配和调度插件。
package pluginhost

import (
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/plugin"
	"RaiseMyFish/internal/skills"
	"context"
	"errors"
)

// WithConversation 只接收宿主从入站事件取得的可信标识。
func WithConversation(ctx context.Context, threadID, actorID string) context.Context {
	return context.WithValue(ctx, conversationKey{}, conversation{threadID, actorID})
}

type conversationKey struct{}
type conversation struct{ ThreadID, ActorID string }

// Push 的目标由宿主保存。相同 Key 的投递由外层账本幂等处理。
type Push struct{ Channel, ThreadID, ActorID, Key, Fact string }

// ErrLinkCooldown 表示当前会话已解析此链接，调用方应静默消费。
var ErrLinkCooldown = errors.New("链接冷却中")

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
	// AllowScheduledThread 在读取群历史或轮询上游前限制定时目标。
	AllowScheduledThread func(string) bool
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
