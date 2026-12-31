// Package plugin 定义与执行引擎无关的插件契约。
package plugin

import (
	"context"
	"encoding/json"
	"time"
)

type OutputMode string
type Category string

const (
	Direct      OutputMode = "direct"
	PersonaWrap OutputMode = "persona_wrap"
	ModelAssist Category   = "model_assist"
	UserService Category   = "user_service"
)

type Access struct {
	Channel, Scope, Role string
	At                   bool
}
type PermissionSpec struct {
	AllowedChannels  []string `toml:"allowed_channels"`
	AllowedScopes    []string `toml:"allowed_scopes"`
	MinRole          string   `toml:"min_role"`
	Capabilities     []string `toml:"capabilities"`
	RequireAtInGroup bool     `toml:"require_at_in_group"`
}
type CommandSpec struct {
	Name    string
	Aliases []string
	Usage   string
}
type ScheduleSpec struct {
	Cron string
	Args string
}
type ConfigFieldSpec struct {
	Name, Type, Description string
	Default                 any
	Required                bool
}
type PrototypeSpec struct{ Positive, Negative, Regex, Hints []string }
type Manifest struct {
	Threshold              float64 `toml:"tau_low"`
	EventOnly              bool    `toml:"event_only"`
	ID, Description, Entry string
	Heavy                  bool
	TimeoutSeconds         int        `toml:"timeout_seconds"`
	OutputMode             OutputMode `toml:"output_style"`
	Category               Category
	Permission             PermissionSpec
	Commands               []CommandSpec
	Schedules              []ScheduleSpec
	Config                 []ConfigFieldSpec
	Prototypes             PrototypeSpec
	Parameters             json.RawMessage `toml:"-"`
}
type Request struct {
	Access  Access         `json:"-"`
	Command string         `json:"command"`
	Args    string         `json:"args"`
	Config  map[string]any `json:"config,omitempty"`
}
type Result struct {
	Text       string     `json:"text"`
	OutputMode OutputMode `json:"-"`
}
type Runtime interface {
	Invoke(context.Context, Request) (Result, error)
}
type Plugin interface {
	Runtime
	Manifest() Manifest
}
type LLMProxy interface {
	Complete(ctx context.Context, pluginID, prompt string) (string, error)
}
type KVStore interface {
	Get(ctx context.Context, id, key string) (json.RawMessage, bool, error)
	Put(ctx context.Context, id, key string, value json.RawMessage, expiresAt *time.Time) error
	Delete(ctx context.Context, id, key string) error
	CleanupExpired(ctx context.Context, id string) (int64, error)
}
type Prototype struct {
	Kind, Phrase string
	Embedding    []float32
}
type PrototypeStore interface {
	Replace(ctx context.Context, id string, items []Prototype) error
	List(ctx context.Context, id string) ([]Prototype, error)
}
