package worker

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/attention"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/obs"
)

type a2Review struct{ r reasoner.Request }

func (f *a2Review) Generate(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
	f.r = r
	return reasoner.Response{Text: "更完整的正文"}, nil
}
func TestA2Review(t *testing.T) {
	f := new(a2Review)
	pool := Pool{deps: Deps{Reasoner: f, Now: time.Now, Metrics: obs.NewMetrics(10), MaxDeepRunes: 100}}
	got := pool.reflectReply(t.Context(), cc.Snapshot{Rendered: "无关资料", RecentTurns: []cc.RecentTurn{{Text: "上一句"}}}, attention.Opportunity{Channel: event.ChannelQQ}, false, "短", false)
	if got != "更完整的正文" || strings.Contains(f.r.User, "无关资料") || !strings.Contains(f.r.User, "上一句") {
		t.Error(got, f.r.User)
	}
}
func TestA2Think(t *testing.T) {
	for _, v := range []string{"<think>隐藏</think>正文", "正文<think>隐藏"} {
		if normalizeReply(v) != "正文" {
			t.Error(v)
		}
	}
}
