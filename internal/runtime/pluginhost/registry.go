package pluginhost

import (
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type entry struct {
	m      p.Manifest
	run    p.Runtime
	config map[string]any
	items  []p.Prototype
	ctx    context.Context
	cancel context.CancelFunc
	jobs   []job
}
type Registry struct {
	stateLocks map[string]chan struct{}
	links      sync.Map
	opts       Options
	update     sync.Mutex
	mu         sync.RWMutex
	active     map[string]*entry
	known      map[string]bool
	override   map[string]bool
	builtin    map[string]p.Plugin
	generation uint64
	closed     bool
}

var _ Host = (*Registry)(nil)

func NewRegistry(o Options) (*Registry, error) {
	return NewRegistryContext(context.Background(), o)
}

// NewRegistryContext 让首次原型同步遵循应用启动期限。发布后由热停和 Close 管理运行期。
func NewRegistryContext(ctx context.Context, o Options) (*Registry, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	r := &Registry{opts: o, active: map[string]*entry{}, known: map[string]bool{}, override: map[string]bool{}, builtin: map[string]p.Plugin{}}
	r.stateLocks = map[string]chan struct{}{"weather": make(chan struct{}, 1), "bili_sub": make(chan struct{}, 1)}
	for _, b := range append([]p.Plugin{NewCalc(), NewSystemStatus()}, o.Builtins...) {
		id := b.Manifest().ID
		if !p.ValidID(id) || r.builtin[id] != nil {
			return nil, errors.New("内置插件 ID 无效或重复")
		}
		r.builtin[id] = b
	}
	if err := r.reloadAll(ctx); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}
func (r *Registry) Register(b p.Plugin) error {
	r.update.Lock()
	defer r.update.Unlock()
	id := b.Manifest().ID
	if r.closed || !p.ValidID(id) || r.builtin[id] != nil || r.known[id] {
		return errors.New("无法注册插件")
	}
	r.builtin[id] = b
	if r.opts.Config.Enabled {
		if err := r.refresh(context.Background(), id); err != nil {
			delete(r.builtin, id)
			return err
		}
	}
	return nil
}
func (r *Registry) Enable(id string) error  { return r.toggle(id, true) }
func (r *Registry) Disable(id string) error { return r.toggle(id, false) }
func (r *Registry) toggle(id string, on bool) error {
	r.update.Lock()
	defer r.update.Unlock()
	if r.closed || !r.opts.Config.Enabled || !r.known[id] {
		return errors.New("插件不可用")
	}
	if !on {
		r.override[id] = false
		r.remove(id)
		return nil
	}
	prev, ok := r.override[id]
	r.override[id] = true
	if err := r.refresh(context.Background(), id); err != nil {
		if ok {
			r.override[id] = prev
		} else {
			delete(r.override, id)
		}
		return err
	}
	return nil
}

// Control 只允许操作已发现插件，避免通过控制面新增入口。
func (r *Registry) Control(id, op string) error {
	switch op {
	case "enable":
		return r.Enable(id)
	case "disable":
		return r.Disable(id)
	case "reload":
		r.update.Lock()
		defer r.update.Unlock()
		if !r.closed && r.opts.Config.Enabled && r.known[id] {
			return r.refresh(context.Background(), id)
		}
	}
	return errors.New("插件控制不可用")
}
func (r *Registry) Reload(id string) error {
	r.update.Lock()
	defer r.update.Unlock()
	if r.closed || !r.opts.Config.Enabled || !p.ValidID(id) {
		return errors.New("插件不可用")
	}
	return r.refresh(context.Background(), id)
}
func (r *Registry) ReloadAll() error {
	return r.reloadAll(context.Background())
}
func (r *Registry) reloadAll(ctx context.Context) error {
	r.update.Lock()
	defer r.update.Unlock()
	if r.closed {
		return errors.New("宿主已关闭")
	}
	if !r.opts.Config.Enabled {
		return nil
	}
	return r.refresh(ctx, "")
}

// 写操作串行构造候选项，整批校验后一次发布，读者只能看到完整代。
func (r *Registry) refresh(ctx context.Context, only string) error {
	sources, err := r.discover(only)
	if err != nil {
		return err
	}
	next := map[string]*entry{}
	if only != "" {
		next = maps.Clone(r.active)
		delete(next, only)
	}
	for _, id := range slices.Sorted(maps.Keys(sources)) {
		on := true
		if ptr := r.opts.Config.Items[id].Enabled; ptr != nil {
			on = *ptr
		}
		if v, ok := r.override[id]; ok {
			on = v
		}
		if !on {
			continue
		}
		b, err := sources[id]()
		if err != nil {
			return fmt.Errorf("加载 %s: %w", id, err)
		}
		e, err := r.prepare(id, b)
		if err != nil {
			return fmt.Errorf("校验 %s: %w", id, err)
		}
		next[id] = e
	}
	seen := map[string]bool{}
	for _, e := range next {
		for _, c := range e.m.Commands {
			for _, name := range names(c) {
				if seen[name] {
					return fmt.Errorf("命令重复 %q", name)
				}
				seen[name] = true
			}
		}
	}
	for id := range sources {
		if e := next[id]; e != nil {
			r.populate(ctx, e)
			if err := ctx.Err(); err != nil {
				return err
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if only == "" {
		r.known = map[string]bool{}
	}
	for id := range sources {
		r.known[id] = true
	}
	for id, e := range r.active {
		if next[id] != e {
			e.cancel()
		}
	}
	r.active = next
	r.generation++
	for id := range sources {
		if e := next[id]; e != nil {
			runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			e.ctx, e.cancel = runCtx, cancel
			for _, j := range e.jobs {
				go j.start(runCtx, id, r.opts.OnSchedule)
			}
		}
	}
	return nil
}
func (r *Registry) remove(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.active[id]; e != nil {
		e.cancel()
		delete(r.active, id)
		r.generation++
	}
}
func (r *Registry) Close() {
	r.update.Lock()
	defer r.update.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	for _, e := range r.active {
		e.cancel()
	}
	clear(r.active)
	r.generation++
}
func (r *Registry) Snapshot() Snapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s := Snapshot{Generation: r.generation, Prototypes: map[string][]p.Prototype{}}
	for _, id := range slices.Sorted(maps.Keys(r.active)) {
		e := r.active[id]
		s.Manifests = append(s.Manifests, cloneManifest(e.m))
		rows := slices.Clone(e.items)
		for i := range rows {
			rows[i].Embedding = slices.Clone(rows[i].Embedding)
		}
		s.Prototypes[id] = rows
	}
	return s
}
func (r *Registry) Generation() uint64 { r.mu.RLock(); defer r.mu.RUnlock(); return r.generation }
func (r *Registry) List() []p.Manifest { return r.Snapshot().Manifests }
func (r *Registry) Help(a p.Access) string {
	var lines []string
	for _, m := range r.List() {
		if m.Permission.Allows(a) {
			for _, c := range m.Commands {
				lines = append(lines, strings.TrimSpace(strings.Join(names(c), " | ")+" "+c.Usage+" "+m.Description))
			}
		}
	}
	return strings.Join(lines, "\n")
}
func names(c p.CommandSpec) []string { return append([]string{c.Name}, c.Aliases...) }
func (r *Registry) Match(a p.Access, text string) (Match, bool) {
	match, ok, _ := r.command(a, text)
	return match, ok
}

// CommandHint 只提示调用方式，不暴露受限插件的清单或参数。
func (r *Registry) CommandHint(a p.Access, text string) string {
	_, _, hint := r.command(a, text)
	return hint
}
func (r *Registry) command(a p.Access, text string) (Match, bool, string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	words := strings.Fields(text)
	var best Match
	longest := 0
	for id, e := range r.active {
		for _, c := range e.m.Commands {
			for _, name := range names(c) {
				n := len(strings.Fields(name))
				if n > longest && n <= len(words) && strings.Join(words[:n], " ") == name {
					best = Match{id, c.Name, strings.Join(words[n:], " ")}
					longest = n
				}
			}
		}
	}
	if longest == 0 {
		return Match{}, false, ""
	}
	perm := r.active[best.ID].m.Permission
	if !perm.Allows(a) {
		if !a.At {
			a.At = true
			if perm.Allows(a) {
				return Match{}, false, "请用群聊的 @ 功能选中我，再发送命令。"
			}
		}
		return Match{}, false, "当前会话或身份无权执行该命令。"
	}
	return best, true, ""
}
func (r *Registry) Invoke(ctx context.Context, id string, q p.Request) (p.Result, error) {
	return r.invoke(ctx, id, q, false)
}
func (r *Registry) InvokeEvent(ctx context.Context, id string, q p.Request) (p.Result, error) {
	return r.invoke(ctx, id, q, true)
}
func (r *Registry) invoke(ctx context.Context, id string, q p.Request, event bool) (p.Result, error) {
	if err := ctx.Err(); err != nil {
		return p.Result{}, err
	}
	r.mu.RLock()
	e := r.active[id]
	r.mu.RUnlock()
	if e == nil || e.m.EventOnly != event || !e.m.Permission.Allows(q.Access) {
		return p.Result{}, errors.New("拒绝插件调用")
	}
	if q.Command != "" && !slices.ContainsFunc(e.m.Commands, func(c p.CommandSpec) bool { return c.Name == q.Command }) {
		return p.Result{}, errors.New("未知命令")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout(e.m))
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel) //nolint:contextcheck // 执行继承调用方 ctx，另监听插件生命周期。
	defer stop()
	if err := e.ctx.Err(); err != nil {
		return p.Result{}, err
	}
	q.Config = cloneConfig(e.config)
	v, err := r.dispatch(ctx, e, q)
	if err = errors.Join(err, ctx.Err(), e.ctx.Err()); err != nil {
		return p.Result{}, err
	}
	v.OutputMode = e.m.OutputMode
	return v, nil
}
func (r *Registry) CleanupExpired(ctx context.Context) (int64, error) {
	if r.opts.KV == nil {
		return 0, nil
	}
	r.mu.RLock()
	ids := slices.Collect(maps.Keys(r.known))
	r.mu.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var total int64
	for _, id := range ids {
		n, err := r.opts.KV.CleanupExpired(ctx, id)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// PassiveLink 与显式调用共享目标提取及权限，冷却在 Invoke 内原子判定。
func (r *Registry) PassiveLink(a p.Access, text string) (string, bool) {
	r.mu.RLock()
	e := r.active["link_parser"]
	r.mu.RUnlock()
	if e == nil || e.config["passive_auto"] != true || !e.m.Permission.Allows(a) || !hasCaps(e, "http_allowlist", "kv") {
		return "", false
	}
	target := linkTarget(text)
	return target, target != ""
}

func linkTarget(text string) string {
	// 遇到括号或引号立即截断，避免把后面的会话内容带入请求。仅为 IPv6 主机保留方括号。
	re := regexp.MustCompile("(?i:https?://)(?:\\[[0-9a-fA-F:.]+\\])?[^\\s<>\"'，。！？；、：\\p{Ps}\\p{Pe}\\p{Pi}\\p{Pf}]*|\\b(?:BV[A-Za-z0-9]{10}|av[1-9][0-9]{0,19})\\b")
	target := strings.TrimRight(re.FindString(text), ".,!?;:")
	if strings.HasPrefix(target, "BV") || strings.HasPrefix(target, "av") {
		return target
	}
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	return u.String()
}
func hasCaps(e *entry, names ...string) bool {
	for _, name := range names {
		if !slices.Contains(e.m.Permission.Capabilities, name) {
			return false
		}
	}
	return true
}

func (r *Registry) dispatch(ctx context.Context, e *entry, q p.Request) (p.Result, error) {
	id := e.m.ID
	if childKV(id) {
		return e.run.Invoke(ctx, q)
	}
	c, _ := ctx.Value(conversationKey{}).(conversation)
	if id != "link_parser" {
		return r.subscriptionCommand(ctx, e, q, c)
	}
	if !hasCaps(e, "http_allowlist", "kv") || r.opts.KV == nil || c.ThreadID == "" || c.ActorID == "" || q.Access.Channel == "live" {
		return p.Result{}, errors.New("缺少可信会话或解析权限")
	}
	q.Args = linkTarget(q.Args)
	if q.Args == "" {
		return p.Result{Text: "请提供公开网页链接或 BV 号"}, nil
	}
	canonical := q.Args
	if strings.HasPrefix(canonical, "BV") || strings.HasPrefix(canonical, "av") {
		canonical = "https://www.bilibili.com/video/" + canonical
	}
	key := subscriptionHash(q.Access.Channel, q.Access.Scope, c.ThreadID, canonical)
	if _, busy := r.links.LoadOrStore(key, true); busy {
		return p.Result{}, ErrLinkCooldown
	}
	defer r.links.Delete(key)
	if _, seen, err := r.opts.KV.Get(ctx, id, key); err != nil {
		return p.Result{}, LinkFailure("kv_read")
	} else if seen {
		return p.Result{}, ErrLinkCooldown
	}
	result, err := e.run.Invoke(ctx, q)
	if err != nil {
		return p.Result{}, err
	}
	until := time.Now().Add(10 * time.Minute)
	if err := r.opts.KV.Put(ctx, id, key, []byte("true"), &until); err != nil {
		return p.Result{}, LinkFailure("kv_write")
	}
	return result, nil
}

func subscriptionHash(parts ...string) string {
	b, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
