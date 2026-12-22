package selfperception

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
)

const (
	SnapshotKeyTimeLastSegment = "env:time:last_segment"
	SnapshotPrefixChannelIdle  = "env:idle:"
)

type timeSegmentSnapshot struct {
	Date     string `json:"date"`
	Segment  string `json:"segment"`
	TimeZone string `json:"timezone"`
}

// SegmentForLocalTime 按本地时钟将一天划分为 morning(06:00)/noon(12:00)/evening(18:00)/late_night(23:00)。
func SegmentForLocalTime(local time.Time) (key string, code int64) {
	hour := local.Hour()
	switch {
	case hour >= 6 && hour < 12:
		return "morning", event.TimeSegmentMorning
	case hour >= 12 && hour < 18:
		return "noon", event.TimeSegmentNoon
	case hour >= 18 && hour < 23:
		return "evening", event.TimeSegmentEvening
	default:
		return "late_night", event.TimeSegmentLateNight
	}
}

// TimeRhythmProducer 按配置时区产出 environment.time_segment_changed 与 environment.new_day_started，
// 通过 CoalesceKey 与 env:time:last_segment 快照双重去重，同段重启绝不重复发送。
type TimeRhythmProducer struct {
	snapshots self.StateSnapshotStore
	pub       Publisher
	opts      Options
	loc       *time.Location
}

func NewTimeRhythmProducer(snapshots self.StateSnapshotStore, pub Publisher, opts Options, loc *time.Location) *TimeRhythmProducer {
	return &TimeRhythmProducer{snapshots: snapshots, pub: pub, opts: opts, loc: loc}
}

// Check 检查当前本地日期与时段，仅在跨自然日或跨时段时发出事件并推进快照。
func (p *TimeRhythmProducer) Check(ctx context.Context) error {
	now := p.opts.Now().UTC()
	local := now.In(p.loc)
	dateStr := local.Format("2006-01-02")
	segKey, segCode := SegmentForLocalTime(local)

	var prev timeSegmentSnapshot
	hasPrev := false
	snap, err := p.snapshots.GetSnapshot(ctx, SnapshotKeyTimeLastSegment)
	if err == nil {
		if uerr := json.Unmarshal(snap.StateJSON, &prev); uerr == nil {
			hasPrev = true
		}
	} else if !errors.Is(err, self.ErrNotFound) {
		return err
	}

	if hasPrev && prev.Date == dateStr && prev.Segment == segKey && prev.TimeZone == p.opts.TimeZone {
		// 同日同时段零变更短路，重启绝不重复发。
		return nil
	}

	if hasPrev && prev.Date != "" && prev.Date != dateStr {
		dayKey := "env:day:" + dateStr
		dayEv := event.Event{
			Domain:      event.Environment,
			Kind:        event.KindEnvNewDayStarted,
			Scope:       event.ScopePublic,
			Channel:     event.ChannelSystem,
			ThreadID:    "environment:clock",
			Severity:    1,
			DedupeKey:   dayKey,
			CoalesceKey: dayKey,
			OccurredAt:  now,
			ReceivedAt:  now,
		}
		if _, _, err := p.pub.Publish(ctx, dayEv); err != nil {
			return err
		}
	}

	if !hasPrev || prev.Date != dateStr || prev.Segment != segKey {
		segKeyFull := fmt.Sprintf("env:time:%s:%s", dateStr, segKey)
		segEv := event.Event{
			Domain:      event.Environment,
			Kind:        event.KindEnvTimeSegmentChanged,
			Scope:       event.ScopePublic,
			Channel:     event.ChannelSystem,
			ThreadID:    "environment:clock",
			Severity:    1,
			Delta:       segCode,
			DedupeKey:   segKeyFull,
			CoalesceKey: segKeyFull,
			OccurredAt:  now,
			ReceivedAt:  now,
		}
		if _, _, err := p.pub.Publish(ctx, segEv); err != nil {
			return err
		}
	}

	payload, err := json.Marshal(timeSegmentSnapshot{
		Date:     dateStr,
		Segment:  segKey,
		TimeZone: p.opts.TimeZone,
	})
	if err != nil {
		return err
	}
	_, err = p.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   SnapshotKeyTimeLastSegment,
		Domain:        event.Environment,
		Scope:         event.ScopeSystem,
		OwnerPersonID: person.OwnerID,
		Channel:       event.ChannelSystem,
		ThreadID:      "",
		StateJSON:     payload,
		ObservedAt:    now,
		UpdatedAt:     now,
	})
	return err
}

type channelIdleSnapshot struct {
	Channel            event.Channel `json:"channel"`
	ThreadID           string        `json:"thread_id"`
	LastInteractionAt  time.Time     `json:"last_interaction_at"`
	LastMilestoneHours int           `json:"last_milestone_hours"`
}

// IdleMilestoneTracker 追踪活跃房间/私聊距上次互动时长，越过 6h/24h/72h 粗粒度阶梯各触发一次；
// 有新互动立即重置阶梯，仅作被动上下文，绝不主动发言。
type IdleMilestoneTracker struct {
	snapshots  self.StateSnapshotStore
	pub        Publisher
	opts       Options
	milestones []int
}

func NewIdleMilestoneTracker(snapshots self.StateSnapshotStore, pub Publisher, opts Options) *IdleMilestoneTracker {
	ms := append([]int(nil), opts.IdleMilestonesHours...)
	sort.Ints(ms)
	return &IdleMilestoneTracker{
		snapshots:  snapshots,
		pub:        pub,
		opts:       opts,
		milestones: ms,
	}
}

func idleSnapshotKey(ch event.Channel, threadID string) string {
	return SnapshotPrefixChannelIdle + string(ch) + ":" + strings.TrimSpace(threadID)
}

// RecordInteraction 记录一次活跃房间/私聊互动，并立即重置其静默阶梯。
func (t *IdleMilestoneTracker) RecordInteraction(ctx context.Context, ch event.Channel, threadID string, at time.Time) error {
	threadID = strings.TrimSpace(threadID)
	if !ch.Valid() || ch == event.ChannelSystem || ch == event.ChannelOperator || threadID == "" {
		return nil
	}
	now := t.opts.Now().UTC()
	if at.IsZero() {
		at = now
	} else {
		at = at.UTC()
	}
	payload, err := json.Marshal(channelIdleSnapshot{
		Channel:            ch,
		ThreadID:           threadID,
		LastInteractionAt:  at.Truncate(time.Second),
		LastMilestoneHours: 0,
	})
	if err != nil {
		return err
	}
	_, err = t.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   idleSnapshotKey(ch, threadID),
		Domain:        event.Environment,
		Scope:         event.ScopeSystem,
		OwnerPersonID: person.OwnerID,
		Channel:       ch,
		ThreadID:      threadID,
		StateJSON:     payload,
		ObservedAt:    now,
		UpdatedAt:     now,
	})
	return err
}

// Check 扫描已追踪线程的静默时长，对新越过的粗粒度阶梯各发出一次 environment.channel_idle_milestone。
func (t *IdleMilestoneTracker) Check(ctx context.Context) error {
	snaps, err := t.snapshots.ListSnapshotsByDomain(ctx, event.Environment, 500)
	if err != nil {
		return err
	}
	now := t.opts.Now().UTC()
	var errs []error
	for _, snap := range snaps {
		if !strings.HasPrefix(snap.SnapshotKey, SnapshotPrefixChannelIdle) {
			continue
		}
		var st channelIdleSnapshot
		if err := json.Unmarshal(snap.StateJSON, &st); err != nil {
			continue
		}
		if st.LastInteractionAt.IsZero() || !now.After(st.LastInteractionAt) {
			continue
		}
		idleHours := now.Sub(st.LastInteractionAt).Hours()
		crossed := 0
		for _, m := range t.milestones {
			if idleHours >= float64(m) && m > st.LastMilestoneHours {
				crossed = m
			}
		}
		if crossed == 0 {
			continue
		}
		// 保持 scope='system' 避免私聊线程静默事件跨线程泄露至公开上下文。
		ev := event.Event{
			Domain:      event.Environment,
			Kind:        event.KindEnvChannelIdleMilestone,
			Scope:       event.ScopeSystem,
			Channel:     st.Channel,
			ThreadID:    st.ThreadID,
			Severity:    1,
			Delta:       int64(crossed),
			DedupeKey:   fmt.Sprintf("env:idle:%s:%s:%d:%dh", st.Channel, st.ThreadID, st.LastInteractionAt.Unix(), crossed),
			CoalesceKey: fmt.Sprintf("env:idle:%s:%s:%dh", st.Channel, st.ThreadID, crossed),
			OccurredAt:  now,
			ReceivedAt:  now,
		}
		if _, _, err := t.pub.Publish(ctx, ev); err != nil {
			errs = append(errs, err)
			continue
		}
		st.LastMilestoneHours = crossed
		payload, err := json.Marshal(st)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err := t.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
			SnapshotKey:   snap.SnapshotKey,
			Domain:        event.Environment,
			Scope:         event.ScopeSystem,
			OwnerPersonID: person.OwnerID,
			Channel:       st.Channel,
			ThreadID:      st.ThreadID,
			StateJSON:     payload,
			ObservedAt:    now,
			UpdatedAt:     now,
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
