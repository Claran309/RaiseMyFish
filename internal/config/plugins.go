package config

import (
	"RaiseMyFish/internal/core/plugin"
	"fmt"
)

type Plugins struct {
	Enabled bool                     `toml:"enabled"`
	Dir     string                   `toml:"dir"`
	Items   map[string]PluginOptions `toml:"items"`
}
type PluginOptions struct {
	ScheduleChannel  string                 `toml:"schedule_channel"`
	ScheduleScope    string                 `toml:"schedule_scope"`
	Enabled          *bool                  `toml:"enabled"`
	OutputStyle      plugin.OutputMode      `toml:"output_style"`
	RequireAtInGroup *bool                  `toml:"require_at_in_group"`
	Permission       *plugin.PermissionSpec `toml:"permission"`
	Config           map[string]any         `toml:"config"`
}

func (c Plugins) Validate() error {
	for id, o := range c.Items {
		if o.ScheduleChannel != "" || o.ScheduleScope != "" {
			target := plugin.PermissionSpec{AllowedChannels: []string{o.ScheduleChannel}, AllowedScopes: []string{o.ScheduleScope}, MinRole: "anyone"}
			if !target.Valid() {
				return fmt.Errorf("plugins.items.%s 定时目标无效", id)
			}
		}
		if !plugin.ValidID(id) || o.Permission != nil && !o.Permission.Valid() || o.OutputStyle != "" && o.OutputStyle != plugin.Direct && o.OutputStyle != plugin.PersonaWrap {
			return fmt.Errorf("plugins.items.%s 配置无效", id)
		}
	}
	return nil
}
