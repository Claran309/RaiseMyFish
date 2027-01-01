package pluginhost

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"errors"
	"strings"
	"testing"
)

type serviceFixture func(p.Request) string

func (f serviceFixture) Invoke(_ context.Context, q p.Request) (p.Result, error) {
	return p.Result{Text: f(q)}, nil
}

func TestSubscriptionState(t *testing.T) {
	store := inmem.NewPluginStore()
	perm := &p.PermissionSpec{AllowedChannels: []string{"qq"}, AllowedScopes: []string{"group"}, MinRole: "anyone", Capabilities: []string{"kv", "cron", "http_allowlist"}}
	state := `{"live":false,"dynamics":[{"id":"9","fact":"old"}]}`
	start := func() *Registry {
		r, err := NewRegistry(Options{Config: config.Plugins{Enabled: true, Dir: "../../../plugins", Items: map[string]config.PluginOptions{"bili_sub": {Permission: perm}}}, KV: store, OnSchedule: func(context.Context, string, string) {}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.Close)
		r.active["bili_sub"].run = serviceFixture(func(p.Request) string { return state })
		r.active["weather"].run = serviceFixture(func(q p.Request) string {
			if q.Command == "poll" {
				return `{"day":"2030-01-01","hour":8,"forecast":"晴","warning":"雷暴","threadID":"wrong"}`
			}
			return q.Config["default_city"].(string)
		})
		return r
	}
	r := start()
	ctx := WithConversation(t.Context(), "group", "actor")
	a := p.Access{Channel: "qq", Scope: "group", Role: "anyone", At: true}
	call := func(id, arg string) string {
		v, err := r.Invoke(ctx, id, p.Request{Access: a, Args: arg})
		if err != nil {
			t.Fatal(err)
		}
		return v.Text
	}
	for _, arg := range []string{"sub 1", "unsub room:1"} {
		if _, err := r.Invoke(ctx, "bili_sub", p.Request{Access: a, Args: arg}); err == nil {
			t.Fatal("越权")
		}
	}
	a.Role = "owner"
	call("bili_sub", "sub 1")
	call("weather", "sub 北京")
	if call("weather", "") != "北京" {
		t.Fatal("未使用订阅城市")
	}
	ctx = WithConversation(t.Context(), "other", "actor")
	if strings.Contains(call("weather", "list"), "北京") || call("weather", "") != "" {
		t.Fatal("跨会话")
	}
	ctx = WithConversation(t.Context(), "group", "actor")
	var pushes []Push
	fail := false
	poll := func(id string) {
		err := r.PollSubscriptions(ctx, id, func(_ context.Context, v Push) error {
			if v.ActorID != "actor" || v.ThreadID != "group" || v.Channel != "qq" {
				t.Fatal(v)
			}
			pushes = append(pushes, v)
			if fail {
				return errors.New("失败")
			}
			return nil
		})
		if (err != nil) != fail {
			t.Fatal(err)
		}
	}
	poll("bili_sub")
	if len(pushes) != 0 {
		t.Fatal("历史")
	}
	state = `{"live":true,"session":"new","liveFact":"开播","dynamics":[{"id":"10","fact":"新动态"},{"id":"9","fact":"old"}]}`
	fail = true
	poll("bili_sub")
	fail = false
	poll("bili_sub")
	poll("weather")
	r.Close()
	r = start()
	poll("weather")
	poll("bili_sub")
	if len(pushes) != 5 || pushes[0].Key != pushes[1].Key || pushes[2].Fact != "新动态" {
		t.Fatal(pushes)
	}
	state = `{"live":true,"session":"next","liveFact":"再次开播"}`
	r.Close()
	r = start()
	poll("bili_sub")
	poll("bili_sub")
	if len(pushes) != 6 || pushes[5].Fact != "再次开播" || pushes[5].Key == pushes[1].Key {
		t.Fatalf("跨重启换场应仅新增一次推送，实际累计 %d", len(pushes))
	}
	call("bili_sub", "unsub 1")
	call("bili_sub", "sub 1")
	poll("bili_sub")
	if len(pushes) != 6 {
		t.Fatal("订阅时不得推送当前场次")
	}
	call("weather", "unsub")
	if call("weather", "") != "" {
		t.Fatal("退订失败")
	}
}

func TestLinkBoundaries(t *testing.T) {
	for _, pair := range []string{"（）", "()", "[]", "{}", "《》", "「」", "“”", "‘’", "【】"} {
		brackets := []rune(pair)
		const want = "https://example.org/a?q=1&x=2"
		if got := linkTarget(string(brackets[0]) + want + string(brackets[1]) + "这是我的私人备注"); got != want {
			t.Errorf("%s 包裹的链接越界", pair)
		}
	}
	perm := &p.PermissionSpec{AllowedChannels: []string{"qq", "live"}, AllowedScopes: []string{"group"}, MinRole: "anyone", Capabilities: []string{"kv", "http_allowlist"}}
	opts := Options{Config: config.Plugins{Enabled: true, Dir: "../../../plugins", Items: map[string]config.PluginOptions{"link_parser": {Permission: perm}}}, KV: inmem.NewPluginStore()}
	r, err := NewRegistry(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.active["link_parser"].run = serviceFixture(func(q p.Request) string { return q.Args })
	a := p.Access{Channel: "live", Role: "owner", Scope: "group"}
	if _, ok := r.PassiveLink(a, "av123"); ok {
		t.Fatal("直播")
	}
	if _, ok := r.Match(a, "/parse av123"); ok {
		t.Fatal("直播命令")
	}
	a.Channel = "qq"
	if v, ok := r.PassiveLink(a, "看这个 BV1234567890！"); !ok || v != "BV1234567890" {
		t.Fatal(v)
	}
	invoke := func(thread string) error {
		v, err := r.Invoke(WithConversation(t.Context(), thread, "user"), "link_parser", p.Request{Access: a, Command: "/parse", Args: "av123"})
		if err == nil && v.Text != "av123" {
			t.Fatal(v)
		}
		return err
	}
	if invoke("a") != nil || !errors.Is(invoke("a"), ErrLinkCooldown) || invoke("b") != nil {
		t.Fatal("冷却")
	}
	r.Close()
	opts.Config.Items["link_parser"] = config.PluginOptions{Config: map[string]any{"passive_auto": false}}
	other, err := NewRegistry(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, ok := other.PassiveLink(a, "https://example.org"); ok {
		t.Fatal("自动解析未停")
	}
}
