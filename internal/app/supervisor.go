package app

import (
	"context"
	"fmt"
	"time"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/obs"
)

type channelSupervisor struct {
	cancel context.CancelFunc
	done   chan struct{}
	gen    uint64
}

func (a *App) superviseChannel(ctx context.Context, ch channel.Channel, gen uint64) {
	if ch == nil {
		return
	}
	backoff := a.ChannelRetryMin
	if backoff <= 0 {
		backoff = time.Second
	}
	maxBackoff := a.ChannelRetryMax
	if maxBackoff <= 0 {
		maxBackoff = 30 * time.Second
	}
	if maxBackoff < backoff {
		maxBackoff = backoff
	}
	healthEvery := a.ChannelHealthEvery
	if healthEvery <= 0 {
		healthEvery = time.Second
	}
	for {
		if ctx.Err() != nil {
			return
		}
		startErr := make(chan error, 1)
		go func() { startErr <- ch.Start(ctx, a) }()
		health := time.NewTicker(healthEvery)
		announcedActive := false
		waiting := true
		for waiting {
			select {
			case <-ctx.Done():
				health.Stop()
				select {
				case startFailure := <-startErr:
					_ = startFailure
				case <-time.After(500 * time.Millisecond):
				}
				return
			case startFailure := <-startErr:
				health.Stop()
				_ = startFailure
				if ctx.Err() != nil || !a.isChannelGenActive(ch.Name(), gen) {
					return
				}
				reconnects := a.runtime().markFailure(ch.Name(), a.Now().UTC())
				_ = a.auditChannel(ctx, "channel_failed", ch.Name(), "degraded",
					fmt.Sprintf("reconnect_%d", reconnects))
				a.notifySelfPerceptionChannelDisconnected(ctx, ch.Name(), fmt.Sprintf("reconnect_%d", reconnects))
				waiting = false
			case <-health.C:
				if !a.isChannelGenActive(ch.Name(), gen) {
					continue
				}
				state := ch.Health()
				switch {
				case state.Running && state.OK:
					previous := a.runtime().status(ch.Name())
					a.runtime().markActive(ch.Name(), a.Now().UTC())
					if !announcedActive {
						if previous.Reconnects > 0 {
							_ = a.auditChannel(ctx, "channel_recovered", ch.Name(), "active", "healthy")
						}
						announcedActive = true
					}
					a.notifySelfPerceptionChannelReconnected(ctx, ch.Name())
					backoff = a.ChannelRetryMin
					if backoff <= 0 {
						backoff = time.Second
					}
				case state.Running:
					a.runtime().markDegraded(ch.Name(), a.Now().UTC())
					a.notifySelfPerceptionChannelDisconnected(ctx, ch.Name(), "health_degraded")
				}
			}
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (a *App) auditChannel(ctx context.Context, action string, name event.Channel, decision, detail string) error {
	if a.Stores.Audit == nil {
		return nil
	}
	return a.Stores.Audit.AppendAudit(ctx, obs.AuditEntry{
		ID:       fmt.Sprintf("channel-audit-%s-%s-%s-%d", action, name, detail, a.Now().UTC().UnixNano()),
		Actor:    "system",
		Action:   action,
		Subject:  string(name),
		Decision: decision,
		Detail:   detail,
		At:       a.Now().UTC(),
	})
}

func (a *App) runtime() *channelRuntime {
	a.channelMu.Lock()
	defer a.channelMu.Unlock()
	if a.channelRuntime == nil {
		a.channelRuntime = newChannelRuntime(a.Channels)
	}
	return a.channelRuntime
}
