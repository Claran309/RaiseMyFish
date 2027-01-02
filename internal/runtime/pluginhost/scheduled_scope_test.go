package pluginhost

import (
	"context"
	"testing"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	p "RaiseMyFish/internal/core/plugin"
)

func TestScheduledScopeBeforePolling(t *testing.T) {
	ctx := t.Context()
	const outside = "qq:group:99"
	o := Options{
		Config: config.Plugins{
			Enabled: true,
			Dir:     "../../../plugins",
			Items: map[string]config.PluginOptions{
				dailyID: {Config: map[string]any{"groups": []any{outside}}},
			},
		},
		KV:                   inmem.NewPluginStore(),
		OnSchedule:           func(context.Context, string, string) {},
		AllowScheduledThread: func(s string) bool { return s == "qq:group:10" },
	}
	if err := AddDigestPlugins(&o, inmem.New().EventLog, nil); err != nil {
		t.Fatal(err)
	}
	for _, b := range o.Builtins {
		if b.Manifest().ID == dailyID && len(b.Manifest().Schedules) > 0 {
			t.Fatal("范围外群不应注册日报")
		}
	}
	r, err := NewRegistryContext(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.saveSubs(ctx, "weather", []subscription{{ThreadID: outside, Channel: "qq", Scope: "group", Nonce: "fixture", Target: "合成城市", ActorID: "7"}}); err != nil {
		t.Fatal(err)
	}
	r.active["weather"].run = serviceFixture(func(p.Request) string {
		t.Fatal("范围外不应请求上游")
		return ""
	})
	if err = r.PollSubscriptions(ctx, "weather", func(context.Context, Push) error {
		t.Fatal("不应发布")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
