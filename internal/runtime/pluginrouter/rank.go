package pluginrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Router 构造后只读，所有请求状态都保存在调用栈。
type Router struct {
	plugins   []*plugin
	strip, at *regexp.Regexp
}
type plugin struct {
	Descriptor
	patterns []*regexp.Regexp
	tool     Tool
	required []string
}

func New(ds []Descriptor) (*Router, error) {
	r := &Router{strip: regexp.MustCompile(`(?i)\[CQ:[^\]]*\]|(?:https?://|www\.)\S+`), at: regexp.MustCompile(`(?i)\[CQ:at[,\]]`)}
	valid := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	seen := map[string]bool{}
	for _, d := range ds {
		if !valid.MatchString(d.Name) || seen[d.Name] || d.Mode != Direct && d.Mode != PersonaWrap {
			return nil, fmt.Errorf("插件名或模式无效或重复: %q", d.Name)
		}
		seen[d.Name] = true
		if d.Threshold == 0 {
			d.Threshold = .35
		}
		d.Hints = slices.Clone(d.Hints)
		d.Commands = slices.Clone(d.Commands)
		d.Positive = normalized(d.Positive)
		d.Negative = normalized(d.Negative)
		p := &plugin{Descriptor: d}
		for _, pat := range d.Patterns {
			re, err := regexp.Compile(pat)
			if err != nil {
				return nil, fmt.Errorf("插件 %s 正则: %w", d.Name, err)
			}
			p.patterns = append(p.patterns, re)
		}
		var schema struct {
			Type       string
			Properties map[string]json.RawMessage
			Required   []string
			Additional *bool `json:"additionalProperties"`
		}
		if json.Unmarshal(d.Schema, &schema) != nil || schema.Type != "object" || schema.Properties == nil || schema.Additional == nil || *schema.Additional || len(schema.Required) != len(schema.Properties) {
			return nil, fmt.Errorf("插件 %s 需要封闭的 strict 对象 Schema", d.Name)
		}
		for _, key := range schema.Required {
			if _, ok := schema.Properties[key]; !ok {
				return nil, fmt.Errorf("插件 %s 参数声明不一致", d.Name)
			}
			delete(schema.Properties, key)
		}
		p.required = schema.Required
		desc := clip(d.Description, 80)
		if len(d.Examples) == 0 {
			d.Examples = []string{"帮我" + desc}
		}
		for _, example := range d.Examples[:min(3, len(d.Examples))] {
			desc += "\n例：" + clip(example, 32)
		}
		p.tool = Tool{"function", Function{d.Name, desc, slices.Clone(d.Schema), true}}
		r.plugins = append(r.plugins, p)
	}
	return r, nil
}

func normalized(vs [][]float32) [][]float32 {
	var out [][]float32
	for _, v := range vs {
		if u := unit(v); u != nil {
			out = append(out, u)
		}
	}
	return out
}
func unit(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return nil
	}
	norm := math.Sqrt(sum)
	u := make([]float32, len(v))
	for i, x := range v {
		u[i] = float32(float64(x) / norm)
	}
	return u
}
func similarity(q []float32, vs [][]float32) (float64, bool) {
	best, found := -1.0, false
	for _, v := range vs {
		if len(v) != len(q) {
			continue
		}
		var dot float64
		for i, x := range q {
			dot += float64(x) * float64(v[i])
		}
		best = max(best, dot)
		found = true
	}
	if !found {
		return 0, false
	}
	return best, true
}

func (p *plugin) matches(text string) bool {
	for _, re := range p.patterns {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}
func (p *plugin) hint(text string) bool {
	for _, h := range p.Hints {
		if h != "" && strings.Contains(text, h) {
			return true
		}
	}
	return false
}

type candidate struct {
	p     *plugin
	score float64
}

func (r *Router) rank(ctx context.Context, in Input, ports Ports) []*plugin {
	if in.Command != nil {
		for _, p := range r.plugins {
			if p.Name == in.Command.Name && ports.Allowed(p.Name) {
				return []*plugin{p}
			}
		}
		return nil
	}
	text := strings.TrimSpace(r.strip.ReplaceAllString(in.Text, ""))
	cmd := ""
	if fields := strings.Fields(text); len(fields) > 0 {
		cmd = fields[0]
	}
	mention := in.Mentioned || r.at.MatchString(in.Text) || strings.ContainsAny(text, "@＠")
	explicit := mention || strings.HasPrefix(cmd, "/") || strings.HasPrefix(cmd, "!")
	// 已注册命令锁定目标，禁止无权时退回其他工具。
	for _, p := range r.plugins {
		if cmd != "" && slices.Contains(p.Commands, cmd) {
			if !ports.Allowed(p.Name) {
				return nil
			}
			ports.count("stage1_matched")
			return []*plugin{p}
		}
	}
	var cs []candidate
	var entity, need bool
	for _, p := range r.plugins {
		if !ports.Allowed(p.Name) {
			continue
		}
		hit := p.matches(text)
		entity = entity || hit
		need = need || len(p.Positive) > 0
		c := candidate{p: p}
		if hit {
			c.score = 2
		}
		cs = append(cs, c)
	}
	if !explicit && !entity && utf8.RuneCountInString(text) <= 3 {
		ports.count("stage0_bypass")
		return nil
	}
	var q []float32
	if need && ports.Embed != nil {
		child, cancel := context.WithTimeout(ctx, timeout(ports.EmbedTimeout, 750*time.Millisecond))
		raw, err := ports.Embed(child, text)
		if err == nil && child.Err() == nil {
			q = unit(raw)
		}
		cancel()
	}
	lambda := ports.Lambda
	if lambda == 0 {
		lambda = .35
	}
	ranked := cs[:0]
	matched := false
	for _, c := range cs {
		if c.score == 0 {
			if pos, ok := similarity(q, c.p.Positive); ok {
				neg, _ := similarity(q, c.p.Negative)
				c.score = pos - lambda*neg
			} else if c.p.hint(text) {
				c.score = 1
			} else if !explicit {
				continue
			}
		}
		matched = matched || c.score >= c.p.Threshold
		ranked = append(ranked, c)
	}
	slices.SortStableFunc(ranked, func(a, b candidate) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		return 0
	})
	// 仅对有正向支持的两个候选判歧义。无关背景向量的零分并列不应触发侧车。
	closePair := len(ranked) > 1 && ranked[1].score > 0 && ranked[0].score-ranked[1].score < .05
	if len(ranked) == 0 || !matched && !closePair && !explicit {
		return nil
	}
	ports.count("stage1_matched")
	var top []*plugin
	for _, c := range ranked[:min(3, len(ranked))] {
		top = append(top, c.p)
	}
	return top
}
func timeout(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}
