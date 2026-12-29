package silence

import (
	"context"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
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
	conversation := d.Event.Domain == "" || d.Event.Domain == event.Conversation
	if (!g.opts.Active || conversation) && !ShadowTarget(d.Event) {
		return q.Finish(ctx, d, time.Time{})
	}
	out, err := g.Evaluate(ctx, d)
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
