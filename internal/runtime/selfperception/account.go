package selfperception

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"RaiseMyFish/internal/core/account"
	"RaiseMyFish/internal/core/event"
)

// SelfPoller 的所有可变状态由 Run 单写，Tick 可用注入时钟逐步离线驱动。
type SelfPoller struct {
	svc                          *Service
	source                       account.SelfAccountSource
	feed                         account.LiveFeed
	key, room                    string
	random                       func() float64
	verified, expired, connected bool
	retryAt, lastLive            time.Time
	probe                        account.Part
	level                        int
	due                          [5]time.Time
	alert                        *event.Event
	loaded, dirty, recovered     bool
}

func (s *Service) NewSelfPoller(source account.SelfAccountSource, mid, room string, feed account.LiveFeed) *SelfPoller {
	return &SelfPoller{svc: s, source: source, key: "account:bilibili:" + mid + ":", room: room, feed: feed, random: rand.Float64}
}

func pollInterval(base, low, high time.Duration, r float64) time.Duration {
	return max(low, min(high, time.Duration(float64(base)*(0.8+0.4*r))))
}

func (p *SelfPoller) Run(ctx context.Context, onError func()) {
	var updates <-chan int

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		var err error
		if p.feed != nil && p.verified && !p.expired && p.recovered {
			updates = p.feed.LiveUpdates()
		} else {
			updates = nil
		}
		select {
		case <-ctx.Done():
			return
		case status, ok := <-updates:
			if !ok {
				p.feed = nil
				continue
			}
			if p.room != "" {
				op, cancel := context.WithTimeout(ctx, 4*time.Second)
				err = p.observe(op, account.LiveRoom, account.Observation{LiveStatus: status}, p.svc.opts.Now().UTC())
				cancel()
			}
		case <-ticker.C:
			err = p.Tick(ctx)
		}
		if err != nil && onError != nil {
			onError()
		}
	}
}

func (p *SelfPoller) Tick(ctx context.Context) error {
	if !p.loaded || p.dirty || !p.recovered {
		op, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if !p.loaded {
			if err := p.restoreBreaker(op); err != nil {
				return err
			}
			p.loaded = true
		}
		if p.dirty {
			if err := p.syncBreaker(op); err != nil {
				return err
			}
		}
		if err := p.recoverPending(op); err != nil {
			return err
		}
	}
	now := p.svc.opts.Now().UTC()
	if p.alert != nil {
		return p.flushAlert(ctx)
	}
	if now.Before(p.retryAt) {
		return nil
	}
	if p.expired {
		if !p.source.ReloadChanged() {
			p.retryAt = now.Add(30 * time.Second)
			return nil
		}
		p.expired = false
		p.verified = false
		p.level = 0
		p.due = [5]time.Time{}
	}
	if p.level > 0 {
		if !p.verified {
			return p.fetch(ctx, account.Nav)
		}
		return p.fetch(ctx, p.probe)
	}
	if !now.Before(p.due[account.Nav]) {
		return p.fetch(ctx, account.Nav)
	}
	if !p.verified {
		return nil
	}
	if !p.due[account.Member].IsZero() && !now.Before(p.due[account.Member]) {
		return p.fetch(ctx, account.Member)
	}
	if !now.Before(p.due[account.Statistics]) {
		return p.fetch(ctx, account.Statistics)
	}
	connected := p.feed != nil && p.feed.WSConnected()
	if connected != p.connected {
		p.connected = connected
		if !p.due[account.LiveRoom].IsZero() {
			if connected {
				p.due[account.LiveRoom] = now.Add(5 * time.Minute)
			} else {
				p.due[account.LiveRoom] = p.lastLive.Add(pollInterval(75*time.Second, 60*time.Second, 90*time.Second, p.random()))
			}
		}
	}
	if p.room != "" && !now.Before(p.due[account.LiveRoom]) {
		return p.fetch(ctx, account.LiveRoom)
	}
	return nil
}

// 探针遇到普通网络错误也保留当前退避档位，成功后才复位。
func riskDelay(level int) time.Duration {
	return [...]time.Duration{0, 5 * time.Minute, 15 * time.Minute, 45 * time.Minute, 2 * time.Hour}[level]
}

const accountReadTimeout = 9 * time.Second

func (p *SelfPoller) fetch(ctx context.Context, part account.Part) error {
	if err := p.reserve(ctx, part); err != nil {
		return err
	}
	readCtx, cancel := context.WithTimeout(ctx, accountReadTimeout)
	v, err := p.source.Read(readCtx, part)
	cancel()
	now := p.svc.opts.Now().UTC()
	switch v.Code {
	case 412, -352, -412, -799, -101:
		kind := event.KindAccountRiskControlTriggered
		if v.Code == -101 {
			kind = event.KindAccountAuthExpired
			p.expired = true
			p.level = 0
			p.retryAt = now.Add(30 * time.Second)
		} else {
			p.probe = part
			p.level = min(p.level+1, 4)
			p.retryAt = now.Add(riskDelay(p.level))
		}
		e := accountEvent(kind, 3, now)
		e.DedupeKey = fmt.Sprintf("%s%s:%d", p.key, kind, now.Unix()/3600)
		e.CoalesceKey = e.DedupeKey
		e.RawPayload = json.RawMessage(fmt.Sprintf(`{"code":%d}`, v.Code))
		p.alert = &e
		return errors.Join(p.syncBreaker(ctx), p.flushAlert(ctx))
	}
	if err != nil || v.Code != 0 {
		if part == account.Statistics && p.level == 0 && ctx.Err() == nil {
			return p.fetch(ctx, account.Relation)
		}
		if p.level > 0 {
			p.retryAt = now.Add(riskDelay(p.level))
		} else {
			p.schedule(part, now, false)
		}
		return errors.Join(errors.New("自身账号观测暂不可用"), p.syncBreaker(ctx))
	}
	if part == p.probe {
		p.level = 0
		p.retryAt = time.Time{}
	}
	breakerErr := p.syncBreaker(ctx)
	p.schedule(part, now, true)
	op, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	return errors.Join(breakerErr, p.observe(op, part, v, now))
}

func (p *SelfPoller) schedule(part account.Part, now time.Time, success bool) {
	switch part {
	case account.Nav:
		p.due[account.Nav] = now.Add(pollInterval(20*time.Minute, 15*time.Minute, 30*time.Minute, p.random()))
		if success {
			p.verified = true
			p.due[account.Member] = now.Add(30 * time.Second)
		}
	case account.Member:
		p.due[account.Member] = time.Time{}
	case account.Statistics, account.Relation:
		p.due[account.Statistics] = now.Add(pollInterval(10*time.Minute, 10*time.Minute, 15*time.Minute, p.random()))
	case account.LiveRoom:
		p.lastLive = now
		d := pollInterval(75*time.Second, 60*time.Second, 90*time.Second, p.random())
		if p.connected {
			d = 5 * time.Minute
		}
		p.due[account.LiveRoom] = now.Add(d)
	}
}

func (p *SelfPoller) flushAlert(ctx context.Context) error {
	op, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, _, err := p.svc.accountPublisher.Publish(op, *p.alert)
	if err == nil {
		p.alert = nil
	}
	return err
}

func accountEvent(kind event.Kind, severity int, now time.Time) event.Event {
	return event.Event{Domain: event.Account, Kind: kind, Severity: severity, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self", OccurredAt: now, ReceivedAt: now}
}
