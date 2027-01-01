package pluginhost

import (
	"RaiseMyFish/internal/config"
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"testing"
	"time"
)

func TestDigestFailClosed(t *testing.T) {
	o := Options{Config: config.Plugins{Enabled: true}, OnSchedule: func(context.Context, string, string) {}}
	if err := AddDigestPlugins(&o, nil, nil); err != nil {
		t.Fatal(err)
	}
	r, err := NewRegistry(o)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, id := range []string{"thread_digest", "daily_group_summary"} {
		if _, err := r.Invoke(t.Context(), id, p.Request{Access: p.Access{Channel: "qq", Scope: "group", Role: "owner"}}); err == nil {
			t.Fatal(id)
		}
	}
	if err := RunDailySummary(t.Context(), r, time.Now()); err != nil {
		t.Fatal(err)
	}
}
