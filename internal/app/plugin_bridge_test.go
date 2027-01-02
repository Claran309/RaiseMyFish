package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/plugin"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/pluginhost"
)

func TestPluginStartupCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host, err := pluginhost.NewRegistryContext(ctx, pluginhost.Options{
		Config: config.Plugins{Enabled: true, Dir: t.TempDir()},
		Embed: func(child context.Context, _ []string) ([][]float32, error) {
			cancel()
			if child.Err() == nil {
				t.Fatal("启动取消未传递给原型同步")
			}
			return nil, child.Err()
		},
	})
	if host != nil {
		host.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的插件初始化不应发布: %v", err)
	}
}

type pluginFixture struct {
	calls  atomic.Int32
	strict atomic.Bool
}

func (f *pluginFixture) Generate(_ context.Context, _ reasoner.Request) (reasoner.Response, error) {
	f.calls.Add(1)
	return reasoner.Response{Text: "合成回复", PromptTokens: 20}, nil
}
func (f *pluginFixture) GenerateTools(_ context.Context, q reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	f.calls.Add(1)
	for _, tool := range q.Tools {
		if tool.Name == "calc" {
			f.strict.Store(tool.Strict)
		}
	}
	return reasoner.ToolResponse{Calls: []reasoner.ToolCall{{Name: "calc", Arguments: `{"args":"3+4"}`}}, PromptTokens: 10}, nil
}
func TestPluginBridge(t *testing.T) {
	ctx := t.Context()
	model := new(pluginFixture)
	a, err := NewDemo(ctx, DemoOptions{Reasoner: model, LLMEnabled: true, Plugins: config.Plugins{Enabled: true, Dir: t.TempDir()}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	e := event.Event{Source: "onebot", Channel: event.ChannelQQ, ThreadID: "qq:fish:private:peer", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, ActorID: "peer", Text: "/calc 2+3"}
	aud := event.Audience{ThreadID: e.ThreadID, Channel: e.Channel, ActorID: e.ActorID, Private: true}
	if help := a.qqHelpText(e); !strings.Contains(help, "/calc") || strings.Contains(help, "/status") {
		t.Fatal(help)
	}
	direct, fact, _ := a.pluginTurn(ctx, e, aud)
	if direct != "" || !strings.Contains(fact, `<plugin-fact plugin="calc">`) || !strings.Contains(fact, "5") || model.calls.Load() != 0 {
		t.Fatal(direct, fact)
	}
	e.Text = "请帮我计算一下 3+4 等于多少"
	_, fact, _ = a.pluginTurn(ctx, e, aud)
	if !model.strict.Load() || !strings.Contains(fact, "7") || model.calls.Load() != 1 {
		t.Fatal(fact, a.PluginMetrics())
	}
	_, err = (pluginModel{a}).Complete(ctx, "fixture", "测试")
	shadowCheck(t, err)
	usage, err := a.Stores.Usage.SummarizeUsage(ctx, obs.UsageQuery{})
	shadowCheck(t, err)
	for _, purpose := range []string{"plugin_proxy", "plugin_sidecar"} {
		if usage.ByPurpose[purpose].Calls != 1 {
			t.Fatal(usage)
		}
	}
	shadowCheck(t, a.PluginHost().Disable("calc"))
	if strings.Contains(a.qqHelpText(e), "/calc") {
		t.Fatal("禁用后残留帮助")
	}
	e.Text = "/calc 2+3"
	if d, f, _ := a.pluginTurn(ctx, e, aud); d != "" || f != "" || model.calls.Load() != 2 {
		t.Fatal("禁用后仍执行")
	}
	shadowCheck(t, a.PluginHost().Enable("calc"))
	if _, f, _ := a.pluginTurn(ctx, e, aud); f == "" {
		t.Fatal("恢复失败")
	}
}

func TestPluginDirectLedger(t *testing.T) {
	ctx := t.Context()
	model := new(pluginFixture)
	a, err := NewDemo(ctx, DemoOptions{AutoApproveDM: true, Reasoner: model, Plugins: config.Plugins{Enabled: true, Dir: t.TempDir(), Items: map[string]config.PluginOptions{"calc": {OutputStyle: plugin.Direct}}}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	now := time.Now().Add(-5 * time.Second)
	e := event.Event{ID: "plugin-test", DedupeKey: "plugin-test", Source: "onebot", Channel: event.ChannelQQ, ThreadID: "qq:fish:private:peer", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, ActorID: "peer", AddresseeID: "fish", Tags: []string{"direct"}, Salience: 1, Text: "/calc 2+3", OccurredAt: now, ReceivedAt: now}
	for range 2 {
		_, err := a.Ingest(ctx, e)
		shadowCheck(t, err)
	}
	// Ingest 只保证入队，等待场景投影完成后再评估本轮机会。
	shadowCheck(t, a.Room.Wait(ctx, e.ThreadID))
	_, err = a.Tick(ctx)
	shadowCheck(t, err)
	stats, _ := a.DryRunStats()
	if stats.Sent != 1 || model.calls.Load() != 0 || a.PluginMetrics()["plugin_succeeded"] != 1 {
		t.Fatal(stats, model.calls.Load(), a.PluginMetrics())
	}
}

func TestPluginLiveDirect(t *testing.T) {
	ctx := t.Context()
	auto := true
	model := new(pluginFixture)
	a, err := NewDemo(ctx, DemoOptions{SelfName: "肥鱼", AutoApproveLive: &auto, Reasoner: model,
		Plugins: config.Plugins{Enabled: true, Dir: t.TempDir(), Items: map[string]config.PluginOptions{"calc": {OutputStyle: plugin.Direct}}}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	e := ingestLiveDanmaku(t, ctx, a, "live:fixture", "live-calc", "peer", "甲", "@肥鱼 /calc 2+3", time.Now())
	_, err = a.Tick(ctx)
	shadowCheck(t, err)
	act, err := a.Stores.Actions.GetByKey(ctx, "reply:"+e.ThreadID+":"+e.ID)
	shadowCheck(t, err)
	if !act.Said() || act.Text != "5" || model.calls.Load() != 0 {
		t.Fatal(act.Text, model.calls.Load(), a.PluginMetrics())
	}
}

func TestPluginFinalEvidence(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	backend := newTestBackend(now)
	var calls atomic.Int32
	a, err := NewDemo(ctx, DemoOptions{Backend: backend, AutoApproveDM: true,
		Plugins: config.Plugins{Enabled: true, Dir: t.TempDir()},
		Script: func(q reasoner.Request) (reasoner.Response, error) {
			if q.Purpose == "tool_react" && calls.Add(1) == 1 {
				return reasoner.Response{Text: `{"action":"viewer_profile","args":"peer"}`}, nil
			}
			return reasoner.Response{Text: `{"action":"final","final":"答案是五。"}`}, nil
		}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	const thread = "dm:plugin"
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{ID: "dm-calc", ThreadID: thread, Channel: event.ChannelDM,
		ActorID: "peer", ActorName: "甲", AddresseeID: "peer", Kind: event.KindMessage, Text: "/calc 2+3", Scope: event.ScopeUserPrivate, OccurredAt: now}, "fish", "peer", "dm-calc"))
	shadowCheck(t, a.Room.Wait(ctx, thread))
	_, err = a.Tick(ctx)
	shadowCheck(t, err)
	snaps, err := backend.Contexts.ListSnapshots(ctx, thread, 10)
	shadowCheck(t, err)
	for _, s := range snaps {
		if !strings.HasSuffix(s.ID, "-final") {
			continue
		}
		if len(s.ToolEvidence) != 2 || !strings.Contains(s.Rendered, `<plugin-fact plugin="calc">5</plugin-fact>`) {
			t.Fatalf("重编译后证据不完整: %+v", s.ToolEvidence)
		}
		return
	}
	t.Fatalf("未生成工具快照: %d 次工具请求, %v", calls.Load(), a.PluginMetrics())
}

func TestPluginPoke(t *testing.T) {
	ctx := t.Context()
	a, err := NewDemo(ctx, DemoOptions{Plugins: config.Plugins{Enabled: true, Dir: t.TempDir()}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	now := time.Now().Add(-5 * time.Second)
	e := event.Event{ID: "notice-a", Source: "onebot", Channel: event.ChannelQQ, ThreadID: "qq:group:g", Scope: event.ScopeRoom, Kind: event.KindMessage, ActorID: "peer", AddresseeID: "fish", Text: "戳了戳你", Tags: []string{"qq_poke", "qq_notice", "direct"}, OccurredAt: now, ReceivedAt: now, Payload: []byte(`{"notice_type":"notify","sub_type":"poke","user_id":"peer","target_id":"fish","self_id":"fish","group_id":"g","message_type":"group"}`)}
	if handled, _, _ := a.preparePluginEvent(ctx, &e); handled {
		t.Fatal("首次戳被拦截")
	}
	_, fact, _ := a.pluginTurn(ctx, e, event.Audience{Channel: e.Channel, ThreadID: e.ThreadID, ActorID: e.ActorID})
	if !strings.Contains(fact, `plugin="poke"`) {
		t.Fatal(fact)
	}
	e.ID = "notice-b"
	handled, res, err := a.preparePluginEvent(ctx, &e)
	if err != nil || !handled || res.Event.Kind != event.KindPresence || res.Event.AddresseeID != "" {
		t.Fatal(handled, res, err)
	}
}

func TestFreezeGroupCommands(t *testing.T) {
	m := new(pluginFixture)
	a, err := NewDemo(t.Context(), DemoOptions{Reasoner: m, LLMEnabled: true, Plugins: config.Plugins{Enabled: true, Dir: "../../plugins"}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(t.Context())) }()
	e := event.Event{Source: "onebot", Channel: event.ChannelQQ, ThreadID: "qq:group:fixture", Kind: event.KindMessage, Scope: event.ScopeRoom, ActorID: "peer", Seq: 1}
	aud := event.Audience{ThreadID: e.ThreadID, Channel: e.Channel, ActorID: e.ActorID}
	for _, text := range []string{"@助手 /dice 1d6", "【@我】 /dice 1d6", "/dice 1d6", "@他人 /dice 1d6", "@助手 /digest 20"} {
		e.Text = text
		d, f, _ := a.pluginTurn(t.Context(), e, aud)
		if !strings.Contains(d, "@") || f != "" || m.calls.Load() != 0 || a.PluginMetrics()["plugin_invoked"] != 0 {
			t.Errorf("文本命令 %s: %q %q", text, d, f)
		}
	}
	e.Text = "【@他人】 /dice 1d6"
	if d, f, _ := a.pluginTurn(t.Context(), e, aud); d != "" || f != "" || m.calls.Load() != 0 {
		t.Fatal("他人点名被接管")
	}
	e.Payload = []byte(`{"at_self":true}`)
	e.Text = "【@我】 /system_status"
	if d, f, _ := a.pluginTurn(t.Context(), e, aud); !strings.Contains(d, "无权") || f != "" || m.calls.Load() != 0 {
		t.Fatal("身份权限", d, f)
	}
	for text, want := range map[string]string{"【@我】 /dice 1d6": "1d6", "【@我】 /digest 20": "0条"} {
		e.Text = text
		_, f, _ := a.pluginTurn(t.Context(), e, aud)
		if !strings.Contains(f, want) || m.calls.Load() != 0 {
			t.Errorf("%s %q", text, f)
		}
	}
	for _, id := range []string{"calc", "system_status", "dice", "link_parser", "weather", "bili_sub", "thread_digest", "daily_group_summary", "poke"} {
		for _, op := range []string{"disable", "enable", "reload"} {
			shadowCheck(t, a.plugins.host.Control(id, op))
		}
	}
	e.Text = "【@我】 /calc"
	if d, _, _ := a.pluginTurn(t.Context(), e, aud); !strings.Contains(d, "算式") {
		t.Error(d)
	}
}
