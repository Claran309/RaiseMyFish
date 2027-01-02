package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/plugin"
	h "RaiseMyFish/internal/runtime/pluginhost"
	r "RaiseMyFish/internal/runtime/pluginrouter"
	"RaiseMyFish/internal/skills"
)

type pluginStore interface {
	p.KVStore
	p.PrototypeStore
}

type pluginBridge struct {
	host       *h.Registry
	onStop     func(func()) func() bool
	manifests  []p.Manifest
	cooldown   *PokeCooldown
	mu         sync.Mutex
	generation uint64
	router     *r.Router
	counters   sync.Map
	lastLink   atomic.Pointer[linkDiagnostic]
}

func pluginHook(enabled bool, ref *atomic.Pointer[App]) func(context.Context, event.Event, event.Audience) (string, string, bool) {
	if !enabled {
		return nil
	}
	return func(ctx context.Context, e event.Event, aud event.Audience) (string, string, bool) {
		return ref.Load().pluginTurn(ctx, e, aud)
	}
}

// PluginHost 仅供进程内授权控制面管理，不向普通聊天公开管理命令。
func (a *App) PluginHost() h.Host {
	if a.plugins == nil {
		return nil
	}
	return a.plugins.host
}
func (a *App) PluginMetrics() map[string]int64 {
	out := map[string]int64{}
	if a.plugins != nil {
		a.plugins.counters.Range(func(k, v any) bool { out[k.(string)] = v.(*atomic.Int64).Load(); return true })
	}
	return out
}
func (b *pluginBridge) count(k string) {
	c, _ := b.counters.LoadOrStore(k, new(atomic.Int64))
	c.(*atomic.Int64).Add(1)
}
func (a *App) startPlugins(ctx context.Context, sk *skills.Registry) error {
	if !a.Config.Plugins.Enabled {
		return nil
	}
	store := a.Stores.PluginStore
	if store == nil {
		store = inmem.NewPluginStore()
	}
	b := &pluginBridge{cooldown: NewPokeCooldown()}
	opts := h.Options{Config: a.Config.Plugins, KV: store, Prototypes: store, LLM: pluginModel{a}, Skills: sk, Builtins: []p.Plugin{pokePlugin{}}, OnError: func(error) { b.count("host_error") }, AllowScheduledThread: a.Config.Channels.QQ.AllowsTestThread}
	if err := h.AddDigestPlugins(&opts, a.Stores.Events, func(ctx context.Context, thread, key, fact string) error {
		return a.publishPlugin(ctx, "daily_group_summary", thread, "", key, fact)
	}); err != nil {
		return fmt.Errorf("装配群摘要: %w", err)
	}
	if a.Embedder != nil {
		opts.Embed = a.Embedder.Embed
	}
	ready := make(chan struct{})
	opts.OnSchedule = func(ctx context.Context, id, args string) {
		select {
		case <-ctx.Done():
			return
		case <-ready:
		}
		switch id {
		case "daily_group_summary", "weather", "bili_sub":
			if err := a.runSubscription(ctx, id); err != nil {
				b.count("schedule_error")
			} else {
				b.count("schedule_succeeded")
			}
			return
		}
		cfg := a.Config.Plugins.Items[id]
		if cfg.ScheduleChannel == "" || cfg.ScheduleScope == "" {
			b.count("schedule_unbound")
			return
		}
		// 调度器没有用户或主人身份，不代发聊天消息。
		access := p.Access{Channel: cfg.ScheduleChannel, Scope: cfg.ScheduleScope, Role: "anyone"}
		if _, err := b.host.Invoke(ctx, id, p.Request{Access: access, Args: args}); err != nil {
			b.count("schedule_error")
			return
		}
		b.count("schedule_succeeded")
	}
	host, err := h.NewRegistryContext(ctx, opts)
	if err != nil {
		return fmt.Errorf("装配插件宿主: %w", err)
	}
	b.host = host
	a.plugins = b
	if a.Web != nil {
		a.Web.MountPlugins(b.status, host.Control)
	}
	close(ready)
	a.closers = append(a.closers, func() error { host.Close(); return nil })
	return nil
}

type pokePlugin struct{}

func (pokePlugin) Manifest() p.Manifest {
	return p.Manifest{ID: "poke", EventOnly: true, Description: "戳一戳", Category: p.UserService, OutputMode: p.PersonaWrap, Permission: p.PermissionSpec{AllowedChannels: []string{"qq"}, AllowedScopes: []string{"private", "group"}, MinRole: "anyone"}}
}
func (pokePlugin) Invoke(_ context.Context, q p.Request) (p.Result, error) {
	where := "群聊"
	if q.Access.Scope == "private" {
		where = "私聊"
	}
	return p.Result{Text: "当前用户在" + where + "里戳了戳你。"}, nil
}

func (a *App) pluginAccess(e event.Event) p.Access {
	x := p.Access{Channel: string(e.Channel), Scope: "group", Role: "anyone"}
	if e.Private() {
		x.Scope = "private"
	}
	if cc.IsOwnerActor(e.ActorID, a.Config.OwnerIDsFor(e.Channel)) {
		x.Role = "owner"
	}
	if e.Channel == event.ChannelQQ {
		var meta struct {
			At bool `json:"at_self"`
		}
		x.At = e.Source == "onebot" && json.Unmarshal(e.Payload, &meta) == nil && meta.At
	} else {
		x.At = e.AddresseeID != "" && e.AddresseeID == a.channelSelfID(e.Channel)
	}
	return x
}
func commandText(e event.Event) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(e.Text), "【@我】"))
}

func (a *App) pluginHelp(e event.Event) []string {
	access := a.pluginAccess(e)
	if help := a.plugins.host.Help(access); help != "" {
		return []string{help}
	}
	return nil
}

// 只将已获授权的显式命令或被动链接提升为直呼。身份仍以适配器元数据为准。
func (a *App) preparePluginEvent(ctx context.Context, e *event.Event) (bool, event.AppendResult, error) {
	if event.IsQQPoke(*e) {
		if a.plugins != nil && e.AddresseeID == a.channelSelfID(e.Channel) {
			for _, m := range a.plugins.host.List() {
				if m.ID == "poke" && m.Permission.Allows(a.pluginAccess(*e)) {
					if _, ok := a.plugins.cooldown.Handle(*e, a.Now()); ok {
						return false, event.AppendResult{}, nil
					}
					break
				}
			}
		}
		// 禁用或冷却只记短期事实，重放时也不能再次产生点名。
		e.Kind = event.KindPresence
		e.AddresseeID = ""
		e.Salience = 0
		e.Tags = []string{"qq_notice", "qq_poke"}
		res, err := a.Stores.Events.Append(ctx, *e)
		return true, res, err
	}
	if a.plugins != nil && e.Kind == event.KindMessage && e.ActorID != "" && e.Channel == event.ChannelQQ && !e.Private() && e.AddresseeID == "" {
		access, text := a.pluginAccess(*e), commandText(*e)
		_, ok := a.plugins.host.Match(access, text)
		if !ok && !strings.HasPrefix(text, "/") {
			_, ok = a.plugins.host.PassiveLink(access, text)
		}
		if ok {
			e.AddresseeID = a.channelSelfID(e.Channel)
			e.Salience = 1
			e.Tags = append(e.Tags, "direct")
		}
	}
	return false, event.AppendResult{}, nil
}

func (b *pluginBridge) engine() (*r.Router, []p.Manifest, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.router != nil && b.generation == b.host.Generation() {
		return b.router, b.manifests, nil
	}
	s := b.host.Snapshot()
	var ds []r.Descriptor
	for _, m := range s.Manifests {
		if m.EventOnly || m.ID == "daily_group_summary" {
			continue
		}
		d := r.Descriptor{Name: m.ID, Mode: string(m.OutputMode), Description: m.Description, Schema: m.Parameters, Threshold: m.Threshold, Examples: m.Prototypes.Positive, Hints: m.Prototypes.Hints, Patterns: m.Prototypes.Regex}
		for _, row := range s.Prototypes[m.ID] {
			switch row.Kind {
			case "pos":
				d.Positive = append(d.Positive, row.Embedding)
			case "neg":
				d.Negative = append(d.Negative, row.Embedding)
			}
		}
		ds = append(ds, d)
	}
	engine, err := r.New(ds)
	if err == nil {
		b.router, b.generation, b.manifests = engine, s.Generation, s.Manifests
	}
	return engine, s.Manifests, err
}

func (a *App) pluginTurn(ctx context.Context, e event.Event, aud event.Audience) (string, string, bool) {
	if a == nil || a.plugins == nil || e.Kind != event.KindMessage || e.ActorID == "" || e.ActorID != aud.ActorID || e.ThreadID != aud.ThreadID || e.Channel != aud.Channel || e.Private() != aud.Private || a.isSelfActor(e.Channel, e.ActorID) || e.Channel == event.ChannelQQ && !a.Config.Channels.QQ.AllowsTestThread(e.ThreadID) {
		return "", "", false
	}
	b := a.plugins
	access := a.pluginAccess(e)
	ctx = h.WithConversation(ctx, e.ThreadID, e.ActorID)
	ctx = h.WithDigestEvent(ctx, e)
	if event.IsQQPoke(e) {
		b.count("plugin_invoked")
		v, err := b.host.InvokeEvent(ctx, "poke", p.Request{Access: access})
		if err != nil {
			return "", "", false
		}
		b.count("plugin_succeeded")
		return "", `<plugin-fact plugin="poke">` + html.EscapeString(v.Text) + "</plugin-fact>", false
	}
	text := commandText(e)
	if e.Channel == event.ChannelLive && e.AddresseeID == a.channelSelfID(e.Channel) && e.AddresseeID != "" {
		if name := strings.TrimSpace(a.Config.Identity.SelfName); name != "" {
			text = strings.TrimSpace(strings.TrimPrefix(text, "@"+name))
		}
	}
	in := r.Input{Text: text, Mentioned: access.At || e.AddresseeID != "" && e.AddresseeID == a.channelSelfID(e.Channel)}
	var command string
	if e.Channel == event.ChannelQQ && !e.Private() && !access.At {
		for _, prefix := range []string{"【@他人】", "【@全体成员】"} {
			if rest, ok := strings.CutPrefix(text, prefix); ok && strings.HasPrefix(strings.TrimSpace(rest), "/") {
				return "", "", false
			}
		}
	}
	if e.Channel == event.ChannelQQ && !e.Private() && strings.HasPrefix(text, "@") {
		if words := strings.Fields(text); len(words) > 1 && strings.HasPrefix(words[1], "/") {
			candidate := strings.Join(words[1:], " ")
			if _, ok := b.host.Match(access, candidate); ok || b.host.CommandHint(access, candidate) != "" {
				return "请用群聊的 @ 功能选中我，再发送命令。", "", false
			}
		}
	}
	if strings.HasPrefix(text, "/") {
		match, ok := b.host.Match(access, text)
		if !ok {
			if e.Channel == event.ChannelQQ && !e.Private() {
				return b.host.CommandHint(access, text), "", false
			}
			return "", "", false
		}
		if match.ID == "calc" && match.Args == "" {
			return "请在 /calc 后输入完整算式。", "", false
		}
		command = match.Command
		raw, _ := json.Marshal(map[string]string{"args": match.Args})
		in.Command = &r.Call{Name: match.ID, Arguments: raw}
	} else if target, ok := b.host.PassiveLink(access, text); ok && e.Channel != event.ChannelLive {
		raw, _ := json.Marshal(map[string]string{"args": target})
		in.Command = &r.Call{Name: "link_parser", Arguments: raw}
	}
	engine, manifests, err := b.engine()
	if err != nil {
		b.count("host_error")
		return "", "", false
	}
	ports := r.Ports{Count: b.count, Allowed: func(id string) bool {
		if id == "link_parser" && e.Channel == event.ChannelLive {
			return false
		}
		for _, m := range manifests {
			if id == m.ID && !m.EventOnly {
				return m.Permission.Allows(access)
			}
		}
		return false
	}, Validate: func(c r.Call) string {
		var obj struct {
			Args *string `json:"args"`
		}
		if json.Unmarshal(c.Arguments, &obj) != nil || obj.Args == nil || len(*obj.Args) > 4096 {
			return "args 必须为不超过 4096 字节的字符串"
		}
		if c.Name == "calc" && strings.TrimSpace(*obj.Args) == "" {
			return "args 需要完整算式"
		}
		return ""
	}, Invoke: func(ctx context.Context, c r.Call) (string, error) {
		var obj struct {
			Args string `json:"args"`
		}
		if err := json.Unmarshal(c.Arguments, &obj); err != nil {
			return "", err
		}
		started := time.Now()
		fallback := false
		if c.Name == "link_parser" {
			ctx = h.WithLinkFallback(ctx, func() { fallback = true })
		}
		v, err := b.host.Invoke(ctx, c.Name, p.Request{Access: access, Command: command, Args: obj.Args})
		if c.Name == "link_parser" && !errors.Is(err, h.ErrLinkCooldown) {
			stage := linkStage(err)
			if fallback && err == nil {
				stage = "callback"
			}
			b.lastLink.Store(&linkDiagnostic{Seq: e.Seq, Stage: stage, ElapsedMS: time.Since(started).Milliseconds()})
		}
		if err != nil {
			return "", err
		}
		for _, m := range manifests {
			if m.ID == c.Name && m.OutputMode == v.OutputMode {
				return v.Text, nil
			}
		}
		return "", errors.New("插件已重载")
	}}
	if a.LLMEnabled {
		ports.Sidecar = pluginModel{a}
		if in.Command == nil && e.Seq > 1 && a.Stores.Events != nil && (!aud.Private || aud.PrivateVerified) {
			historyCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			events, err := a.Stores.Events.List(historyCtx, event.Query{HistoryAudience: &aud, AfterSeq: max(0, e.Seq-129), ThroughSeq: e.Seq - 1, Limit: 128})
			cancel()
			if err == nil {
				for _, v := range events[max(0, len(events)-3):] {
					in.Recent = append(in.Recent, v.Text)
					if cmd, ok := b.host.Match(access, commandText(v)); ok && (cmd.ID == "calc" || cmd.ID == "dice") {
						in.Slots = cmd.ID + " " + cmd.Args
					}
				}
			}
		}
		if a.Embedder != nil {
			ports.Embed = func(ctx context.Context, s string) ([]float32, error) {
				vecs, err := a.Embedder.Embed(ctx, []string{s})
				if err != nil || len(vecs) != 1 {
					return nil, err
				}
				return vecs[0], nil
			}
		}
	}
	out, err := engine.Route(ctx, in, ports)
	if errors.Is(err, h.ErrLinkCooldown) {
		b.count("link_cooldown")
		return "", "", true
	}
	if err != nil {
		b.count("route_error")
		if in.Command != nil {
			if in.Command.Name == "link_parser" {
				return linkHint(linkStage(err)), "", false
			}
			return "这次插件未能完成，请稍后再试。", "", false
		}
		return "", "", false
	}
	return out.Direct, out.Fact, false
}

type linkDiagnostic struct {
	Seq       int64  `json:"seq"`
	Stage     string `json:"stage"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

func (b *pluginBridge) status() any {
	s := b.host.Snapshot()
	ids := make([]string, 0, len(s.Manifests))
	for _, m := range s.Manifests {
		ids = append(ids, m.ID)
	}
	return map[string]any{"active": ids, "generation": s.Generation, "link": b.lastLink.Load()}
}
func linkStage(err error) string {
	if err == nil {
		return "success"
	}
	var stage h.LinkFailure
	if errors.As(err, &stage) {
		return string(stage)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return "runtime"
}
func linkHint(stage string) string {
	switch stage {
	case "args":
		return "请提供公开网页链接或 BV 号。"
	case "policy":
		return "该链接不符合公开地址访问规则。"
	case "dns":
		return "暂时无法解析网站地址。"
	case "timeout":
		return "读取链接超时了。"
	case "media", "size":
		return "页面格式或大小超出支持范围。"
	case "parse":
		return "没有提取到可用的页面信息。"
	default:
		return "这次没能完成链接解析，请稍后再试。"
	}
}
