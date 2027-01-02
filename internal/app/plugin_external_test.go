package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/obs"
)

func TestSubscriptionAccount(t *testing.T) {
	g := &dmSendGuard{qqSelfID: "22"}
	act := action.Action{Proposal: action.Proposal{Channel: event.ChannelQQ, IdempotencyKey: "plugin:weather:key", ActorID: "11", ThreadID: "qq:11:private:7", AddresseeID: "7"}}
	if g.prepareAndAdmit(t.Context(), act) == nil {
		t.Fatal("旧账号动作获准投递")
	}
	act.ActorID = "22"
	if g.prepareAndAdmit(t.Context(), act) == nil {
		t.Fatal("旧账号线程获准投递")
	}
	act.ThreadID = "qq:22:private:7"
	shadowCheck(t, g.prepareAndAdmit(t.Context(), act))
}

func TestSubscriptionLedger(t *testing.T) {
	ctx := t.Context()
	for _, auto := range []bool{true, false} {
		m := new(pluginFixture)
		a, err := NewDemo(ctx, DemoOptions{AutoApproveDM: auto, Reasoner: m, LLMEnabled: true, Plugins: config.Plugins{Enabled: true, Dir: t.TempDir()}})
		shadowCheck(t, err)
		for _, bad := range []string{"qq:group:", "qq:group:x", "qq:fish:private:8", "qq:other:private:7", "live:1"} {
			if a.publishPlugin(ctx, "weather", bad, "7", "abc", "测试") == nil {
				t.Fatal(bad)
			}
		}
		for range 2 {
			err := a.publishPlugin(ctx, "weather", "qq:group:123", "7", "abc", "合成早报")
			if (err == nil) != auto {
				t.Fatal(auto, err)
			}
		}
		stats, _ := a.DryRunStats()
		if m.calls.Load() != 1 || (stats.Sent == 1) != auto {
			t.Fatal(m.calls.Load(), stats)
		}
		usage, err := a.Stores.Usage.SummarizeUsage(ctx, obs.UsageQuery{})
		shadowCheck(t, err)
		if usage.ByPurpose["plugin_push"].Calls != 1 {
			t.Fatal(usage)
		}
		if !auto {
			waiting, err := a.Stores.Actions.(action.Lister).ListActions(ctx, action.StatusWaitingApproval, 10)
			shadowCheck(t, err)
			if len(waiting) != 1 {
				t.Fatal(len(waiting))
			}
			_, err = a.Dispatcher.Reject(ctx, waiting[0].ID, "拒绝本条")
			shadowCheck(t, err)
			shadowCheck(t, a.publishPlugin(ctx, "weather", "qq:group:123", "7", "abc", "合成早报"))
			if a.publishPlugin(ctx, "weather", "qq:group:123", "7", "def", "合成预警") == nil || m.calls.Load() != 2 {
				t.Fatal("拒绝项不应重调，后续业务键应独立待批")
			}
		}
		shadowCheck(t, a.Close(ctx))
	}
}

func TestPassiveLinkBridge(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	root := filepath.Join(dir, "link_parser")
	shadowCheck(t, os.Mkdir(root, 0700))
	raw, err := os.ReadFile("../../plugins/link_parser/manifest.toml")
	shadowCheck(t, err)
	dst, err := os.OpenRoot(root)
	shadowCheck(t, err)
	shadowCheck(t, dst.WriteFile("manifest.toml", raw, 0600))
	shadowCheck(t, dst.Close())
	shadowCheck(t, os.WriteFile(filepath.Join(root, "link_parser.cjs"), []byte(`process.stdin.resume();process.stdin.on('end',()=>console.log(JSON.stringify({text:'合成摘要'})))`), 0600))
	m := new(pluginFixture)
	a, err := NewDemo(ctx, DemoOptions{AutoApproveDM: true, Reasoner: m, LLMEnabled: true, Plugins: config.Plugins{Enabled: true, Dir: dir}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	e := event.Event{ID: "link-a", DedupeKey: "link-a", Source: "onebot", Channel: event.ChannelQQ, ThreadID: "qq:group:123", ActorID: "7", Kind: event.KindMessage, Scope: event.ScopeRoom, Text: "看看 https://example.org/sample", OccurredAt: time.Now().Add(-time.Second)}
	_, _, err = a.preparePluginEvent(ctx, &e)
	shadowCheck(t, err)
	if e.AddresseeID == "" {
		t.Fatal("未提升被动链接")
	}
	aud := event.Audience{ThreadID: e.ThreadID, ActorID: e.ActorID, Channel: e.Channel}
	_, fact, silent := a.pluginTurn(ctx, e, aud)
	if !strings.Contains(fact, "合成摘要") || silent {
		t.Fatal(fact, silent)
	}
	script, err := os.ReadFile("../../plugins/link_parser/link_parser.cjs")
	shadowCheck(t, err)
	fixtureRoot, err := os.OpenRoot(root)
	shadowCheck(t, err)
	shadowCheck(t, fixtureRoot.WriteFile("link_parser.cjs", script, 0600))
	shadowCheck(t, fixtureRoot.Close())
	shadowCheck(t, os.WriteFile(filepath.Join(root, "public.cjs"), []byte(`exports.publicClient=()=>async u=>{
 if(u.pathname==='/failure')throw Object.assign(Error('private'),{stage:'dns'})
 return '<title>合成长文</title>'+'正文'.repeat(400)
 }`), 0600))
	e.Text = "https://example.org/failure"
	for range 2 {
		if d, f, silent := a.pluginTurn(ctx, e, aud); !strings.Contains(d, "地址") || silent || f != "" {
			t.Error(d, f, silent)
		}
	}
	e.Text = "/parse https://example.org/sample#again"
	if direct, fact, silent := a.pluginTurn(ctx, e, aud); !silent || direct != "" || fact != "" {
		t.Fatal(direct, fact, silent)
	}
	if a.plugins.lastLink.Load().Stage != "dns" {
		t.Fatal("错误阶段丢失")
	}
	e.Text = "https://example.org/long"
	_, fact, _ = a.pluginTurn(ctx, e, aud)
	usage, err := a.Stores.Usage.SummarizeUsage(ctx, obs.UsageQuery{})
	shadowCheck(t, err)
	if !strings.Contains(fact, "合成长文") || usage.ByPurpose["plugin_proxy"].Calls != 1 {
		t.Fatal("长文代理", fact)
	}
	gen := a.plugins.host.Generation()
	shadowCheck(t, os.WriteFile(filepath.Join(root, "manifest.toml"), []byte("invalid"), 0600))
	if a.plugins.host.Control("link_parser", "reload") == nil || a.plugins.host.Generation() != gen {
		t.Fatal("重载失败应保留旧代")
	}
	e.Text = "/parse https://example.org/sample#again"
	e.Channel = event.ChannelLive
	aud.Channel = e.Channel
	if direct, fact, silent := a.pluginTurn(ctx, e, aud); silent || direct != "" || fact != "" || m.calls.Load() != 1 {
		t.Fatal("直播间不得调解析器")
	}
}

func TestDailyPluginBridge(t *testing.T) {
	ctx := t.Context()
	m := new(pluginFixture)
	const thread = "qq:group:123"
	now := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	a, err := NewDemo(ctx, DemoOptions{Now: func() time.Time { return now }, AutoApproveDM: true, LLMEnabled: true, Reasoner: m, Plugins: config.Plugins{Enabled: true, Dir: t.TempDir(), Items: map[string]config.PluginOptions{"daily_group_summary": {Config: map[string]any{"groups": []string{thread}}}}}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	var e event.Event
	for i := range 12 {
		id := "chat-" + string(rune('a'+i))
		res, err := a.Stores.Events.Append(ctx, event.Event{ID: id, DedupeKey: id, Source: "onebot", Channel: event.ChannelQQ, ThreadID: thread, Scope: event.ScopeRoom, Kind: event.KindMessage, ActorID: "7", Text: "今天聊了合成话题" + id, OccurredAt: now.Add(-time.Hour), ReceivedAt: now.Add(-time.Hour)})
		shadowCheck(t, err)
		e = res.Event
	}
	e.Text = "/digest"
	_, fact, _ := a.pluginTurn(ctx, e, event.Audience{Channel: e.Channel, ThreadID: thread, ActorID: e.ActorID})
	if !strings.Contains(fact, "合成回复") {
		t.Fatal(fact)
	}
	shadowCheck(t, a.runSubscription(ctx, "daily_group_summary"))
	if m.calls.Load() != 1 {
		t.Fatal("启动前禁止主动调用")
	}
	a.plugins.setRunContext(ctx)
	for range 2 {
		shadowCheck(t, a.runSubscription(ctx, "daily_group_summary"))
	}
	stats, _ := a.DryRunStats()
	if stats.Sent != 1 || m.calls.Load() != 3 {
		t.Fatal(stats, m.calls.Load())
	}
}
