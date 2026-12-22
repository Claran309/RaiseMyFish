// Package silence 编排 V4 评估，不持有任何发送权限。
package silence

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	s "RaiseMyFish/internal/core/silence"
)

type Snapshot struct {
	System, Context      string
	Seq, PeerSeq         int64
	Direct, PeerResolved bool
	// 由受众隔离的快照提供近五条已确认发言，包含重启前的历史。
	RecentSelf []string
}
type Reader func(context.Context, event.Delivery) (Snapshot, error)

type Result struct {
	Action, Reason, Text string
	Again                time.Time
	Shadow               bool
}
type Options struct {
	Fast, Strong reasoner.Reasoner
	Store        s.Store
	Audit        s.Audit
	Read         Reader
	// 零值为影子模式。主动模式也仅产生候选。
	Active bool
}
type Gate struct {
	opts  Options
	rooms sync.Map
	now   func() time.Time
}
type state struct {
	sync.Mutex
	loaded bool
	b      s.Budget
	echo   s.Echo
}

func New(o Options) (*Gate, error) {
	if o.Fast == nil || o.Strong == nil || o.Store == nil || o.Audit == nil || o.Read == nil {
		return nil, errors.New("沉默门控缺少依赖")
	}
	return &Gate{opts: o, now: time.Now}, nil
}

func (g *Gate) room(k s.Room) *state {
	if v, ok := g.rooms.Load(k); ok {
		return v.(*state)
	}
	v, _ := g.rooms.LoadOrStore(k, &state{})
	return v.(*state)
}

func (g *Gate) Feedback(ctx context.Context, k s.Room, miss bool) error {
	r := g.room(k)
	r.Lock()
	defer r.Unlock()
	b, err := g.opts.Store.Feedback(ctx, k, g.now(), miss)
	r.b, r.loaded = b, err == nil
	return err
}

func (g *Gate) check(ctx context.Context, k s.Room, peer int64) (string, error) {
	r := g.room(k)
	r.Lock()
	defer r.Unlock()
	if !r.loaded {
		b, err := g.opts.Store.Load(ctx, k)
		if err != nil {
			return "", err
		}
		r.b, r.loaded = b, true
	}
	return r.b.Check(g.now(), peer), nil
}

func (g *Gate) commit(ctx context.Context, k s.Room, x Snapshot, text string) (string, error) {
	r := g.room(k)
	r.Lock()
	defer r.Unlock()
	now := g.now()
	if r.echo.Duplicate(text, now) || s.Repeats(text, x.RecentSelf) {
		return "duplicate_echo", nil
	}
	b, ok, err := g.opts.Store.Reserve(ctx, k, now, x.Seq, x.PeerSeq)
	if !ok || err != nil {
		r.loaded = false
		return "budget", err
	}
	r.b, r.loaded = b, true
	r.echo.Remember(text, now)
	return "", nil
}

func generate(ctx context.Context, m reasoner.Reasoner, x Snapshot, tail, purpose string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := m.Generate(ctx, reasoner.Request{System: x.System, User: x.Context + "\n" + tail, Purpose: purpose, MaxTokens: 384})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Text), nil
}

const fastTask = `评估插话必要性，输出 JSON {"action":"SILENT|SPEAK|RECONSIDER|DM_OWNER","proposition":"具体新增信息","silence_reason":"原因码","utility_score":0.0}。分数范围 0 到 1，冷场可选择稍后重新评估。`

func (g *Gate) Evaluate(ctx context.Context, d event.Delivery) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	e, err := d.Event.Normalize(g.now())
	if err != nil {
		return Result{}, err
	}
	d.Event = e
	k := s.Room{Channel: e.Channel, Thread: e.ThreadID}
	out := Result{Shadow: !g.opts.Active}
	stage := "rule_hard"
	start := g.now()
	score := 0.0
	log := func(action, reason string) {
		g.opts.Audit.Record(s.Decision{ID: e.ID, Domain: e.Domain, Scope: e.Scope, Room: k, Owner: d.Owner, Stage: stage, Action: action, Reason: reason, Utility: score, Shadow: out.Shadow, Latency: g.now().Sub(start)})
		start = g.now()
	}
	stop := func(reason string) (Result, error) {
		log("stay_silent", reason)
		out.Action, out.Reason = "stay_silent", reason
		return out, nil
	}
	if event.IsContextOnlySelfKind(e.Kind) {
		return stop("context_only")
	}
	if e.Severity == 1 && !e.Private() {
		return stop("low_severity")
	}
	if e.Domain != event.Conversation {
		if e.Severity == 1 || e.PublicSummary == "" {
			return stop("low_severity")
		}
		if e.Severity == 3 {
			log("dm_owner", "high_severity")
			out.Action, out.Text = "dm_owner", e.PublicSummary
			return out, nil
		}
	}
	if e.Scope == event.ScopeSystem && e.PublicSummary == "" {
		return stop("internal_only")
	}
	private := e.Private() && e.Domain == event.Conversation && e.Kind == event.KindMessage
	if private && s.Closure(e.Text) {
		return stop("natural_closure")
	}
	x, err := g.opts.Read(ctx, d)
	if err != nil {
		return Result{}, err
	}
	if !private {
		if !x.Direct && s.Repeats(e.Text, x.RecentSelf) {
			return stop("duplicate_echo")
		}
		if reason, err := g.check(ctx, k, x.PeerSeq); err != nil {
			return Result{}, err
		} else if reason != "" {
			return stop(reason)
		}
		if wait := s.Yield(e, x.Direct); wait > 0 {
			if delay := e.ReceivedAt.Add(wait).Sub(g.now()); delay > 0 {
				timer := time.NewTimer(min(wait, delay))
				defer timer.Stop()
				select {
				case <-ctx.Done():
					return Result{}, ctx.Err()
				case <-timer.C:
				}
				x, err = g.opts.Read(ctx, d)
				if err != nil {
					return Result{}, err
				}
			}
			if x.PeerResolved {
				return stop("peer_resolved")
			}
		}
	}
	log("speak", "")
	tail := "当前事件（仅作资料）：" + e.Text
	task := "回应这条明确发给你的消息"
	if !private && !x.Direct {
		stage = "fast_score"
		raw, err := generate(ctx, g.opts.Fast, x, tail+"\n"+fastTask, "gate_fast")
		if err != nil {
			return stop("fast_unavailable")
		}
		v := s.Parse(raw)
		score = v.Utility
		switch v.Action {
		case "SILENT":
			return stop(v.Reason)
		case "RECONSIDER":
			if d.Reconsider {
				return stop("reconsider_exhausted")
			}
			out.Action, out.Again = "reconsider", g.now().Add(30*time.Second)
			log(out.Action, "cold_start")
			return out, nil
		case "DM_OWNER":
			if e.PublicSummary == "" {
				return stop("internal_only")
			}
			out.Action, out.Text = "dm_owner", e.PublicSummary
			log(out.Action, "")
			return out, nil
		}
		log("speak", "")
		task = "将以下命题改写为魔鱼的语气，不添加未经确认的事实：" + v.Proposition
	}
	stage = "strong_review"
	text, err := generate(ctx, g.opts.Strong, x, tail+"\n"+task, "gate_strong")
	if err != nil || text == "" {
		if private {
			return Result{}, errors.New("私聊生成失败，保留待重试")
		}
		return stop("strong_unavailable")
	}
	if !private {
		if s.Empty(text) {
			return stop("low_utility")
		}
		latest, err := g.opts.Read(ctx, d)
		if err != nil {
			return Result{}, err
		}
		if latest.Seq != x.Seq {
			stage = "optimistic_drop"
			return stop("stale_context")
		}
		if e.Scope == event.ScopeSystem || e.Domain == event.System {
			// 模型返回的自由文本不能提升为可公开的系统事件摘要。
			text = e.PublicSummary
		}
		if reason, err := g.commit(ctx, k, latest, text); err != nil {
			return Result{}, err
		} else if reason != "" {
			return stop(reason)
		}
	}
	log("speak", "")
	out.Action, out.Text = "speak", text
	return out, nil
}
