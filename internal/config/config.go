// Package config 定义新架构配置；不兼容旧 key，不读取 .env。
package config

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"

	"github.com/pelletier/go-toml/v2"
)

// EffectiveShadowMemoryEnabled 成长提取依赖经历投影。
func (c Config) EffectiveShadowMemoryEnabled() bool {
	return c.ShadowMemory.Enabled || c.Growth.Enabled
}

// Skills 控制启动时的技能目录。
type Skills struct {
	Enabled      bool     `toml:"enabled"`
	Dir          string   `toml:"dir"`
	AllowScripts bool     `toml:"allow_scripts"`
	Allowed      []string `toml:"allowed"`
}

// Config 是新架构唯一配置入口。
type Config struct {
	Plugins        Plugins        `toml:"plugins"`
	Retention      Retention      `toml:"retention"`
	Skills         Skills         `toml:"skills"`
	ShadowMemory   ShadowMemory   `toml:"shadow_memory"`
	SilenceGate    SilenceGate    `toml:"silence_gate"`
	SelfPerception SelfPerception `toml:"self_perception"`
	Growth         Growth         `toml:"growth"`
	ConfigVersion  int            `toml:"config_version"`
	DB             DB             `toml:"db"`
	Log            Log            `toml:"log"`
	Identity       Identity       `toml:"identity"`
	Persona        Persona        `toml:"persona"`
	Runtime        Runtime        `toml:"runtime"`
	Attention      Attention      `toml:"attention"`
	Worker         Worker         `toml:"worker"`
	Context        Context        `toml:"context"`
	Action         Action         `toml:"action"`
	Policy         Policy         `toml:"policy"`
	LLM            LLM            `toml:"llm"`
	Billing        Billing        `toml:"billing"`
	Memory         Memory         `toml:"memory"`
	Knowledge      Knowledge      `toml:"knowledge"`
	Operator       Operator       `toml:"operator"`
	Web            Web            `toml:"web"`
	Watch          Watch          `toml:"watch"`
	Legacy         Legacy         `toml:"legacy"`
	Tools          Tools          `toml:"tools"`
	Channels       Channels       `toml:"channels"`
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
	LiveDirectOnly    bool `toml:"live_direct_only"`
	LiveRoomProactive bool `toml:"live_room_proactive"`
	MaxPerTick        int  `toml:"max_per_tick"`
	OverloadQueue     int  `toml:"overload_queue"`
	FastDeadlineMS    int  `toml:"fast_deadline_ms"`
	DeepDeadlineMS    int  `toml:"deep_deadline_ms"`
}

type Worker struct {
	Count        int `toml:"count"`
	Queue        int `toml:"queue"`
	FastMaxRunes int `toml:"fast_max_runes"`
	DeepMaxRunes int `toml:"deep_max_runes"`
}

type Context struct {
	CompactionSoftWatermark int `toml:"compaction_soft_watermark"`
	CompactionTailTurns     int `toml:"compaction_tail_turns"`
	Zone2MaxTokens          int `toml:"zone2_max_tokens"`
	Zone3MaxTokens          int `toml:"zone3_max_tokens"`
	ToolFastMaxSteps        int `toml:"tool_fast_max_steps"`
	ToolStrongMaxSteps      int `toml:"tool_strong_max_steps"`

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
	Enabled              bool    `toml:"enabled"`
	BaseURL              string  `toml:"base_url"`
	Model                string  `toml:"model"`
	APIKeyEnv            string  `toml:"api_key_env"`
	TimeoutSeconds       int     `toml:"timeout_seconds"`
	MaxTokens            int     `toml:"max_tokens"`
	PrivateMaxTokens     int     `toml:"private_max_tokens"`
	StructuredThinking   string  `toml:"structured_thinking"`
	Temperature          float64 `toml:"temperature"`
	StrongModel          string  `toml:"strong_model"`
	StrongBaseURL        string  `toml:"strong_base_url"`
	StrongAPIKeyEnv      string  `toml:"strong_api_key_env"`
	StrongTimeoutSeconds int     `toml:"strong_timeout_seconds"`
}

// Billing 配置本地估算金额所用的模型单价；不代表供应商实际账单。
type Billing struct {
	Currency string       `toml:"currency"`
	Prices   []ModelPrice `toml:"prices"`
}

// ModelPrice 定义单个模型的每百万 token 单价。
type ModelPrice struct {
	PeakMultiplier   float64  `toml:"peak_multiplier"`
	PerCall          float64  `toml:"per_call"`
	Model            string   `toml:"model"`
	InputPer1M       float64  `toml:"input_per_1m"`
	CachedInputPer1M *float64 `toml:"cached_input_per_1m"`
	OutputPer1M      float64  `toml:"output_per_1m"`
}

type Memory struct {
	CrossChannelMode            string `toml:"cross_channel_mode"`
	MicroExtractDebounceSeconds int    `toml:"micro_extract_debounce_seconds"`
	CQREnabled                  *bool  `toml:"cqr_enabled"`
	EmbeddingEnabled            bool   `toml:"embedding_enabled"`
	EmbeddingDimension          int    `toml:"embedding_dimension"`
	TopK                        int    `toml:"top_k"`
	EmbeddingBaseURL            string `toml:"embedding_base_url"`
	EmbeddingModel              string `toml:"embedding_model"`
	EmbeddingAPIKeyEnv          string `toml:"embedding_api_key_env"`
	EmbeddingTimeoutSeconds     int    `toml:"embedding_timeout_seconds"`
	EmbeddingBatchSize          int    `toml:"embedding_batch_size"`
	EmbeddingBackfillSeconds    int    `toml:"embedding_backfill_seconds"`
}

// Knowledge 是审核后知识文件的读取配置。
type Knowledge struct {
	Enabled bool   `toml:"enabled"`
	Dir     string `toml:"dir"`
}

type Operator struct {
	TokenEnv string `toml:"token_env"`
}

type Web struct {
	Enabled bool   `toml:"enabled"`
	Addr    string `toml:"addr"`
}

// Watch 是看播/视觉/ASR 感知配置；产品默认主动运行，缺依赖时只降级。
type Watch struct {
	Enabled               bool   `toml:"enabled"`
	AutoStart             bool   `toml:"auto_start"`
	VisionEnabled         bool   `toml:"vision_enabled"`
	AudioEnabled          bool   `toml:"audio_enabled"`
	RoomID                string `toml:"room_id"`
	CookieEnv             string `toml:"cookie_env"`
	CookieFileEnv         string `toml:"cookie_file_env"`
	Quality               string `toml:"quality"`
	FFmpegPath            string `toml:"ffmpeg_path"`
	FFprobePath           string `toml:"ffprobe_path"`
	TempDir               string `toml:"temp_dir"`
	Seconds               int    `toml:"seconds"`
	Frames                int    `toml:"frames"`
	IntervalSeconds       int    `toml:"interval_seconds"`
	ObservationTTLSeconds int    `toml:"observation_ttl_seconds"`
	HTTPTimeoutSeconds    int    `toml:"http_timeout_seconds"`
	VisionBaseURL         string `toml:"vision_base_url"`
	VisionModel           string `toml:"vision_model"`
	VisionAPIKeyEnv       string `toml:"vision_api_key_env"`
	VisionTimeoutSeconds  int    `toml:"vision_timeout_seconds"`
	ASREndpoint           string `toml:"asr_endpoint"`
	ASRTimeoutSeconds     int    `toml:"asr_timeout_seconds"`
}

// Legacy 是旧库只读导入配置；DSN 只从显式环境变量读取。
type Legacy struct {
	DSNEnv string `toml:"dsn_env"`
}

// Tools 是只读工具外部服务配置；URL 为空表示不联网。
type Tools struct {
	WebSearchURL            string   `toml:"web_search_url"`
	WebSearchFallbacks      []string `toml:"web_search_fallbacks"`
	WebSearchProtocol       string   `toml:"web_search_protocol"`
	WebSearchKeyEnv         string   `toml:"web_search_key_env"`
	WebSearchAllowedDomains []string `toml:"web_search_allowed_domains"`
	WebSearchTimeoutSeconds int      `toml:"web_search_timeout_seconds"`
}

type Channels struct {
	Live    BiliLive    `toml:"live"`
	Comment BiliComment `toml:"comment"`
	DM      BiliDM      `toml:"dm"`
	QQ      QQ          `toml:"qq"`
}

type BiliLive struct {
	OwnerIDs       []string `toml:"owner_ids"`
	Enabled        bool     `toml:"enabled"`
	RoomID         string   `toml:"room_id"`
	SelfID         string   `toml:"self_id"`
	CookieEnv      string   `toml:"cookie_env"`
	CookieFileEnv  string   `toml:"cookie_file_env"`
	NodePath       string   `toml:"node_path"`
	ScriptPath     string   `toml:"script_path"`
	SendScriptPath string   `toml:"send_script_path"`
}

type BiliComment struct {
	OwnerIDs        []string `toml:"owner_ids"`
	Enabled         bool     `toml:"enabled"`
	SelfID          string   `toml:"self_id"`
	CookieEnv       string   `toml:"cookie_env"`
	CookieFileEnv   string   `toml:"cookie_file_env"`
	IntervalSeconds int      `toml:"interval_seconds"`
	APIRoot         string   `toml:"api_root"`
	CursorPath      string   `toml:"cursor_path"`
}

type BiliDM struct {
	OwnerIDs        []string `toml:"owner_ids"`
	Enabled         bool     `toml:"enabled"`
	SelfID          string   `toml:"self_id"`
	CookieEnv       string   `toml:"cookie_env"`
	CookieFileEnv   string   `toml:"cookie_file_env"`
	IntervalSeconds int      `toml:"interval_seconds"`
	CursorPath      string   `toml:"cursor_path"`
}

type QQ struct {
	TestThreads         []string `toml:"test_threads"`
	OwnerIDs            []string `toml:"owner_ids"`
	TrustedOwnerRooms   []string `toml:"trusted_owner_rooms"`
	NativeVisionEnabled *bool    `toml:"native_vision_enabled"`
	Enabled             bool     `toml:"enabled"`
	SelfID              string   `toml:"self_id"`
	Endpoint            string   `toml:"endpoint"`
	TokenEnv            string   `toml:"token_env"`
	WebhookAddr         string   `toml:"webhook_addr"`
}

// AllowsTestThread 省略测试范围时维持正常模式，显式空列表拒绝全部。
func (q QQ) AllowsTestThread(thread string) bool {
	return q.TestThreads == nil || slices.Contains(q.TestThreads, thread)
}

func validQQNumber(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == s
}

// OwnerIDsFor 未配置时沿用全局列表，显式空数组关闭该通道的主人身份。
func (c Config) OwnerIDsFor(ch event.Channel) []string {
	var ids []string
	switch ch {
	case event.ChannelDM:
		ids = c.Channels.DM.OwnerIDs
	case event.ChannelQQ:
		ids = c.Channels.QQ.OwnerIDs
	case event.ChannelLive:
		ids = c.Channels.Live.OwnerIDs
	case event.ChannelComment:
		ids = c.Channels.Comment.OwnerIDs
	default:
		return nil
	}
	if ids == nil {
		return c.Identity.OwnerIDs
	}
	return ids
}

// Default 返回安全的本地默认值。
func Default() Config {
	cqr, vision := true, true
	return Config{
		ConfigVersion:  2,
		Retention:      Retention{ContextSnapshotDays: 30, GateDecisionDays: 14, DeliveryAttemptDays: 30},
		ShadowMemory:   ShadowMemory{WorkerConcurrency: 1, BatchSize: 50, QueryTimeoutMS: 3000, TxTimeoutMS: 3000},
		SilenceGate:    SilenceGate{ShadowMode: true},
		SelfPerception: defaultSelfPerception(),
		Growth:         defaultGrowth(),
		DB: DB{DSNEnv: "FISH_REFACTOR_DSN", TimeoutSeconds: 5, MaxOpen: 20, MaxIdle: 10,
			ConnMaxLifetimeSeconds: 1800, MigrateOnStart: true},
		Log:       Log{Level: "info", Dir: "logs"},
		Identity:  Identity{SelfID: "fish", SelfName: "鱼"},
		Persona:   Persona{Dir: "personas/dafeiyu"},
		Runtime:   Runtime{AttentionTickMS: 1000, HeartbeatSeconds: 15, ShutdownTimeoutSeconds: 15},
		Attention: Attention{MaxPerTick: 8, OverloadQueue: 128, FastDeadlineMS: 2000, DeepDeadlineMS: 30000},
		Worker:    Worker{Count: 4, Queue: 256, FastMaxRunes: 40, DeepMaxRunes: 500},
		Context:   Context{MaxPromptTokens: 32768, CompactionSoftWatermark: 28000, CompactionTailTurns: 14, Zone2MaxTokens: 16000, Zone3MaxTokens: 3200, ToolFastMaxSteps: 2, ToolStrongMaxSteps: 4},
		Action:    Action{DryRun: true, AutoApproveLive: true, AutoApproveComment: true},
		LLM: LLM{BaseURL: "https://api.openai.com/v1", Model: "gpt-4o-mini", APIKeyEnv: "FISH_LLM_KEY",
			TimeoutSeconds: 60, MaxTokens: 300, PrivateMaxTokens: 1024, StructuredThinking: "auto", Temperature: 0.8},
		Billing: Billing{Currency: "CNY"},
		Memory: Memory{CrossChannelMode: "shared_all", MicroExtractDebounceSeconds: 45, CQREnabled: &cqr,
			EmbeddingDimension: 1024, TopK: 8,
			EmbeddingBaseURL: "https://api.openai.com/v1", EmbeddingModel: "text-embedding-3-small",
			EmbeddingAPIKeyEnv: "FISH_EMBED_KEY", EmbeddingTimeoutSeconds: 30,
			EmbeddingBatchSize: 32, EmbeddingBackfillSeconds: 60,
		},
		Knowledge: Knowledge{Dir: "personas/dafeiyu/knowledge"},
		Operator:  Operator{TokenEnv: "FISH_OPERATOR_TOKEN"},
		Web:       Web{Enabled: true, Addr: "127.0.0.1:8090"},
		Watch: Watch{
			Enabled: true, AutoStart: true, VisionEnabled: true, AudioEnabled: true,
			Quality: "high", FFmpegPath: "ffmpeg", FFprobePath: "ffprobe", TempDir: "tmp",
			Seconds: 12, Frames: 3, IntervalSeconds: 60, ObservationTTLSeconds: 7200,
			HTTPTimeoutSeconds: 10,
			VisionModel:        "gpt-4o-mini", VisionAPIKeyEnv: "FISH_LLM_KEY", VisionTimeoutSeconds: 30,
			ASREndpoint:       "http://127.0.0.1:9000/v1/audio/transcriptions",
			ASRTimeoutSeconds: 30,
		},
		Legacy: Legacy{DSNEnv: "FISH_LEGACY_DSN"},
		Tools:  Tools{WebSearchProtocol: "generic", WebSearchTimeoutSeconds: 10},
		Channels: Channels{
			Live: BiliLive{CookieEnv: "FISH_BILI_COOKIE", CookieFileEnv: "FISH_BILI_COOKIE_FILE",
				NodePath: "node", ScriptPath: "tools/bili-whale/danmaku-await.mjs",
				SendScriptPath: "tools/bili-whale/danmaku.mjs"},
			Comment: BiliComment{CookieEnv: "FISH_BILI_COOKIE", CookieFileEnv: "FISH_BILI_COOKIE_FILE",
				IntervalSeconds: 60, APIRoot: "https://api.bilibili.com",
				CursorPath: "state/comment-cursor.json"},
			DM: BiliDM{CookieEnv: "FISH_BILI_COOKIE", CookieFileEnv: "FISH_BILI_COOKIE_FILE",
				IntervalSeconds: 120, CursorPath: "state/dm-cursor.json"},
			QQ: QQ{NativeVisionEnabled: &vision, TokenEnv: "FISH_QQ_TOKEN", WebhookAddr: "127.0.0.1:8088"},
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
	if strings.EqualFold(strings.TrimSpace(cfg.Tools.WebSearchProtocol), "bocha") && strings.TrimSpace(cfg.Tools.WebSearchURL) == "" {
		cfg.Tools.WebSearchURL = "https://api.bochaai.com/v1/web-search"
	}
	cfg.ShadowMemory.Enabled = cfg.EffectiveShadowMemoryEnabled()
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
	if value, ok := os.LookupEnv("FISH_LLM_STRONG_BASE_URL"); ok && value != "" {
		cfg.LLM.StrongBaseURL = value
	}
	if value, ok := os.LookupEnv("FISH_LLM_STRONG_MODEL"); ok && value != "" {
		cfg.LLM.StrongModel = value
	}
	if value, ok := os.LookupEnv("FISH_GROWTH_MODEL"); ok && value != "" {
		cfg.Growth.Model = value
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

// StrongLLMKey 从 Strong 档配置指定环境变量解析；未单独指定时优雅回退默认 LLMKey。
func (c Config) StrongLLMKey() string {
	if env := strings.TrimSpace(c.LLM.StrongAPIKeyEnv); env != "" {
		return strings.TrimSpace(os.Getenv(env))
	}
	return c.LLMKey()
}

// HasStrongLLM 判断是否显式配置了独立的 Strong 档模型路由。
func (c Config) HasStrongLLM() bool {
	return strings.TrimSpace(c.LLM.StrongModel) != "" ||
		strings.TrimSpace(c.LLM.StrongBaseURL) != "" ||
		strings.TrimSpace(c.LLM.StrongAPIKeyEnv) != "" ||
		c.LLM.StrongTimeoutSeconds > 0
}

// EffectiveStrongLLM 返回缺失字段向默认模型优雅回退后的 Strong 档连接配置。
func (c Config) EffectiveStrongLLM() (baseURL, model, apiKey string, timeout time.Duration) {
	baseURL = strings.TrimSpace(c.LLM.StrongBaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(c.LLM.BaseURL)
	}
	model = strings.TrimSpace(c.LLM.StrongModel)
	if model == "" {
		model = strings.TrimSpace(c.LLM.Model)
	}
	apiKey = c.StrongLLMKey()
	timeoutSec := c.LLM.StrongTimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = c.LLM.TimeoutSeconds
	}
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	return baseURL, model, apiKey, time.Duration(timeoutSec) * time.Second
}

// EmbeddingKey 从配置指定环境变量解析；未设置时允许本地无鉴权端点。
func (c Config) EmbeddingKey() string {
	return strings.TrimSpace(os.Getenv(c.Memory.EmbeddingAPIKeyEnv))
}

// OperatorToken 从配置指定环境变量解析。
func (c Config) OperatorToken() string {
	return strings.TrimSpace(os.Getenv(c.Operator.TokenEnv))
}

// EffectivePrivateMaxTokens 返回私聊（B 站私信 / QQ 私聊）生效输出 token 预算，确保不低于默认公屏预算。
func (c Config) EffectivePrivateMaxTokens() int {
	priv := c.LLM.PrivateMaxTokens
	if priv <= 0 {
		priv = 1024
	}
	if c.LLM.MaxTokens > priv {
		return c.LLM.MaxTokens
	}
	return priv
}

// EffectiveStructuredThinking 返回结构化 JSON 任务生效的 thinking 控制模式（auto/disabled/enabled/omit）。
func (c Config) EffectiveStructuredThinking() string {
	mode := strings.ToLower(strings.TrimSpace(c.LLM.StructuredThinking))
	if mode == "" {
		return "auto"
	}
	return mode
}

func validThinkingMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "auto", "disabled", "enabled", "omit":
		return true
	default:
		return false
	}
}

// Validate 做结构校验，不读取凭据。
func (c Config) Validate() error {
	if err := c.Plugins.Validate(); err != nil {
		return err
	}
	for _, days := range []int{c.Retention.ContextSnapshotDays, c.Retention.GateDecisionDays, c.Retention.DeliveryAttemptDays} {
		if days < 1 || days > 36500 {
			return errors.New("retention 保留天数须为 1–36500 的整数")
		}
	}
	if c.Memory.CrossChannelMode != "scheme_c" && c.Memory.CrossChannelMode != "shared_all" {
		return errors.New("memory.cross_channel_mode 仅支持 scheme_c 或 shared_all")
	}
	if n := c.Memory.MicroExtractDebounceSeconds; n < 30 || n > 60 {
		return fmt.Errorf("memory.micro_extract_debounce_seconds 应为 30–60")
	}
	for _, thread := range c.Channels.QQ.TestThreads {
		self := c.Channels.QQ.SelfID
		group, g := strings.CutPrefix(thread, "qq:group:")
		peer, p := strings.CutPrefix(thread, "qq:"+self+":private:")
		validThread := g && validQQNumber(group) || p && validQQNumber(peer) && peer != self
		if !validQQNumber(self) || !validThread {
			return errors.New("QQ 测试范围须为规范群线程或本账号私聊线程")
		}
	}
	for _, room := range c.Channels.QQ.TrustedOwnerRooms {
		if !strings.HasPrefix(room, "qq:group:") || strings.TrimSpace(strings.TrimPrefix(room, "qq:group:")) == "" {
			return fmt.Errorf("可信群须为 QQ 群线程")
		}
	}
	if !c.ShadowMemory.validSchedule() {
		return errors.New("shadow_memory L3 必须关闭，调度参数须非负且时间不超过一天")
	}
	if v := c.ShadowMemory; c.EffectiveShadowMemoryEnabled() && (v.WorkerConcurrency != 1 || v.BatchSize < 1 || v.BatchSize > 500 || v.QueryTimeoutMS < 1 || v.QueryTimeoutMS > 30000 || v.TxTimeoutMS < 1 || v.TxTimeoutMS > 30000) {
		return errors.New("shadow_memory 仅支持单消费者、1..500 条及 1..30000ms 超时")
	}
	if err := c.SelfPerception.validate(); err != nil {
		return err
	}
	if err := c.Growth.validate(); err != nil {
		return err
	}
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
	if c.Context.CompactionTailTurns < 12 || c.Context.CompactionTailTurns > 16 {
		return errors.New("context.compaction_tail_turns 必须在 12..16")
	}
	if min(c.Context.CompactionSoftWatermark, c.Context.Zone2MaxTokens, c.Context.Zone3MaxTokens, c.Context.ToolFastMaxSteps, c.Context.ToolStrongMaxSteps) <= 0 {
		return errors.New("上下文预算、水位和工具步数必须为正")
	}
	if c.Context.MaxPromptTokens < 1000 {
		return errors.New("context.max_prompt_tokens 过小")
	}
	if c.Memory.EmbeddingDimension != 1024 {
		return fmt.Errorf("memory.embedding_dimension 必须为 1024，当前 %d", c.Memory.EmbeddingDimension)
	}
	if c.Memory.EmbeddingEnabled {
		if strings.TrimSpace(c.Memory.EmbeddingBaseURL) == "" || strings.TrimSpace(c.Memory.EmbeddingModel) == "" ||
			strings.TrimSpace(c.Memory.EmbeddingAPIKeyEnv) == "" {
			return errors.New("启用 embedding 时 base_url/model/api_key_env 不能为空")
		}
		if c.Memory.EmbeddingTimeoutSeconds <= 0 || c.Memory.EmbeddingBatchSize <= 0 || c.Memory.EmbeddingBackfillSeconds <= 0 {
			return errors.New("embedding timeout/batch/backfill 必须为正")
		}
	}
	if c.Knowledge.Enabled && strings.TrimSpace(c.Knowledge.Dir) == "" {
		return errors.New("启用 knowledge 时 dir 不能为空")
	}
	if c.LLM.Enabled {
		if strings.TrimSpace(c.LLM.BaseURL) == "" || strings.TrimSpace(c.LLM.Model) == "" || strings.TrimSpace(c.LLM.APIKeyEnv) == "" {
			return errors.New("启用 LLM 时 base_url/model/api_key_env 不能为空")
		}
		if c.LLM.TimeoutSeconds <= 0 {
			return errors.New("llm.timeout_seconds 必须为正")
		}
	}
	if c.LLM.PrivateMaxTokens < 0 {
		return errors.New("llm.private_max_tokens 不能为负")
	}
	if !validThinkingMode(c.LLM.StructuredThinking) {
		return errors.New("llm.structured_thinking 必须是 auto/disabled/enabled/omit")
	}
	if c.LLM.StrongTimeoutSeconds < 0 {
		return errors.New("llm.strong_timeout_seconds 不能为负")
	}
	seenModels := map[string]struct{}{}
	for _, price := range c.Billing.Prices {
		model := strings.ToLower(strings.TrimSpace(price.Model))
		if model == "" {
			return errors.New("billing.prices.model 不能为空")
		}
		if _, dup := seenModels[model]; dup {
			return fmt.Errorf("billing.prices.model 重复：%s", price.Model)
		}
		seenModels[model] = struct{}{}
		if !validPriceNumber(price.PeakMultiplier) || !validPriceNumber(price.PerCall) || !validPriceNumber(price.InputPer1M) || !validPriceNumber(price.OutputPer1M) {
			return fmt.Errorf("billing.prices(%s) 单价必须为非负有限数", price.Model)
		}
		if price.CachedInputPer1M != nil && !validPriceNumber(*price.CachedInputPer1M) {
			return fmt.Errorf("billing.prices(%s) 缓存命中单价必须为非负有限数", price.Model)
		}
	}
	if c.Web.Enabled && strings.TrimSpace(c.Web.Addr) == "" {
		return errors.New("web.addr 不能为空")
	}
	if c.Watch.Enabled {
		if strings.TrimSpace(c.Watch.Quality) == "" ||
			strings.TrimSpace(c.Watch.FFmpegPath) == "" || strings.TrimSpace(c.Watch.FFprobePath) == "" ||
			strings.TrimSpace(c.Watch.TempDir) == "" {
			return errors.New("启用 watch 时 quality/ffmpeg/ffprobe/temp 不能为空")
		}
		if c.Watch.VisionEnabled && strings.TrimSpace(c.Watch.VisionModel) == "" {
			return errors.New("启用视觉时 watch.vision_model 不能为空")
		}
		if c.Watch.Seconds < 1 || c.Watch.Seconds > 600 || c.Watch.Frames < 1 || c.Watch.Frames > 5 ||
			c.Watch.IntervalSeconds < 5 || c.Watch.ObservationTTLSeconds < 60 ||
			c.Watch.HTTPTimeoutSeconds <= 0 || c.Watch.VisionTimeoutSeconds <= 0 || c.Watch.ASRTimeoutSeconds <= 0 {
			return errors.New("watch seconds/frames/timeout 配置无效")
		}
	}
	if c.Tools.WebSearchURL != "" {
		switch strings.ToLower(strings.TrimSpace(c.Tools.WebSearchProtocol)) {
		case "generic", "serper", "bing", "searxng", "bocha":
		default:
			return errors.New("tools.web_search_protocol 必须是 generic/serper/bing/searxng/bocha")
		}
		if c.Tools.WebSearchTimeoutSeconds <= 0 {
			return errors.New("tools.web_search_timeout_seconds 必须为正")
		}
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

func validPriceNumber(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

type Retention struct {
	ContextSnapshotDays int `toml:"context_snapshot_days"`
	GateDecisionDays    int `toml:"gate_decision_log_days"`
	DeliveryAttemptDays int `toml:"delivery_attempt_days"`
}
