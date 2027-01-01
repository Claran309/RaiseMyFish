package pluginhost

import (
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"errors"
	"fmt"
	"github.com/pelletier/go-toml/v2"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type loader func() (p.Plugin, error)

func (r *Registry) discover(only string) (map[string]loader, error) {
	out := map[string]loader{}
	for id, b := range r.builtin {
		if only == "" || id == only {
			out[id] = func() (p.Plugin, error) { return b, nil }
		}
	}
	if s := r.opts.Skills; s != nil {
		if err := s.Reload(); err != nil {
			return nil, err
		}
		for _, info := range s.List() {
			id := info.Name
			if info.HasScript || only != "" && id != only {
				continue
			}
			if out[id] != nil {
				return nil, fmt.Errorf("技能 ID 冲突 %s", id)
			}
			out[id] = func() (p.Plugin, error) {
				skill, ok := s.Get(id)
				if !ok || skill.Entry != "" {
					return nil, errors.New("技能不可用")
				}
				m := base(id, skill.Description, "owner")
				m.Commands = []p.CommandSpec{{Name: "/" + id}}
				return builtin{m, func(string) (string, error) { return skill.Body, nil }}, nil
			}
		}
	}
	dir := r.opts.Config.Dir
	if dir == "" {
		dir = "plugins"
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, d := range entries {
		id := d.Name()
		if only != "" && id != only || !d.IsDir() || !p.ValidID(id) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, id, "manifest.toml")); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		if out[id] != nil {
			return nil, fmt.Errorf("插件 ID 冲突 %s", id)
		}
		out[id] = func() (p.Plugin, error) {
			root, err := confined(dir, id)
			if err != nil {
				return nil, err
			}
			path, err := confined(root, "manifest.toml")
			if err != nil {
				return nil, err
			}
			f, err := os.Open(path)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			var m p.Manifest
			if err = toml.NewDecoder(f).DisallowUnknownFields().Decode(&m); err != nil {
				return nil, err
			}
			if m.EventOnly {
				return nil, errors.New("事件插件仅支持内置注册")
			}
			script, err := confined(root, m.Entry)
			if err != nil {
				return nil, err
			}
			if info, err := os.Stat(script); err != nil || !info.Mode().IsRegular() {
				return nil, errors.New("入口须为普通文件")
			}
			return &SubprocessRuntime{m: m, root: root, script: script, kv: r.opts.KV, llm: r.opts.LLM}, nil
		}
	}
	if only != "" && out[only] == nil {
		return nil, errors.New("插件不存在")
	}
	return out, nil
}
func timeout(m p.Manifest) time.Duration {
	if m.TimeoutSeconds > 0 {
		return time.Duration(m.TimeoutSeconds) * time.Second
	}
	return 10 * time.Second
}
func (r *Registry) prepare(id string, b p.Plugin) (*entry, error) {
	m := cloneManifest(b.Manifest())
	o := r.opts.Config.Items[id]
	m.Parameters = []byte(ArgsSchema)
	if id != m.ID || !m.Permission.Valid() {
		return nil, errors.New("标识或权限无效")
	}
	if o.Permission != nil {
		for _, capability := range o.Permission.Capabilities {
			if !slices.Contains(m.Permission.Capabilities, capability) {
				return nil, errors.New("越权能力")
			}
		}
		m.Permission = cloneManifest(p.Manifest{Permission: *o.Permission}).Permission
	}
	if o.RequireAtInGroup != nil {
		m.Permission.RequireAtInGroup = *o.RequireAtInGroup
	}
	if id == "link_parser" {
		m.Permission.AllowedChannels = slices.DeleteFunc(m.Permission.AllowedChannels, func(ch string) bool { return ch == "live" })
		if !m.Permission.Valid() {
			return nil, errors.New("解析插件禁止直播渠道")
		}
	}
	if o.OutputStyle != "" {
		m.OutputMode = o.OutputStyle
	}
	if m.OutputMode != p.Direct && m.OutputMode != p.PersonaWrap || m.Category != p.ModelAssist && m.Category != p.UserService || m.TimeoutSeconds < 0 || m.TimeoutSeconds > 60 || !m.Heavy && m.TimeoutSeconds > 10 || math.IsNaN(m.Threshold) || m.Threshold < 0 || m.Threshold > 1 {
		return nil, errors.New("清单无效")
	}
	if m.EventOnly && (len(m.Commands) > 0 || len(m.Schedules) > 0) {
		return nil, errors.New("事件插件不可挂载命令或定时器")
	}
	for _, c := range m.Commands {
		for _, name := range names(c) {
			if name == "" || strings.Join(strings.Fields(name), " ") != name {
				return nil, errors.New("命令无效")
			}
		}
	}
	for _, pattern := range m.Prototypes.Regex {
		if _, err := regexp.Compile(pattern); err != nil {
			return nil, err
		}
	}
	cfg, err := settings(m.Config, o.Config)
	if err != nil {
		return nil, err
	}
	if sub, ok := b.(*SubprocessRuntime); ok {
		copySub := *sub
		copySub.m = m
		b = &copySub
	}
	e := &entry{m: m, run: b, config: cfg}
	for _, spec := range m.Schedules {
		if (id == "weather" || id == "bili_sub") && (r.opts.OnSchedule == nil || !slices.Contains(m.Permission.Capabilities, "cron")) {
			continue
		}
		if !slices.Contains(m.Permission.Capabilities, "cron") || r.opts.OnSchedule == nil {
			return nil, errors.New("未授权定时任务或未装配回调")
		}
		j, err := parseJob(spec)
		if err != nil {
			return nil, err
		}
		e.jobs = append(e.jobs, j)
	}
	for _, s := range m.Prototypes.Positive {
		e.items = append(e.items, p.Prototype{Kind: "pos", Phrase: s})
	}
	for _, s := range m.Prototypes.Negative {
		e.items = append(e.items, p.Prototype{Kind: "neg", Phrase: s})
	}
	return e, p.ValidatePrototypes(id, e.items)
}
func (r *Registry) populate(ctx context.Context, e *entry) {
	if err := r.syncItems(ctx, e); err != nil && r.opts.OnError != nil {
		r.opts.OnError(fmt.Errorf("插件 %s 原型降级: %w", e.m.ID, err))
	}
}
func (r *Registry) syncItems(parent context.Context, e *entry) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	store, id := r.opts.Prototypes, e.m.ID
	cached := map[string][]float32{}
	if previous := r.active[id]; previous != nil {
		for _, v := range previous.items {
			if len(v.Embedding) == 1024 {
				cached[v.Kind+v.Phrase] = v.Embedding
			}
		}
	}
	if store != nil {
		old, err := store.List(ctx, id)
		if err != nil {
			return err
		}
		for _, v := range old {
			if len(v.Embedding) == 1024 {
				cached[v.Kind+v.Phrase] = v.Embedding
			}
		}
		if slices.EqualFunc(old, e.items, func(a, b p.Prototype) bool {
			return a.Kind == b.Kind && a.Phrase == b.Phrase && len(a.Embedding) == 1024
		}) {
			e.items = old
			return nil
		}
	}
	var missing []string
	var indices []int
	for i, v := range e.items {
		e.items[i].Embedding = cached[v.Kind+v.Phrase]
		if e.items[i].Embedding == nil {
			missing = append(missing, v.Phrase)
			indices = append(indices, i)
		}
	}
	if len(missing) > 0 && r.opts.Embed != nil {
		vectors, err := r.opts.Embed(ctx, missing)
		if err != nil {
			return err
		}
		if len(vectors) != len(indices) {
			return errors.New("嵌入数量不匹配")
		}
		candidate := slices.Clone(e.items)
		for i, j := range indices {
			if len(vectors[i]) != 1024 {
				return errors.New("嵌入维度不匹配")
			}
			candidate[j].Embedding = slices.Clone(vectors[i])
		}
		if err := p.ValidatePrototypes(id, candidate); err != nil {
			return err
		}
		e.items = candidate
	}
	if store != nil {
		return store.Replace(ctx, id, e.items)
	}
	return nil
}
