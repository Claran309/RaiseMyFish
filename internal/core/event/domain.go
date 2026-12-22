package event

import (
	"errors"
	"fmt"
	"time"
)

type Domain string

const (
	Conversation       Domain = "conversation"
	Account            Domain = "account"
	System             Domain = "system"
	Environment        Domain = "environment"
	KindFollowerDelta  Kind   = "bili.follower_delta"
	KindAvatarChanged  Kind   = "account.avatar_changed"
	KindCapabilityDiff Kind   = "system.capability_diff"
	KindRouteDegraded  Kind   = "llm.route_degraded"
	KindWeatherChanged Kind   = "environment.weather_changed"
)

// 投影只读枚举与计数，永不拼接外部字符串。
func summary(k Kind, delta int64) (Domain, string) {
	switch k {
	case KindFollowerDelta:
		return Account, fmt.Sprintf("关注人数变化 %+d", delta)
	case KindAvatarChanged:
		return Account, "头像更新了"
	case KindCapabilityDiff:
		return System, "可用功能有变化"
	case KindRouteDegraded:
		return System, "当前服务有些不稳定"
	case KindWeatherChanged:
		return Environment, "天气有变化"
	}
	return "", ""
}

func (e Event) project() (Event, error) {
	d, s := summary(e.Kind, e.Delta)
	if d == "" {
		d, s = projectSelfSummary(e)
	}
	if e.Domain == "" {
		e.Domain = Conversation
	}
	if e.Domain != Conversation && e.Domain != Account && e.Domain != System && e.Domain != Environment ||
		d != "" && e.Domain != d || e.Delta < -1_000_000_000 || e.Delta > 1_000_000_000 {
		return Event{}, errors.New("事件域、类型或计数无效")
	}
	if e.Severity == 0 {
		e.Severity = 1
		if e.Domain == Conversation {
			e.Severity = 2
		}
	}
	if e.Severity < 1 || e.Severity > 3 || e.WindowSeconds < 0 || e.WindowSeconds > 86400 || e.AfterSeconds < 0 || e.AfterSeconds > 86400 || e.WindowSeconds > 0 && e.AfterSeconds > 0 {
		return Event{}, errors.New("事件等级或折叠参数无效")
	}
	e.PublicSummary = s
	if e.Domain != Conversation || e.Scope == ScopeSystem || len(e.RawPayload) > 0 {
		if s == "" && e.Scope != ScopeSystem {
			return Event{}, errors.New("没有允许公开的事件投影")
		}
		e.Text = s
		e.Payload = nil
		e.Tags = nil
		if e.Domain != Conversation {
			e.ActorID = ""
		}
		e.ActorName = ""
		e.Source = "projection"
		e.AddresseeID = ""
		e.ReplyTo = ""
	}
	e.RawPayload = nil
	return e, nil
}

// Batch 是待消费窗口。已到期的窗口不得再次重置。
type Batch struct {
	Event      Event
	First, Due time.Time
}

func NewBatch(e Event, now time.Time) Batch {
	if e.Private() && e.Domain == Conversation && e.Kind == KindMessage {
		e.CoalesceKey = "dm"
		e.WindowSeconds = 0
		e.AfterSeconds = 3
	}
	b := Batch{e, now, now}
	if e.CoalesceKey == "" {
		return b
	}
	if e.WindowSeconds > 0 {
		w := int64(e.WindowSeconds)
		b.Due = time.Unix((now.Unix()/w+1)*w, 0)
	} else if e.AfterSeconds > 0 {
		b.Due = now.Add(time.Duration(min(60, e.AfterSeconds)) * time.Second)
	}
	return b
}

// Merge 在同一分区内合并，保留首事件身份，避免跨租户、跨窗口折叠。
func (b Batch) Merge(next Batch) (Batch, bool) {
	a, n := b.Event, next.Event
	if !next.First.Before(b.Due) || next.First.Before(b.First) || a.CoalesceKey == "" || a.CoalesceKey != n.CoalesceKey ||
		a.Channel != n.Channel || a.ThreadID != n.ThreadID || a.Scope != n.Scope || a.ActorID != n.ActorID || a.Domain != n.Domain || a.Kind != n.Kind ||
		a.WindowSeconds != n.WindowSeconds || a.AfterSeconds != n.AfterSeconds {
		return b, false
	}
	if a.AfterSeconds > 0 {
		capWait := time.Minute
		if a.Private() && a.Kind == KindMessage {
			capWait = 10 * time.Second
		}
		b.Due = next.Due
		if end := b.First.Add(capWait); b.Due.After(end) {
			b.Due = end
		}
	}
	switch {
	case a.Kind == KindFollowerDelta || a.Kind == KindAccountFollowerDeltaSummary:
		n.Delta += a.Delta
		var err error
		if n, err = n.project(); err != nil {
			return b, false
		}
	case a.Kind == KindSystemChannelDisconnected || a.Kind == KindSystemChannelReconnected ||
		a.Kind == KindSystemRoutingDegraded || a.Kind == KindSystemRoutingRecovered || a.Kind == KindSystemRestartRecovered:
		if a.Delta > n.Delta {
			n.Delta = a.Delta
		}
		var err error
		if n, err = n.project(); err != nil {
			return b, false
		}
	case a.Private() && a.Kind == KindMessage && a.Domain == Conversation:
		n.Text = a.Text + "\n" + n.Text
	}
	n.ID, n.DedupeKey, n.Seq = a.ID, a.DedupeKey, a.Seq
	n.Severity = max(a.Severity, n.Severity)
	b.Event = n
	return b, true
}
