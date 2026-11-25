// Package v2 定义新架构配置；不兼容旧 key，不读取 .env。
package v2

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// Config 是新架构唯一配置入口。
type Config struct {
	ConfigVersion int       `toml:"config_version"`
	DB            DB        `toml:"db"`
	Log           Log       `toml:"log"`
	Identity      Identity  `toml:"identity"`
	Persona       Persona   `toml:"persona"`
	Runtime       Runtime   `toml:"runtime"`
	Attention     Attention `toml:"attention"`
	Worker        Worker    `toml:"worker"`
	Context       Context   `toml:"context"`
	Action        Action    `toml:"action"`
	Policy        Policy    `toml:"policy"`
	LLM           LLM       `toml:"llm"`
	Memory        Memory    `toml:"memory"`
	Operator      Operator  `toml:"operator"`
	Web           Web       `toml:"web"`
	Channels      Channels  `toml:"channels"`
}

type DB struct {
	DSNEnv                 string `toml:"dsn_env"`
	TimeoutSeconds         int    `toml:"timeout_seconds"`
	MaxOpen                int    `toml:"max_open"`
	MaxIdle                int    `toml:"max_idle"`
	ConnMaxLifetimeSeconds int    `toml:"conn_max_lifetime_seconds"`
	MigrateOnStart         bool   `toml:"migrate_on_start"`
}

type Log struct {
	Level string `toml:"level"`
	Dir   string `toml:"dir"`
}

type Identity struct {
	SelfID   string   `toml:"self_id"`
	SelfName string   `toml:"self_name"`
	OwnerIDs []string `toml:"owner_ids"`
}

type Persona struct {
	Dir string `toml:"dir"`
}

type Runtime struct {
	AttentionTickMS        int `toml:"attention_tick_ms"`
	HeartbeatSeconds       int `toml:"heartbeat_seconds"`
	ShutdownTimeoutSeconds int `toml:"shutdown_timeout_seconds"`
}

type Attention struct {
	MaxPerTick     int `toml:"max_per_tick"`
	OverloadQueue  int `toml:"overload_queue"`
	FastDeadlineMS int `toml:"fast_deadline_ms"`
	DeepDeadlineMS int `toml:"deep_deadline_ms"`
}

type Worker struct {
	Count        int `toml:"count"`
	Queue        int `toml:"queue"`
	FastMaxRunes int `toml:"fast_max_runes"`
	DeepMaxRunes int `toml:"deep_max_runes"`
}

type Context struct {
	MaxPromptTokens int `toml:"max_prompt_tokens"`
}

type Action struct {
	DryRun             bool `toml:"dry_run"`
	AutoApproveLive    bool `toml:"auto_approve_live"`
	AutoApproveComment bool `toml:"auto_approve_comment"`
	AutoApproveDM      bool `toml:"auto_approve_dm"`
}

type Policy struct {
	BlockedWords  []string `toml:"blocked_words"`
	ToolWhitelist []string `toml:"tool_whitelist"`
}

type LLM struct {
	Enabled        bool    `toml:"enabled"`
	BaseURL        string  `toml:"base_url"`
	Model          string  `toml:"model"`
	APIKeyEnv      string  `toml:"api_key_env"`
	TimeoutSeconds int     `toml:"timeout_seconds"`
	MaxTokens      int     `toml:"max_tokens"`
	Temperature    float64 `toml:"temperature"`
}

type Memory struct {
	EmbeddingDimension int `toml:"embedding_dimension"`
	TopK               int `toml:"top_k"`
}

type Operator struct {
	TokenEnv string `toml:"token_env"`
}

type Web struct {
	Enabled bool   `toml:"enabled"`
	Addr    string `toml:"addr"`
}

type Channels struct {
	Live    BiliLive    `toml:"live"`
	Comment BiliComment `toml:"comment"`
	DM      BiliDM      `toml:"dm"`
	QQ      QQ          `toml:"qq"`
}

type BiliLive struct {
	Enabled        bool   `toml:"enabled"`
	RoomID         string `toml:"room_id"`
	SelfID         string `toml:"self_id"`
	CookieEnv      string `toml:"cookie_env"`
	CookieFileEnv  string `toml:"cookie_file_env"`
	NodePath       string `toml:"node_path"`
	ScriptPath     string `toml:"script_path"`
	SendScriptPath string `toml:"send_script_path"`
}

type BiliComment struct {
	Enabled         bool   `toml:"enabled"`
	SelfID          string `toml:"self_id"`
	CookieEnv       string `toml:"cookie_env"`
	CookieFileEnv   string `toml:"cookie_file_env"`
	IntervalSeconds int    `toml:"interval_seconds"`
	APIRoot         string `toml:"api_root"`
	CursorPath      string `toml:"cursor_path"`
}

type BiliDM struct {
	Enabled         bool   `toml:"enabled"`
	SelfID          string `toml:"self_id"`
	CookieEnv       string `toml:"cookie_env"`
	CookieFileEnv   string `toml:"cookie_file_env"`
	IntervalSeconds int    `toml:"interval_seconds"`
	CursorPath      string `toml:"cursor_path"`
}

type QQ struct {
	Enabled     bool   `toml:"enabled"`
	SelfID      string `toml:"self_id"`
	Endpoint    string `toml:"endpoint"`
	TokenEnv    string `toml:"token_env"`
	WebhookAddr string `toml:"webhook_addr"`
}

// Default 返回安全的本地默认值。
func Default() Config {
	return Config{
		ConfigVersion: 2,
		DB: DB{DSNEnv: "FISH_REFACTOR_DSN", TimeoutSeconds: 5, MaxOpen: 20, MaxIdle: 10,
			ConnMaxLifetimeSeconds: 1800, MigrateOnStart: true},
		Log:       Log{Level: "info", Dir: "logs"},
		Identity:  Identity{SelfID: "fish", SelfName: "鱼"},
		Persona:   Persona{Dir: "personas/dafeiyu"},
		Runtime:   Runtime{AttentionTickMS: 1000, HeartbeatSeconds: 15, ShutdownTimeoutSeconds: 15},
		Attention: Attention{MaxPerTick: 8, OverloadQueue: 128, FastDeadlineMS: 2000, DeepDeadlineMS: 30000},
		Worker:    Worker{Count: 4, Queue: 256, FastMaxRunes: 40, DeepMaxRunes: 500},
		Context:   Context{MaxPromptTokens: 12000},
		Action:    Action{DryRun: true, AutoApproveLive: true},
		LLM: LLM{BaseURL: "https://api.openai.com/v1", Model: "gpt-4o-mini", APIKeyEnv: "FISH_LLM_KEY",
			TimeoutSeconds: 60, MaxTokens: 300, Temperature: 0.8},
		Memory:   Memory{EmbeddingDimension: 1024, TopK: 8},
		Operator: Operator{TokenEnv: "FISH_OPERATOR_TOKEN"},
		Web:      Web{Enabled: true, Addr: "127.0.0.1:8090"},
		Channels: Channels{
			Live: BiliLive{CookieEnv: "FISH_BILI_COOKIE", CookieFileEnv: "FISH_BILI_COOKIE_FILE",
				NodePath: "node", ScriptPath: "tools/bili-whale/danmaku-await.mjs",
				SendScriptPath: "tools/bili-whale/danmaku.mjs"},
			Comment: BiliComment{CookieEnv: "FISH_BILI_COOKIE", CookieFileEnv: "FISH_BILI_COOKIE_FILE",
				IntervalSeconds: 60, APIRoot: "https://api.bilibili.com",
				CursorPath: "state/comment-cursor.json"},
			DM: BiliDM{CookieEnv: "FISH_BILI_COOKIE", CookieFileEnv: "FISH_BILI_COOKIE_FILE",
				IntervalSeconds: 120, CursorPath: "state/dm-cursor.json"},
			QQ: QQ{TokenEnv: "FISH_QQ_TOKEN", WebhookAddr: "127.0.0.1:8088"},
		},
	}
}

// Load 读取 TOML，随后仅从显式环境变量覆盖安全敏感项。
func Load(path string) (Config, error) {
	cfg := Default()
	if strings.TrimSpace(path) != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("读取配置失败：%w", err)
		}
		if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&cfg); err != nil {
			return Config{}, fmt.Errorf("解析配置失败：%w", err)
		}
	}
	applyEnv(&cfg)
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config) {
	if value, ok := os.LookupEnv("FISH_LOG_LEVEL"); ok && value != "" {
		cfg.Log.Level = value
	}
	if value, ok := os.LookupEnv("FISH_LOG_DIR"); ok && value != "" {
		cfg.Log.Dir = value
	}
	if value, ok := os.LookupEnv("FISH_LLM_BASE_URL"); ok && value != "" {
		cfg.LLM.BaseURL = value
	}
	if value, ok := os.LookupEnv("FISH_LLM_MODEL"); ok && value != "" {
		cfg.LLM.Model = value
	}
}

// DSN 从配置指定环境变量解析；错误不包含 DSN。
func (c Config) DSN() (string, error) {
	env := strings.TrimSpace(c.DB.DSNEnv)
	if env == "" {
		return "", errors.New("db.dsn_env 不能为空")
	}
	dsn := strings.TrimSpace(os.Getenv(env))
	if dsn == "" {
		return "", fmt.Errorf("环境变量 %s 未设置", env)
	}
	return dsn, nil
}

// LLMKey 从配置指定环境变量解析。
func (c Config) LLMKey() string {
	return strings.TrimSpace(os.Getenv(c.LLM.APIKeyEnv))
}

// OperatorToken 从配置指定环境变量解析。
func (c Config) OperatorToken() string {
	return strings.TrimSpace(os.Getenv(c.Operator.TokenEnv))
}

// Validate 做结构校验，不读取凭据。
func (c Config) Validate() error {
	if c.ConfigVersion != 2 {
		return fmt.Errorf("config_version 必须为 2，当前 %d", c.ConfigVersion)
	}
	if strings.TrimSpace(c.Identity.SelfID) == "" {
		return errors.New("identity.self_id 不能为空")
	}
	if strings.TrimSpace(c.Persona.Dir) == "" {
		return errors.New("persona.dir 不能为空")
	}
	if c.Runtime.AttentionTickMS <= 0 {
		return errors.New("runtime.attention_tick_ms 必须为正")
	}
	if c.Worker.Count <= 0 || c.Worker.Queue <= 0 {
		return errors.New("worker.count/queue 必须为正")
	}
	if c.Worker.FastMaxRunes <= 0 || c.Worker.DeepMaxRunes <= 0 {
		return errors.New("worker 回复长度上限必须为正")
	}
	if c.Context.MaxPromptTokens < 1000 {
		return errors.New("context.max_prompt_tokens 过小")
	}
	if c.Memory.EmbeddingDimension != 1024 {
		return fmt.Errorf("memory.embedding_dimension 必须为 1024，当前 %d", c.Memory.EmbeddingDimension)
	}
	if c.LLM.Enabled {
		if strings.TrimSpace(c.LLM.BaseURL) == "" || strings.TrimSpace(c.LLM.Model) == "" || strings.TrimSpace(c.LLM.APIKeyEnv) == "" {
			return errors.New("启用 LLM 时 base_url/model/api_key_env 不能为空")
		}
		if c.LLM.TimeoutSeconds <= 0 {
			return errors.New("llm.timeout_seconds 必须为正")
		}
	}
	if c.Web.Enabled && strings.TrimSpace(c.Web.Addr) == "" {
		return errors.New("web.addr 不能为空")
	}
	if c.Channels.Live.Enabled {
		if strings.TrimSpace(c.Channels.Live.RoomID) == "" || strings.TrimSpace(c.Channels.Live.SelfID) == "" {
			return errors.New("启用直播通道时 room_id/self_id 不能为空")
		}
		if strings.TrimSpace(c.Channels.Live.CookieEnv) == "" && strings.TrimSpace(c.Channels.Live.CookieFileEnv) == "" {
			return errors.New("启用直播通道时需要 cookie_env 或 cookie_file_env")
		}
	}
	if c.Channels.Comment.Enabled {
		if strings.TrimSpace(c.Channels.Comment.SelfID) == "" {
			return errors.New("启用评论通道时 self_id 不能为空")
		}
		if c.Channels.Comment.IntervalSeconds < 10 {
			return errors.New("comment.interval_seconds 不能小于 10")
		}
		if strings.TrimSpace(c.Channels.Comment.CookieEnv) == "" && strings.TrimSpace(c.Channels.Comment.CookieFileEnv) == "" {
			return errors.New("启用评论通道时需要 cookie_env 或 cookie_file_env")
		}
	}
	if c.Channels.DM.Enabled {
		if strings.TrimSpace(c.Channels.DM.SelfID) == "" {
			return errors.New("启用私信通道时 self_id 不能为空")
		}
		if c.Channels.DM.IntervalSeconds < 10 {
			return errors.New("dm.interval_seconds 不能小于 10")
		}
		if strings.TrimSpace(c.Channels.DM.CookieEnv) == "" && strings.TrimSpace(c.Channels.DM.CookieFileEnv) == "" {
			return errors.New("启用私信通道时需要 cookie_env 或 cookie_file_env")
		}
	}
	if c.Channels.QQ.Enabled {
		if strings.TrimSpace(c.Channels.QQ.Endpoint) == "" || strings.TrimSpace(c.Channels.QQ.SelfID) == "" {
			return errors.New("启用 QQ 通道时 endpoint/self_id 不能为空")
		}
	}
	return nil
}

// AttentionTick 返回解析后的 tick。
func (c Config) AttentionTick() time.Duration {
	return time.Duration(c.Runtime.AttentionTickMS) * time.Millisecond
}
