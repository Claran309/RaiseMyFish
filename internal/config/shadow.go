package config

import (
	c "RaiseMyFish/internal/core/cognition"
	"time"
)

type ShadowMemory struct {
	ConsolidationEnabled bool `toml:"consolidation_enabled"`
	Enabled              bool `toml:"enabled"`
	WorkerConcurrency    int  `toml:"worker_concurrency"`
	BatchSize            int  `toml:"batch_size"`
	QueryTimeoutMS       int  `toml:"query_timeout_ms"`
	TxTimeoutMS          int  `toml:"tx_timeout_ms"`
	L2Enabled            bool `toml:"l2_enabled"`
	L3Enabled            bool `toml:"l3_enabled"`
	QuietSeconds         int  `toml:"quiet_seconds"`
	CooldownSeconds      int  `toml:"cooldown_seconds"`
	Backlog              int  `toml:"backlog"`
	MaxNoops             int  `toml:"max_noops"`
	MaxIntentChainDepth  int  `toml:"max_intent_chain_depth"`
}

func (v ShadowMemory) validSchedule() bool {
	return !v.L3Enabled && min(v.QuietSeconds, v.CooldownSeconds, v.Backlog, v.MaxNoops, v.MaxIntentChainDepth) >= 0 && max(v.QuietSeconds, v.CooldownSeconds) <= 86400
}
func (v ShadowMemory) Schedule() c.Schedule {
	return c.Schedule{L2Enabled: v.L2Enabled, L3Enabled: v.L3Enabled, Quiet: time.Duration(v.QuietSeconds) * time.Second, Cooldown: time.Duration(v.CooldownSeconds) * time.Second, Backlog: v.Backlog, MaxNoops: v.MaxNoops, MaxIntentChainDepth: v.MaxIntentChainDepth}.Defaults()
}
