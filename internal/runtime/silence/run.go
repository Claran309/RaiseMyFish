package silence

import (
	"context"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	s "RaiseMyFish/internal/core/silence"
)

type Source interface {
	event.Queue
	Listen(context.Context, chan<- struct{}) error
	NextDue(context.Context) (time.Time, error)
}

// Run 依靠队列真相，门铃丢失或监听中断时仍每五秒轮询。
// submit 只能提交幂等提案，禁止直接调用平台发送。
func (g *Gate) Run(ctx context.Context, q Source, submit func(context.Context, event.Delivery, Result) error) error {
	if g.opts.Active && submit == nil {
		return errors.New("主动模式缺少提案入口")
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			_ = q.Listen(ctx, wake)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	defer func() { cancel(); <-done }()
	// 队首已到期却未能领取时逐步退避，通知和取消仍立即唤醒。
	const initial = 250 * time.Millisecond
	backoff := initial
	for ctx.Err() == nil {
		err := g.step(ctx, q, submit)
		if err == nil {
			backoff = initial
			continue
		}
		if !errors.Is(err, event.ErrNotFound) {
			return err
		}
		check, stop := context.WithTimeout(ctx, 3*time.Second)
		next, err := q.NextDue(check)
		stop()
		if err != nil {
			return err
		}
		delay := min(5*time.Second, time.Until(next))
		if delay <= 0 {
			delay = backoff
			backoff = min(5*time.Second, backoff*2)
		} else {
			backoff = initial
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
			backoff = initial
		case <-time.After(delay):
		}
	}
	return ctx.Err()
}

func (g *Gate) step(ctx context.Context, q event.Queue, submit func(context.Context, event.Delivery, Result) error) error {
	ctx, cancel := context.WithTimeout(ctx, 105*time.Second)
	defer cancel()
	d, err := q.Claim(ctx)
	if err != nil {
		return err
	}
	if !g.batchCandidate(d) {
		return g.process(ctx, q, submit, d, "")
	}
	// 等待同群后续入站落入持久队列，保留每一条的租约与完成确认。
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(120 * time.Millisecond):
	}
	groups := map[string][]event.Delivery{d.Event.ThreadID: {d}}
	var separate []event.Delivery
	var claimErr error
	for range 7 {
		next, err := q.Claim(ctx)
		if err != nil {
			if !errors.Is(err, event.ErrNotFound) {
				claimErr = err
			}
			break
		}
		if !g.batchCandidate(next) {
			separate = append(separate, next)
			break
		}
		key := next.Event.ThreadID
		groups[key] = append(groups[key], next)
	}
	for _, single := range separate {
		claimErr = errors.Join(claimErr, g.process(ctx, q, submit, single, ""))
	}
	results := make(chan error, len(groups))
	for _, group := range groups {
		go func() { results <- g.processGroup(ctx, q, submit, group) }()
	}
	for range groups {
		claimErr = errors.Join(claimErr, <-results)
	}
	return claimErr
}

func (g *Gate) batchCandidate(d event.Delivery) bool {
	e := d.Event
	return g.opts.Direct != nil && e.Channel == event.ChannelQQ && ShadowTarget(e) && !d.Reconsider && !g.opts.Direct(e) && !s.ShortNoise(e.Text) && !scene.IsQuestion(e.Text)
}

func (g *Gate) processGroup(ctx context.Context, q event.Queue, submit func(context.Context, event.Delivery, Result) error, group []event.Delivery) error {
	var batch strings.Builder
	for _, item := range group[:len(group)-1] {
		batch.WriteString("同群前文（仅作资料）：")
		text := []rune(item.Event.Text)
		batch.WriteString(string(text[:min(200, len(text))]))
		batch.WriteByte('\n')
	}
	last := group[len(group)-1]
	if err := g.process(ctx, q, submit, last, batch.String()); err != nil {
		return err
	}
	var result error
	for _, item := range group[:len(group)-1] {
		e := item.Event
		g.opts.Audit.Record(s.Decision{ID: e.ID, Domain: e.Domain, Scope: e.Scope, Room: s.Room{Channel: e.Channel, Thread: e.ThreadID}, Owner: item.Owner, Stage: "rule_hard", Action: "stay_silent", Reason: "batched", Shadow: !g.opts.Active})
		result = errors.Join(result, q.Finish(ctx, item, time.Time{}))
	}
	return result
}

func (g *Gate) process(ctx context.Context, q event.Queue, submit func(context.Context, event.Delivery, Result) error, d event.Delivery, batch string) error {
	conversation := d.Event.Domain == "" || d.Event.Domain == event.Conversation
	if (!g.opts.Active || conversation) && !ShadowTarget(d.Event) {
		return q.Finish(ctx, d, time.Time{})
	}
	out, err := g.evaluate(ctx, d, batch)
	if err == nil && !out.Shadow && (out.Action == "speak" || out.Action == "dm_owner") {
		err = submit(ctx, d, out)
	}
	if err != nil {
		var failure *action.Error
		var kind interface{ ErrKind() string }
		permanent := errors.As(err, &failure) && failure.Permanent
		if errors.As(err, &kind) {
			switch kind.ErrKind() {
			case "dead", "input", "auth", "credentials":
				permanent = true
			}
		}
		if permanent || d.Attempts >= event.MaxDeliveryAttempts {
			d.Dead = true
			return errors.Join(err, q.Finish(ctx, d, time.Time{}))
		}
		return err
	}
	return q.Finish(ctx, d, out.Again)
}

// ShadowTarget 只允许可确认的公屏或群聊，旧队列中的私聊也必须在读取快照前过滤。
func ShadowTarget(e event.Event) bool {
	if (e.Domain != "" && e.Domain != event.Conversation) || (e.Kind != "" && e.Kind != event.KindMessage) || (e.Scope != event.ScopeRoom && e.Scope != event.ScopePublic) {
		return false
	}
	if e.Channel == event.ChannelLive {
		return true
	}
	if e.Channel != event.ChannelQQ {
		return false
	}
	parts := strings.Split(e.ThreadID, ":")
	return (len(parts) == 3 || len(parts) == 4) && parts[0] == "qq" && parts[len(parts)-2] == "group" && parts[len(parts)-1] != ""
}
