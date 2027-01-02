package pluginhost

import (
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type job struct {
	args           string
	every          time.Duration
	fields         [5]map[int]bool
	bothRestricted bool
}

func parseJob(s p.ScheduleSpec) (job, error) {
	j := job{args: s.Args}
	bad := errors.New("定时表达式无效")
	if strings.HasPrefix(s.Cron, "@every ") {
		d, err := time.ParseDuration(strings.TrimPrefix(s.Cron, "@every "))
		if err != nil || d < time.Second {
			return j, bad
		}
		j.every = d
		return j, nil
	}
	fields := strings.Fields(s.Cron)
	if len(fields) != 5 {
		return j, bad
	}
	j.bothRestricted = fields[2] != "*" && fields[4] != "*"
	for i, field := range fields {
		min, max := [5]int{0, 0, 1, 1, 0}[i], [5]int{59, 23, 31, 12, 6}[i]
		j.fields[i] = map[int]bool{}
		for _, part := range strings.Split(field, ",") {
			span, stepText, ok := strings.Cut(part, "/")
			step := 1
			var err error
			if ok {
				step, err = strconv.Atoi(stepText)
				if err != nil || step < 1 || step > max+1 {
					return j, bad
				}
			}
			lo, hi := min, max
			if span != "*" {
				a, b, rng := strings.Cut(span, "-")
				lo, err = strconv.Atoi(a)
				if err != nil {
					return j, bad
				}
				hi = lo
				if rng {
					hi, err = strconv.Atoi(b)
					if err != nil {
						return j, bad
					}
				} else if ok {
					hi = max
				}
			}
			if lo < min || hi > max || lo > hi {
				return j, bad
			}
			for n := lo; n <= hi; n += step {
				j.fields[i][n] = true
			}
		}
	}
	return j, nil
}
func (j job) matches(t time.Time) bool {
	f := j.fields
	day, week := f[2][t.Day()], f[4][int(t.Weekday())]
	return f[0][t.Minute()] && f[1][t.Hour()] && f[3][int(t.Month())] && (day && week || j.bothRestricted && (day || week))
}
func (j job) start(ctx context.Context, id string, fn func(context.Context, string, string)) {
	for ctx.Err() == nil {
		d := j.every
		if d == 0 {
			d = time.Until(time.Now().Truncate(time.Minute).Add(time.Minute))
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case t := <-timer.C:
			if ctx.Err() == nil && (j.every > 0 || j.matches(t)) {
				call, cancel := context.WithTimeout(ctx, time.Minute)
				fn(call, id, j.args)
				cancel()
			}
		}
	}
}

// 单机单写。只有宿主读写整份索引，外部脚本只取得城市或公开目标。
type subscription struct {
	Channel, Scope, ThreadID, ActorID, Target, Nonce string
	Live                                             bool
	Session, Dynamic, Morning, Warning               string
}
type observation struct {
	Live                   *bool
	Session, LiveFact      string
	Dynamics               []struct{ ID, Fact string }
	Day, Forecast, Warning string
	Hour                   int
}

func (r *Registry) readSubs(ctx context.Context, id string) ([]subscription, error) {
	raw, found, err := r.opts.KV.Get(ctx, id, "subscriptions.v1")
	if err != nil || !found {
		return nil, err
	}
	var rows []subscription
	if err = json.Unmarshal(raw, &rows); err != nil {
		return nil, errors.New("订阅索引损坏")
	}
	return rows, nil
}
func (r *Registry) saveSubs(ctx context.Context, id string, rows []subscription) error {
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return r.opts.KV.Put(ctx, id, "subscriptions.v1", raw, nil)
}

func biliTarget(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	match := regexp.MustCompile("^(?:(uid|room)[:： ]*)?([1-9][0-9]{0,19})$").FindStringSubmatch(s)
	if match == nil {
		return ""
	}
	if match[1] == "room" {
		return "room:" + match[2]
	}
	return "uid:" + match[2]
}
func (r *Registry) subscriptionCommand(ctx context.Context, e *entry, q p.Request, c conversation) (p.Result, error) {
	id := e.m.ID
	words := strings.Fields(q.Args)
	op, target := "", ""
	if len(words) > 0 {
		op = strings.ToLower(words[0])
		target = strings.Join(words[1:], " ")
	}
	if id == "weather" && op != "list" && op != "sub" && op != "unsub" {
		if !hasCaps(e, "http_allowlist") {
			return p.Result{}, errors.New("天气查询未授权")
		}
		if c.ActorID != "" && c.ThreadID != "" && q.Access.Channel == "qq" && hasCaps(e, "kv") && r.opts.KV != nil {
			rows, err := r.readSubs(ctx, id)
			if err != nil {
				return p.Result{}, err
			}
			for _, s := range rows {
				if s.Channel == q.Access.Channel && s.Scope == q.Access.Scope && s.ThreadID == c.ThreadID {
					q.Config["default_city"] = s.Target
					break
				}
			}
		}
		return e.run.Invoke(ctx, q)
	}
	if id == "bili_sub" && q.Args == "查看B站订阅" {
		op = "list"
	}
	if op != "list" && op != "sub" && op != "unsub" {
		return p.Result{Text: "用法 /bili sub 或 unsub 后接 UID 或 room:房间号，/bili list 查看订阅"}, nil
	}
	if c.ActorID == "" || c.ThreadID == "" || q.Access.Channel != "qq" || !hasCaps(e, "kv") || r.opts.KV == nil || id == "bili_sub" && op != "list" && q.Access.Role != "owner" {
		return p.Result{}, errors.New("未授权订阅操作")
	}
	if op != "list" {
		if id == "bili_sub" {
			target = biliTarget(target)
			if target == "" {
				return p.Result{Text: "请提供 UID 或 room:房间号"}, nil
			}
		} else if (target == "" && op == "sub") || utf8.RuneCountInString(target) > 64 {
			return p.Result{Text: "请提供城市名"}, nil
		}
	}
	lock := r.stateLocks[id]
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return p.Result{}, ctx.Err()
	}
	rows, err := r.readSubs(ctx, id)
	if err != nil {
		return p.Result{}, err
	}
	var names []string
	keep := make([]subscription, 0, len(rows))
	for _, s := range rows {
		if s.Channel == q.Access.Channel && s.Scope == q.Access.Scope && s.ThreadID == c.ThreadID {
			names = append(names, s.Target)
			if op == "unsub" && (target == "" || target == s.Target) {
				continue
			}
		}
		keep = append(keep, s)
	}
	switch op {
	case "list":
		if len(names) == 0 {
			return p.Result{Text: "当前会话暂无订阅"}, nil
		}
		return p.Result{Text: "当前会话订阅：" + strings.Join(names, "、")}, nil
	case "unsub":
		if len(keep) == len(rows) {
			return p.Result{Text: "没有匹配的订阅"}, nil
		}
		return p.Result{Text: "已取消订阅"}, r.saveSubs(ctx, id, keep)
	}
	if slices.Contains(names, target) {
		return p.Result{Text: "已订阅 " + target}, nil
	}
	if !hasCaps(e, "cron", "http_allowlist") || r.opts.OnSchedule == nil {
		return p.Result{}, errors.New("订阅定时任务未启用")
	}
	s := subscription{Channel: q.Access.Channel, Scope: q.Access.Scope, ThreadID: c.ThreadID, ActorID: c.ActorID, Target: target, Nonce: rand.Text()}
	v, err := observe(ctx, e, target)
	if err != nil {
		return p.Result{}, err
	}
	if v.Live != nil {
		s.Live = *v.Live
		s.Session = v.Session
	}
	for _, d := range v.Dynamics {
		s.Dynamic = d.ID
	}
	return p.Result{Text: "已订阅 " + target}, r.saveSubs(ctx, id, append(rows, s))
}

func observe(ctx context.Context, e *entry, target string) (observation, error) {
	var v observation
	call, cancel := context.WithTimeout(ctx, timeout(e.m))
	defer cancel()
	result, err := e.run.Invoke(call, p.Request{Command: "poll", Args: target, Config: cloneConfig(e.config)})
	if err != nil {
		return v, err
	}
	bad := errors.New("订阅快照无效")
	if json.Unmarshal([]byte(result.Text), &v) != nil {
		return v, bad
	}
	if e.m.ID == "weather" {
		if _, err := time.Parse("2006-01-02", v.Day); err != nil || v.Hour < 0 || v.Hour > 23 || v.Forecast == "" {
			return v, bad
		}
	} else {
		if v.Live == nil || *v.Live && (v.Session == "" || v.LiveFact == "") {
			return v, bad
		}
		for _, d := range v.Dynamics {
			if biliTarget(d.ID) != "uid:"+d.ID || d.Fact == "" {
				return v, bad
			}
		}
		slices.SortFunc(v.Dynamics, func(a, b struct{ ID, Fact string }) int { return compareID(a.ID, b.ID) })
	}
	return v, nil
}
func compareID(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

// PollSubscriptions 轮询前后复核热停状态，查询期间允许退订，发布前按随机订阅标识复查。
func (r *Registry) PollSubscriptions(parent context.Context, id string, publish func(context.Context, Push) error) error {
	r.mu.RLock()
	e := r.active[id]
	r.mu.RUnlock()
	lock := r.stateLocks[id]
	if lock == nil || e == nil || r.opts.KV == nil || publish == nil || !hasCaps(e, "kv", "cron", "http_allowlist") {
		return errors.New("未授权轮询")
	}
	ctx, cancel := context.WithTimeout(parent, time.Minute)
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel) //nolint:contextcheck // 同时监听插件生命周期。
	defer stop()
	select {
	case lock <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	rows, err := r.readSubs(ctx, id)
	<-lock
	if err != nil {
		return err
	}
	var failures []error
	for _, s := range rows {
		if err := errors.Join(ctx.Err(), e.ctx.Err()); err != nil {
			return err
		}
		if allowed := r.opts.AllowScheduledThread; allowed != nil && !allowed(s.ThreadID) {
			continue
		}
		if s.Channel != "qq" || s.ThreadID == "" || s.ActorID == "" || s.Nonce == "" || !slices.Contains(e.m.Permission.AllowedChannels, s.Channel) || !slices.Contains(e.m.Permission.AllowedScopes, s.Scope) {
			continue
		}
		v, err := observe(ctx, e, s.Target)
		if err == nil {
			select {
			case lock <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
			err = r.advance(ctx, e, s.Nonce, v, publish)
			<-lock
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
func (r *Registry) advance(ctx context.Context, e *entry, nonce string, v observation, publish func(context.Context, Push) error) error {
	id := e.m.ID
	rows, err := r.readSubs(ctx, id)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rows, func(s subscription) bool { return s.Nonce == nonce })
	if i < 0 {
		return nil
	}
	s := &rows[i]
	save := func() error { return r.saveSubs(ctx, id, rows) }
	emit := func(kind, key, fact string) error {
		if err := errors.Join(ctx.Err(), e.ctx.Err()); err != nil {
			return err
		}
		if err := publish(ctx, Push{s.Channel, s.ThreadID, s.ActorID, subscriptionHash(id, nonce, kind, key), fact}); err != nil {
			return err
		}
		return save()
	}
	if id == "weather" {
		if v.Day > s.Morning && v.Hour == intSetting(e.config["morning_hour"]) {
			s.Morning = v.Day
			if err := emit("morning", v.Day, v.Forecast); err != nil {
				return err
			}
		}
		if v.Warning != "" && s.Warning != subscriptionHash(v.Day, v.Warning) {
			s.Warning = subscriptionHash(v.Day, v.Warning)
			return emit("warning", s.Warning, v.Warning)
		}
		return nil
	}
	if !*v.Live && s.Live {
		s.Live = false
		if err := save(); err != nil {
			return err
		}
	}
	// 停机或轮询间隔可能跨过下播，场次变化本身也代表一次新开播。
	if *v.Live && (!s.Live || s.Session != v.Session) {
		s.Live = true
		if s.Session != v.Session {
			s.Session = v.Session
			if err := emit("live", v.Session, v.LiveFact); err != nil {
				return err
			}
		} else if err := save(); err != nil {
			return err
		}
	}
	for _, d := range v.Dynamics {
		if compareID(d.ID, s.Dynamic) > 0 {
			s.Dynamic = d.ID
			if err := emit("dynamic", d.ID, d.Fact); err != nil {
				return err
			}
		}
	}
	return nil
}

func intSetting(v any) int {
	if n, ok := v.(int64); ok {
		return int(n)
	}
	n, _ := v.(int)
	return n
}
