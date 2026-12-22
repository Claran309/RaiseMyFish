package selfperception

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"RaiseMyFish/internal/core/account"
	"RaiseMyFish/internal/core/event"

	"RaiseMyFish/internal/core/self"
)

type accountState struct {
	Pending                           *accountPending `json:",omitempty"`
	RelativeReported                  bool            `json:",omitempty"`
	Day                               string          `json:",omitempty"`
	MinorDelta                        int64           `json:",omitempty"`
	Revision                          int64
	Face, Uname, Sign                 string     `json:",omitempty"`
	Follower, Following, Base, Window int64      `json:",omitempty"`
	Dynamic                           *int64     `json:",omitempty"`
	Status                            int        `json:",omitempty"`
	Started                           *time.Time `json:",omitempty"`
	Title                             string     `json:",omitempty"`
}

func (p *SelfPoller) observe(ctx context.Context, part account.Part, v account.Observation, now time.Time) error {
	if err := p.recoverPending(ctx); err != nil {
		return err
	}
	suffix := "profile"
	switch part {
	case account.Statistics, account.Relation:
		suffix = "stat"
	case account.LiveRoom:
		suffix = "live:" + p.room
	}
	key := p.key + suffix
	prev, err := p.svc.accountStore.GetSnapshot(ctx, key)
	known := err == nil
	var st accountState
	if known {
		if err = json.Unmarshal(prev.StateJSON, &st); err != nil {
			return fmt.Errorf("读取账号快照: %w", err)
		}
	} else if !errors.Is(err, self.ErrNotFound) {
		return err
	}
	var e event.Event
	switch part {
	case account.Nav, account.Member:
		e = st.profile(v, now)
	case account.Statistics, account.Relation:
		e = st.stats(v, now.In(p.svc.loc), known)
	case account.LiveRoom:
		e = st.live(v, now, known)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, hash, err := self.CanonicalStateHash(raw)
	if err != nil || hash == prev.StateHash {
		return err
	}
	if e.Kind != "" {
		st.Revision++
		// 重试以快照修订号为准，直播开始时间等观测值漂移不能重复发布。
		e.DedupeKey = fmt.Sprintf("%s:%d:%s", key, st.Revision, e.Kind)
		if part != account.LiveRoom {
			e.DedupeKey += ":" + hash[:16]
		}
		st.Pending = &accountPending{Kind: e.Kind, At: e.OccurredAt, Severity: e.Severity, Delta: e.Delta, Key: e.DedupeKey, Fields: e.Tags, Payload: e.RawPayload}
		p.recovered = false
	}
	if err = p.save(ctx, key, st, now); err != nil {
		return err
	}
	if err = p.flushPending(ctx, key, &st); err != nil {
		return err
	}
	p.recovered = true
	return nil
}

func (s *accountState) profile(v account.Observation, now time.Time) event.Event {
	var changed []string
	update := func(name string, old *string, next string) {
		if next == "" {
			return
		}
		if *old != "" && *old != next {
			changed = append(changed, name)
		}
		*old = next
	}
	update("face", &s.Face, v.Face)
	update("uname", &s.Uname, v.Uname)
	update("sign", &s.Sign, v.Sign)
	if len(changed) == 0 {
		return event.Event{}
	}
	e := accountEvent(event.KindAccountProfileChanged, 2, now)
	e.Tags = changed
	e.RawPayload, _ = json.Marshal(map[string][]string{"changed_fields": changed})
	return e
}

func (s *accountState) stats(v account.Observation, now time.Time, known bool) event.Event {
	// 按本地日历锚定固定窗，进程重启和抖动不会平移边界。
	day := now.Format("2006-01-02")
	window := time.Date(now.Year(), now.Month(), now.Day(), now.Hour()/6*6, 0, 0, 0, time.UTC).Unix()
	s.Follower, s.Following = v.Follower, v.Following
	if v.DynamicCount != nil {
		s.Dynamic = v.DynamicCount
	}
	if !known {
		s.Base = v.Follower
		s.Window = window
		s.Day = day
		return event.Event{}
	}
	delta := v.Follower - s.Base
	n := max(delta, -delta)
	// 低基数账号的相对阈值每窗至多提前结算一次，防止连续单粉刷屏。
	relative := s.Base > 0 && float64(n) >= float64(s.Base)*0.02
	closed := window > s.Window
	significant := n >= 5 || relative && (!s.RelativeReported || closed)
	if !closed && !significant {
		return event.Event{}
	}
	severity := 1
	if significant {
		severity = 2
		s.RelativeReported = true
	}
	s.Base = v.Follower
	if closed {
		s.Window = window
		s.RelativeReported = false
		if day != s.Day {
			// 日界合并尚未沉淀的小变化，已显著结算的部分不再计入。
			s.Day = day
			delta += s.MinorDelta
			severity = 2
			s.MinorDelta = 0
		} else if !significant {
			s.MinorDelta += delta
		}
	}
	if delta == 0 {
		return event.Event{}
	}
	e := accountEvent(event.KindAccountFollowerDeltaSummary, severity, now)
	e.Delta = delta
	return e
}

func (s *accountState) live(v account.Observation, now time.Time, known bool) event.Event {
	old := s.Status
	s.Status = v.LiveStatus
	if v.Title != "" {
		s.Title = "直播间"
	}
	started := s.Started
	if s.Status == 1 {
		if !v.LiveTime.IsZero() && !v.LiveTime.After(now) {
			s.Started = &v.LiveTime
		} else if old != 1 || started == nil {
			s.Started = &now
		}
	} else {
		s.Started = nil
	}
	if !known {
		return event.Event{}
	}
	var e event.Event
	switch {
	case old == 0 && s.Status == 1:
		e = accountEvent(event.KindAccountLiveStarted, 2, now)
	case old == 1 && s.Status == 0:
		e = accountEvent(event.KindAccountLiveEnded, 2, now)
		if started != nil {
			e.Delta = max(int64(0), int64(now.Sub(*started)/time.Minute))
		}
	default:
		return event.Event{}
	}
	e.RawPayload, _ = json.Marshal(map[string]string{"title": s.Title})
	return e
}
