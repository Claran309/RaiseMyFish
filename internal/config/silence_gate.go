package config

// SilenceGate 配置 V4 主动沉默门控与影子模式开关。
// 默认 ShadowMode=true，用于上线前完整执行折叠、门控与 gate_decision_log 审计而不改变既有 V2 发送行为。
type SilenceGate struct {
	Enabled    bool `toml:"enabled"`
	ShadowMode bool `toml:"shadow_mode"`
}
