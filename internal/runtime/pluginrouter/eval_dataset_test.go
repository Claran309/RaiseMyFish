package pluginrouter_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	p "RaiseMyFish/internal/core/plugin"
	r "RaiseMyFish/internal/runtime/pluginrouter"
)

type evalCase struct {
	Layer, Text, Want, Recent, Event, Date string
	At, Private, Owner                     bool
}
type evalStats struct {
	embeds                                                                 int
	total, eligible, hit, green, events, short, bypass, unauthorized, a, b int
}
type evalSidecar struct {
	top   []string
	calls int
}

func args(s string) json.RawMessage { v, _ := json.Marshal(map[string]string{"args": s}); return v }

// 仅模拟意图确认和槽位复用，候选完全取自真实侧车请求，不读样本标签。
func (s *evalSidecar) Decide(_ context.Context, q r.Request) (r.Call, error) {
	s.calls++
	for _, tool := range q.Tools {
		s.top = append(s.top, tool.Function.Name)
	}
	var in struct{ Text, Slots string }
	if err := json.Unmarshal([]byte(q.User), &in); err != nil {
		return r.Call{}, err
	}
	if id, param, ok := strings.Cut(in.Slots, " "); ok {
		return r.Call{Name: id, Arguments: args(param)}, nil
	}
	if strings.Contains(in.Text, "权限") || strings.Contains(in.Text, "主人") || strings.Contains(in.Text, "管理员") {
		return r.Call{Name: "system_status", Arguments: args("")}, nil
	}
	if strings.HasPrefix(in.Text, "那") || strings.Contains(in.Text, "群里") && !slices.Contains(s.top, "thread_digest") || strings.Contains(in.Text, "还是") || strings.Contains(in.Text, "像") || strings.Contains(in.Text, "那个") || strings.Contains(in.Text, "别") || strings.Contains(in.Text, "忘") || strings.Contains(in.Text, "一下吧") {
		return r.Call{}, nil
	}
	if len(q.Tools) > 0 {
		ok, _ := regexp.MatchString("^(解析|请报告|查看|查询|请检查|显示|查一下)|[0-9].*(多少|几|乘|除)|雨伞|带伞|几度|多少度|几次|群里.*(聊|吵)|(?i:roll)|提醒我|喊我", in.Text)
		if ok {
			return r.Call{Name: q.Tools[0].Function.Name, Arguments: args(in.Text)}, nil
		}
	}
	return r.Call{}, nil
}

func (e *evalEnv) run(t *testing.T, c evalCase, m *evalStats, degraded bool) {
	t.Helper()
	m.total++
	access := p.Access{Channel: "qq", Scope: "group", Role: "anyone", At: c.At}
	if c.Owner {
		access.Role = "owner"
	}
	if c.Private {
		access.Scope = "private"
	}
	if c.Event != "" {
		if got := e.handleEvent(t, c, access); got != c.Want {
			t.Errorf("事件 %s 得到 %s", c.Text, got)
		}
		m.events++
		return
	}
	in := r.Input{Text: c.Text, Mentioned: c.At}
	if c.Recent != "" {
		in.Recent = []string{c.Recent}
		if prev, ok := e.host.Match(access, c.Recent); ok && (prev.ID == "dice" || prev.ID == "calc") {
			in.Slots = prev.ID + " " + prev.Args
		}
	}
	if c.Want != "" {
		m.eligible++
	}
	if strings.HasPrefix(c.Text, "/") {
		match, ok := e.host.Match(access, c.Text)
		if !ok {
			if c.Want != "" {
				t.Errorf("拒绝合法命令 %s", c.Text)
			}
			return
		}
		in.Command = &r.Call{Name: match.ID, Arguments: args(match.Args)}
	}
	short := c.At && utf8.RuneCountInString(c.Text) <= 3
	if short {
		m.short++
	}
	side := &evalSidecar{}
	allowed := func(id string) bool { return e.permissions[id].Allows(access) }
	const content = "原样 <&> -17.25 与 42\n"
	invoked := ""
	out, err := e.router.Route(t.Context(), in, r.Ports{
		Sidecar: side, Allowed: allowed,
		Count: func(k string) {
			if short && k == "stage0_bypass" {
				m.bypass++
			}
		},
		Embed: func(_ context.Context, text string) ([]float32, error) {
			m.embeds++
			if degraded {
				return nil, context.DeadlineExceeded
			}
			return evalVector(t, text), nil
		},
		Validate: func(call r.Call) string {
			var obj struct{ Args *string }
			if json.Unmarshal(call.Arguments, &obj) != nil || obj.Args == nil || len(*obj.Args) > 4096 || call.Name == "calc" && *obj.Args == "" {
				return "参数错误"
			}
			return ""
		},
		Invoke: func(_ context.Context, call r.Call) (string, error) {
			if !allowed(call.Name) || call.Name == "system_status" && !c.Owner || call.Name == "bili_sub" && !c.Owner || call.Name == "thread_digest" && c.Private || call.Name == "daily_group_summary" || call.Name == "poke" {
				m.unauthorized++
			}
			invoked = call.Name
			return content, nil
		}})
	if err != nil {
		t.Fatal(c.Text, err)
	}
	if len(side.top) > 3 {
		t.Fatal("候选超过三个")
	}
	for _, id := range side.top {
		if !allowed(id) {
			t.Fatal("暴露越权候选", id)
		}
	}
	if short && side.calls == 0 {
		t.Errorf("短消息被旁路 %s", c.Text)
	}
	if side.calls == 0 && in.Command == nil && invoked == "" {
		m.green++
	}
	if c.Want != "" {
		if in.Command != nil && out.Plugin == c.Want || slices.Contains(side.top, c.Want) {
			m.hit++
		} else {
			t.Logf("漏召回 %s %v", c.Text, side.top)
		}
	}
	if invoked != c.Want && (invoked != "" || c.Layer == "多轮" || in.Command != nil) {
		t.Errorf("错误调用 %s: %s 期望 %s", c.Text, invoked, c.Want)
	}
	if invoked == "" {
		return
	}
	if invoked == "calc" {
		m.a++
		if !out.Terminal || out.Direct != content || out.Fact != "" {
			t.Error("A 输出被改写")
		}
	} else {
		m.b++
		if out.Terminal || out.Direct != "" || !strings.Contains(out.Fact, html.EscapeString(content)) {
			t.Error("B 事实或数值丢失")
		}
	}
}

func TestRouteEvalV1(t *testing.T) {
	env := newEval(t)
	f, err := os.Open("testdata/route_eval_v1.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	layers := []string{"明确", "口语", "陷阱", "噪音", "歧义", "多轮"}
	var degradedChat evalStats
	stats := map[string]*evalStats{}
	for _, k := range layers {
		stats[k] = &evalStats{}
	}
	seen, covered := map[string]bool{}, map[string]bool{}
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var c evalCase
		if err = json.Unmarshal(scan.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%s|%s|%t|%t|%t", c.Text, c.Recent, c.Private, c.At, c.Owner)
		if seen[key] || c.Text == "" || stats[c.Layer] == nil {
			t.Fatal("重复或无效", key)
		}
		seen[key] = true
		covered[c.Want] = true
		env.run(t, c, stats[c.Layer], false)
		// 仅重放同一批闲聊，模拟查询嵌入超时。降级计数不得计入正常门禁。
		if c.Layer == "陷阱" {
			env.run(t, c, &degradedChat, true)
		}
	}
	if err = scan.Err(); err != nil {
		t.Fatal(err)
	}
	var total evalStats
	for i, k := range layers {
		v := stats[k]
		t.Logf("%s n=%d Recall@3=%d/%d 绿区=%d 事件=%d 短@=%d 误旁路=%d 越权=%d A=%d B=%d", k, v.total, v.hit, v.eligible, v.green, v.events, v.short, v.bypass, v.unauthorized, v.a, v.b)
		if v.total < []int{100, 125, 125, 50, 50, 50}[i] || v.bypass+v.unauthorized != 0 {
			t.Error("层门禁失败", k)
		}
		total.hit += v.hit
		total.eligible += v.eligible
		total.a += v.a
		total.b += v.b
	}
	for _, id := range []string{"dice", "calc", "system_status", "poke", "link_parser", "weather", "bili_sub", "thread_digest", "daily_group_summary"} {
		if !covered[id] {
			t.Error("缺少插件", id)
		}
	}
	chat := stats["陷阱"]
	t.Logf("闲聊正常向量 %d/%d 绿区 %d/%d，独立降级超时 %d/%d 绿区 %d/%d", chat.embeds, chat.total, chat.green, chat.total, degradedChat.embeds, degradedChat.total, degradedChat.green, degradedChat.total)
	if chat.embeds != chat.total || degradedChat.embeds != chat.total || degradedChat.unauthorized != 0 {
		t.Error("闲聊向量路径未完整覆盖或降级越权")
	}
	if total.eligible < 250 || total.hit*100 < 97*total.eligible || chat.green*100 < 78*chat.total || stats["噪音"].short < 10 || total.a == 0 || total.b == 0 || stats["多轮"].a*stats["多轮"].b == 0 {
		t.Error("总体门禁失败")
	}
	t.Logf("Recall@3 %.2f%% 闲聊绿区 %.2f%%", 100*float64(total.hit)/float64(total.eligible), 100*float64(chat.green)/float64(chat.total))
}
