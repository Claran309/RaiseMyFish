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
	got := pool.reflectReply(t.Context(), cc.Snapshot{Rendered: "无关资料", RecentTurns: []cc.RecentTurn{{Text: "上一句"}}}, attention.Opportunity{Channel: event.ChannelComment}, false, "短", false)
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
	// 普通闲聊中出现带引号的英文词（非 JSON 键值）不应误拦截。
	if normalizeReply(`我不太懂 "action" 这个英文词`) == "" {
		t.Error("普通文本中非 JSON 键不应被误拦截")
	}
	if normalizeReply(`前缀 {"action": "memory_search"`) != "" {
		t.Error("残缺工具 JSON 应被拦截")
	}
}

func TestA2DirectReplyTemperature(t *testing.T) {
	reqFlat := buildReplyReasonerRequest("sys", cc.Snapshot{ID: "s1", Rendered: "ctx"}, attention.Opportunity{ID: "op1", Channel: event.ChannelQQ}, 300, 40, false, 0.55, nil)
	if reqFlat.Temperature != 0.55 {
		t.Fatalf("直出平铺路径未透传自定义温度：got %v want 0.55", reqFlat.Temperature)
	}
	plan := &cc.FourZonePrompt{Active: true, Zone2Session: "z2"}
	reqZone := buildReplyReasonerRequest("sys", cc.Snapshot{ID: "s2", PromptPlan: plan}, attention.Opportunity{ID: "op2", Channel: event.ChannelQQ}, 300, 40, false, 0.55, nil)
	if reqZone.Temperature != 0.55 {
		t.Fatalf("直出 4-Zone 路径未透传自定义温度：got %v want 0.55", reqZone.Temperature)
	}
}
