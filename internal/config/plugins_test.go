package config

import (
	"github.com/pelletier/go-toml/v2"
	"strings"
	"testing"
)

func TestPluginTarget(t *testing.T) {
	for _, v := range []PluginOptions{{ScheduleChannel: "qq"}, {ScheduleScope: "group"}, {ScheduleChannel: "other", ScheduleScope: "private"}} {
		if (Plugins{Items: map[string]PluginOptions{"dice": v}}).Validate() == nil {
			t.Fatal("目标无效")
		}
	}
	var c Plugins
	if err := toml.NewDecoder(strings.NewReader("[items.dice]\nschedule_channel='qq'\nschedule_scope='group'\nenabled=false\n[items.dice.config]\nsides=8")).DisallowUnknownFields().Decode(&c); err != nil || c.Validate() != nil || *c.Items["dice"].Enabled {
		t.Fatal(err)
	}
}
