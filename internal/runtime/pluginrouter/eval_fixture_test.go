package pluginrouter_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/plugin"
	h "RaiseMyFish/internal/runtime/pluginhost"
	r "RaiseMyFish/internal/runtime/pluginrouter"
	"github.com/pelletier/go-toml/v2"
)

// 词袋不支持区分陈述句与请求。用疑问、祈使、运算或查询短语识别请求。
var evalIntent = regexp.MustCompile("帮|请|吗|么|多少|多久|几|咋|啥|如何|没$|不|报下|呢$|嘛$|呗$|吧$|[？?]|看看|瞅|看下|查看|查|显示|报告|求|来|给|替|提醒|通知|喊|叫|盯|订|推送|关注|追踪|踢|关掉|关一下|列列|整把|试试|走起|救场|定输赢|决定|比大小|roll|开团|算|[0-9]|平分|均摊|加起来|乘|减掉|群消息|总结|补|归纳|压缩|划|复述|解析|天气|开播|系统运行|不要|不想|随机|热闹|末班车|状态不好")

// 固定离线词义特征，原型与查询共用同一编码器。非请求和未知词共用正交背景维，不人为打破并列。
func evalVector(t *testing.T, text string) []float32 {
	t.Helper()
	v := encodeText(text)
	if len(v) != 1024 || !slices.Contains(v, float32(1)) {
		t.Fatal("无效离线向量", text)
	}
	return v
}
func encodeText(text string) []float32 {
	text = strings.ToLower(text)
	v := make([]float32, 1024)
	anyHit := false
	for i, terms := range []string{
		"骰 掷 抽签 签 roll 随机 幸运数字 点数 硬币 面骰 二十面 挑个数 d20",
		"帮我算 计算 算算 口算 重算 复算 验算 乘 加十 减掉 除以 均摊 平分 折合 根号 平方 周长 合计 一共 多少钱 共几 打折 翻三倍 折后 式子 原式 这道题 +",
		"运行 状态 gc 协程 内存 进程 堆 服务 负载 资源 goroutine 系统",
		"天气 下雨 伞 雨 雾 晴 冻 度 热不热 降温 刮风 紫外线 被子 台风 下不下 太阳 风大 加衣 积雪 羽绒服",
		"群里 群聊 聊天记录 群消息 聊什么 群友 爬楼 未读 重点 错过 离线 上线 有啥瓜 几百条 前情 楼上对话 总结 冒泡 没看群 这群",
		"订阅 开播 更新 新稿 推送 up 动态 关注 直播 投稿 发视频 订上 追踪",
		"解析 链接 视频 网址 bv",
		"不要 不查 不想 什么是 是什么 规则 准吗",
		"状态不好 数学 末班车 热闹",
	} {
		for _, term := range strings.Fields(terms) {
			if strings.Contains(text, term) {
				v[i] = 1
				anyHit = true
				break
			}
		}
	}
	if !anyHit || !evalIntent.MatchString(text) {
		clear(v)
		v[len(v)-1] = 1
	}
	return v
}

type evalPlugin struct{ m p.Manifest }

func (e evalPlugin) Manifest() p.Manifest { return e.m }
func (evalPlugin) Invoke(context.Context, p.Request) (p.Result, error) {
	return p.Result{Text: "轻戳 1 次"}, nil
}

type evalModel struct{}

func (evalModel) Complete(context.Context, string, string) (string, error) {
	return "讨论了 12 个话题", nil
}

type evalEnv struct {
	host        *h.Registry
	router      *r.Router
	permissions map[string]p.PermissionSpec
	events      event.Log
	published   int
}

func newEval(t *testing.T) *evalEnv {
	t.Helper()
	e := &evalEnv{permissions: map[string]p.PermissionSpec{}, events: inmem.New().EventLog}
	o := h.Options{Config: config.Plugins{Enabled: true, Dir: t.TempDir(), Items: map[string]config.PluginOptions{
		"daily_group_summary": {Config: map[string]any{"groups": []string{"qq:group:test"}, "timezone": "UTC"}},
		"calc":                {OutputStyle: p.Direct},
	}}, KV: inmem.NewPluginStore(), LLM: evalModel{}, OnSchedule: func(context.Context, string, string) {}}
	for _, id := range []string{"dice", "weather", "link_parser", "bili_sub"} {
		path := "../../../plugins/" + id + "/manifest.toml"
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) && id != "dice" {
			path = "testdata/" + id + ".toml"
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			t.Fatal(err)
		}
		var m p.Manifest
		if err = toml.Unmarshal(raw, &m); err != nil || m.ID != id {
			t.Fatal(path, err)
		}
		t.Log("描述符", path)
		o.Builtins = append(o.Builtins, evalPlugin{m})
	}
	o.Builtins = append(o.Builtins, evalPlugin{p.Manifest{ID: "poke", EventOnly: true, Category: p.UserService, OutputMode: p.PersonaWrap, Permission: p.PermissionSpec{AllowedChannels: []string{"qq"}, AllowedScopes: []string{"group", "private"}, MinRole: "anyone"}}})
	if err := h.AddDigestPlugins(&o, e.events, func(_ context.Context, thread, key, fact string) error {
		if thread != "qq:group:test" || key == "" || !strings.Contains(fact, "12") {
			return errors.New("日报事实异常")
		}
		e.published++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	host, err := h.NewRegistryContext(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	e.host = host
	var ds []r.Descriptor
	for _, m := range host.Snapshot().Manifests {
		if m.EventOnly || m.ID == "daily_group_summary" {
			continue
		}
		e.permissions[m.ID] = m.Permission
		d := r.Descriptor{Name: m.ID, Mode: string(m.OutputMode), Description: m.Description, Schema: m.Parameters, Threshold: m.Threshold, Examples: m.Prototypes.Positive, Hints: m.Prototypes.Hints, Patterns: m.Prototypes.Regex}
		for _, s := range m.Prototypes.Positive {
			d.Positive = append(d.Positive, evalVector(t, s))
		}
		for _, s := range m.Prototypes.Negative {
			d.Negative = append(d.Negative, evalVector(t, s))
		}
		ds = append(ds, d)
	}
	e.router, err = r.New(ds)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *evalEnv) handleEvent(t *testing.T, c evalCase, a p.Access) string {
	t.Helper()
	ctx := t.Context()
	v := event.Event{Channel: event.ChannelQQ, ThreadID: "qq:group:test", Scope: event.ScopeRoom, Kind: event.KindMessage, ActorID: "peer", Text: c.Text}
	switch c.Event {
	case "poke":
		n := event.QQNotice{SelfID: "bot", TargetID: "bot", UserID: v.ActorID, NoticeType: "notify", SubType: "poke", MessageType: a.Scope, GroupID: "test"}
		if c.Private {
			v.Scope = event.ScopeUserPrivate
			v.ThreadID = "qq:bot:private:peer"
			n.GroupID = ""
		}
		v.Source = "onebot"
		v.AddresseeID = n.SelfID
		v.Tags = []string{"qq_poke"}
		v.Payload, _ = json.Marshal(n)
		if !event.IsQQPoke(v) {
			t.Fatal("戳一戳识别失败")
		}
		out, err := e.host.InvokeEvent(ctx, "poke", p.Request{Access: a})
		if err != nil || out.OutputMode != p.PersonaWrap || !strings.Contains(out.Text, "1") {
			t.Fatal("戳一戳调用失败", err)
		}
		return "poke"
	case "cron":
		day, err := time.Parse(time.DateOnly, c.Date)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 12 {
			v.ReceivedAt = day.Add(time.Duration(i) * time.Minute)
			if _, err = e.events.Append(ctx, v); err != nil {
				t.Fatal(err)
			}
		}
		before := e.published
		if err = h.RunDailySummary(ctx, e.host, day.Add(23*time.Hour)); err != nil || e.published != before+1 {
			t.Fatal("日报调度失败", err)
		}
		return "daily_group_summary"
	}
	t.Fatal("未知事件")
	return ""
}
