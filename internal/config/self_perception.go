package config

import (
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"
)

// SelfPerception 配置 V4-M3.5 自身与时间感知生产者与 SelfExperienceIngestor 参数。
// 全部字段均可省略，保持与既有 TOML 配置 100% 向后兼容。
type SelfPerception struct {
	Enabled                   bool   `toml:"enabled"`
	TimeZone                  string `toml:"timezone"`
	HeartbeatSeconds          int    `toml:"heartbeat_seconds"`
	RestartMinDowntimeSeconds int    `toml:"restart_min_downtime_seconds"`
	ChannelDebounceSeconds    int    `toml:"channel_debounce_seconds"`
	ChannelSustainedSeconds   int    `toml:"channel_sustained_seconds"`
	RoutingWindowSeconds      int    `toml:"routing_window_seconds"`
	RoutingSustainedSeconds   int    `toml:"routing_sustained_seconds"`
}

func defaultSelfPerception() SelfPerception {
	return SelfPerception{
		Enabled:                   false,
		TimeZone:                  "Asia/Shanghai",
		HeartbeatSeconds:          60,
		RestartMinDowntimeSeconds: 300,
		ChannelDebounceSeconds:    30,
		ChannelSustainedSeconds:   60,
		RoutingWindowSeconds:      300,
		RoutingSustainedSeconds:   120,
	}
}

func (s SelfPerception) validate() error {
	if tz := strings.TrimSpace(s.TimeZone); tz != "" && !strings.EqualFold(tz, "UTC+8") {
		if _, err := time.LoadLocation(tz); err != nil {
			return fmt.Errorf("self_perception.timezone 无效 (%q): %w", tz, err)
		}
	}
	if s.HeartbeatSeconds < 0 || s.RestartMinDowntimeSeconds < 0 ||
		s.ChannelDebounceSeconds < 0 || s.ChannelSustainedSeconds < 0 ||
		s.RoutingWindowSeconds < 0 || s.RoutingSustainedSeconds < 0 {
		return errors.New("self_perception 时间参数不能为负")
	}
	if s.ChannelDebounceSeconds > 60 {
		return errors.New("self_perception.channel_debounce_seconds 不能超过 60")
	}
	return nil
}
