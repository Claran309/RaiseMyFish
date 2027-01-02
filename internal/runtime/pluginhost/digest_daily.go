package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	p "RaiseMyFish/internal/core/plugin"
)

type dailyDigest struct {
	digest
	kv      p.KVStore
	publish func(context.Context, string, string, string) error
	groups  []string
	zone    *time.Location
	cron    job
	busy    chan struct{}
}

// AddDigestPlugins 追加内置摘要，发布回调必须以 key 经账本去重并确认成功。
func AddDigestPlugins(o *Options, events digestReader, publish func(context.Context, string, string, string) error) error {
	m := base("thread_digest", "总结当前群最近消息或自己离线后错过的内容，args 留空或填条数", "anyone")
	m.Permission = p.PermissionSpec{AllowedChannels: []string{"qq"}, AllowedScopes: []string{"group"}, MinRole: "anyone", Capabilities: []string{"llm_proxy"}}
	m.Heavy = true
	m.TimeoutSeconds = 20
	m.Commands = []p.CommandSpec{{Name: "/digest", Usage: "[N]"}}
	m.Prototypes = p.PrototypeSpec{Positive: []string{"刚才群里都在聊啥", "我离线这几小时错过了啥", "总结最近群消息"}, Negative: []string{"群里好热闹", "错过了末班车"}, Hints: []string{"群里都在聊", "群里在吵", "总结群", "离线", "错过了啥"}}
	dm := base(dailyID, "定时整理群聊日报", "anyone")
	dm.Permission = m.Permission
	dm.Permission.Capabilities = []string{"llm_proxy", "kv", "cron"}
	dm.Category = p.UserService
	dm.Heavy = true
	dm.TimeoutSeconds = 60
	dm.Config = []p.ConfigFieldSpec{{Name: "groups", Type: "list", Default: []string{}}, {Name: "timezone", Type: "string", Default: "Asia/Shanghai"}, {Name: "cron", Type: "string", Default: "0 23 * * *"}}
	for _, manifest := range []p.Manifest{m, dm} {
		if perm := o.Config.Items[manifest.ID].Permission; perm != nil {
			for _, capability := range manifest.Permission.Capabilities {
				if !slices.Contains(perm.Capabilities, capability) {
					return fmt.Errorf("%s 缺少必要能力 %s", manifest.ID, capability)
				}
			}
		}
	}
	cfg, err := settings(dm.Config, o.Config.Items[dailyID].Config)
	if err != nil {
		return err
	}
	zone, ok := cfg["timezone"].(string)
	if !ok || zone == "" || zone == "Local" {
		return errors.New("日报时区无效")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return fmt.Errorf("日报时区: %w", err)
	}
	spec, _ := cfg["cron"].(string)
	j, err := parseJob(p.ScheduleSpec{Cron: spec})
	if err != nil || j.every != 0 {
		return errors.New("日报需要五字段 cron")
	}
	groups, _ := cfg["groups"].([]string)
	if items, ok := cfg["groups"].([]any); ok {
		for _, v := range items {
			group, _ := v.(string)
			groups = append(groups, group)
		}
	}
	for _, g := range groups {
		if !groupThread(g) {
			return errors.New("日报群白名单无效")
		}
	}
	if o.AllowScheduledThread != nil {
		groups = slices.DeleteFunc(slices.Clone(groups), func(group string) bool { return !o.AllowScheduledThread(group) })
	}
	if len(groups) > 0 {
		dm.Schedules = []p.ScheduleSpec{{Cron: "* * * * *"}}
	}
	o.Builtins = append(o.Builtins, &digest{m, events, o.LLM}, &dailyDigest{digest: digest{dm, events, o.LLM}, kv: o.KV, publish: publish, groups: slices.Clone(groups), zone: loc, cron: j, busy: make(chan struct{}, 1)})
	return nil
}

// RunDailySummary 仅由宿主调度器调用，保留注册表启停、权限与超时检查。
func RunDailySummary(ctx context.Context, h Host, now time.Time) error {
	_, err := h.Invoke(context.WithValue(ctx, digestTickKey{}, now), dailyID, p.Request{Access: p.Access{Channel: "qq", Scope: "group", Role: "anyone"}})
	return err
}
func (d *dailyDigest) Invoke(ctx context.Context, q p.Request) (p.Result, error) {
	tick, ok := ctx.Value(digestTickKey{}).(time.Time)
	if !ok || tick.IsZero() || !d.m.Permission.Allows(q.Access) {
		return p.Result{}, errors.New("仅允许宿主定时调用")
	}
	now := tick.In(d.zone)
	if len(d.groups) == 0 || !d.cron.matches(now) {
		return p.Result{}, nil
	}
	if d.events == nil || d.kv == nil || d.publish == nil {
		return p.Result{}, errors.New("日报依赖不可用")
	}
	select {
	case d.busy <- struct{}{}:
		defer func() { <-d.busy }()
	case <-ctx.Done():
		return p.Result{}, ctx.Err()
	}
	var result error
	for _, thread := range d.groups {
		if ctx.Err() != nil {
			return p.Result{}, ctx.Err()
		}
		result = errors.Join(result, d.send(ctx, thread, now))
	}
	return p.Result{}, result
}
func (d *dailyDigest) send(ctx context.Context, thread string, now time.Time) error {
	key := dailyID + ":" + thread + ":" + now.Format(time.DateOnly)
	if _, found, err := d.kv.Get(ctx, dailyID, key); err != nil {
		return fmt.Errorf("读取日报水位: %w", err)
	} else if found {
		return nil
	}
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, d.zone)
	q := history(thread, "")
	q.Since = &start
	q.Until = &now
	// 超长自然日按序等距抽样，保留全天覆盖和有界内存。
	lines := make([]string, 0, 201)
	count, step := 0, 1
	for {
		rows, err := d.events.List(ctx, q)
		if err != nil {
			return fmt.Errorf("读取日报: %w", err)
		}
		for _, v := range rows {
			if !chat(v, thread) || v.ReceivedAt.Before(start) || v.ReceivedAt.After(now) || strings.TrimSpace(v.Text) == "" {
				continue
			}
			if count%step == 0 {
				lines = append(lines, v.Text)
				if len(lines) > 200 {
					for i := 0; i < len(lines); i += 2 {
						lines[i/2] = lines[i]
					}
					lines = lines[:101]
					step *= 2
				}
			}
			count++
		}
		if len(rows) < q.Limit {
			break
		}
		last := rows[len(rows)-1].Seq
		if last <= q.AfterSeq {
			return errors.New("日报分页未前进")
		}
		q.AfterSeq = last
	}
	if count < 10 {
		return nil
	}
	fact, err := d.summarize(ctx, lines, "整理今日群聊日报，概括热门话题、名场面和互动亮点，温和收尾。")
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err = d.publish(ctx, thread, key, fact); err != nil {
		return fmt.Errorf("发布日报: %w", err)
	}
	if err = d.kv.Put(ctx, dailyID, key, []byte("true"), nil); err != nil {
		return fmt.Errorf("保存日报水位: %w", err)
	}
	return nil
}
