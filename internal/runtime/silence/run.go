package silence

import (
	"context"
	"errors"
	"time"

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
	for ctx.Err() == nil {
		err := g.step(ctx, q, submit)
		if err == nil {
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
		delay := min(5*time.Second, max(50*time.Millisecond, time.Until(next)))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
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
	out, err := g.Evaluate(ctx, d)
	if err != nil {
		return err
	}
	if !out.Shadow && (out.Action == "speak" || out.Action == "dm_owner") {
		if err := submit(ctx, d, out); err != nil {
			return err
		}
	}
	return q.Finish(ctx, d, out.Again)
}
