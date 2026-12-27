package selfperception

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	idleScanPageSize           = 200
)

type timeSegmentSnapshot struct {
	Date        string `json:"date"`
	Segment     string `json:"segment"`
	SegmentDate string `json:"segment_date,omitempty"`
	TimeZone    string `json:"timezone"`
}

// SegmentForLocalTime 按本地时钟将一天划分为：
// morning(06:00)/noon(12:00)/afternoon(14:00)/evening(18:00)/night(20:00)/late_night(23:00)。
func SegmentForLocalTime(local time.Time) (key string, code int64) {
	return event.SegmentForLocalTime(local)
}

// SegmentOriginDate 返回当前时段实际起始点所在的自然日：
// 凌晨 00:00–05:59 的 late_night 属于前一日 23:00 开启的同一时段，确保午夜 00:00 不重复生成 late_night
// 且当日 23:00 真正的 evening -> late_night 切换使用新起点日期键而不被吞掉。
func SegmentOriginDate(local time.Time) string {
	if local.Hour() < 6 {
		return local.AddDate(0, 0, -1).Format("2006-01-02")
	}
	return local.Format("2006-01-02")
}

// TimeRhythmProducer 按配置时区产出 environment.time_segment_changed 与 environment.new_day_started，
// 通过绑定实际时段起点的 CoalesceKey 与 env:time:last_segment 快照双重去重，同段重启绝不重复发送。
type TimeRhythmProducer struct {
	snapshots self.StateSnapshotStore
	pub       Publisher
	opts      Options
	loc       *time.Location
}

func NewTimeRhythmProducer(snapshots self.StateSnapshotStore, pub Publisher, opts Options, loc *time.Location) *TimeRhythmProducer {
	return &TimeRhythmProducer{snapshots: snapshots, pub: pub, opts: opts, loc: loc}
}

// Check 检查当前本地日期与时段：
// - 跨自然日 00:00 仅触发 environment.new_day_started（同一 late_night 不重复发 time_segment_changed）；
// - 仅当时段键或时段起始日真正变化时触发 environment.time_segment_changed。
func (p *TimeRhythmProducer) Check(ctx context.Context) error {
	now := p.opts.Now().UTC()
	local := now.In(p.loc)
	dateStr := local.Format("2006-01-02")
	segKey, segCode := SegmentForLocalTime(local)
	segDate := SegmentOriginDate(local)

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

	prevSegDate := prev.SegmentDate
	if prevSegDate == "" {
		prevSegDate = prev.Date
	}

	if hasPrev && prev.Date == dateStr && prev.Segment == segKey && prevSegDate == segDate && prev.TimeZone == p.opts.TimeZone {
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

	if !hasPrev || prev.Segment != segKey || prevSegDate != segDate {
		segKeyFull := fmt.Sprintf("env:time:%s:%s", segDate, segKey)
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
		Date:        dateStr,
		Segment:     segKey,
		SegmentDate: segDate,
		TimeZone:    p.opts.TimeZone,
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
	PrevInteractionAt  time.Time     `json:"prev_interaction_at,omitempty"`
	LastActorHash      string        `json:"last_actor_hash,omitempty"`
	PrevActorHash      string        `json:"prev_actor_hash,omitempty"`
	LastMilestoneHours int           `json:"last_milestone_hours"`
}

func opaqueActorHash(actorID string) string {
	trimmed := strings.TrimSpace(actorID)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:8])
}

// IdleMilestoneTracker 追踪活跃房间/私聊距上次互动时长，按序越过 6h/24h/72h 粗粒度阶梯各触发一次；
// 采用分页前缀扫描避免旧线程饿死，采用 CAS 条件更新防止 Check 覆写并发新互动重置；仅作被动上下文，绝不主动发言。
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

// RecordInteraction 记录一次活跃房间/私聊互动，并经 CAS 单调推进 LastInteractionAt 立即重置静默阶梯。
func (t *IdleMilestoneTracker) RecordInteraction(ctx context.Context, ch event.Channel, threadID string, at time.Time) error {
	_, _, err := t.recordInteraction(ctx, ch, threadID, "", at)
	return err
}

func (t *IdleMilestoneTracker) recordInteraction(ctx context.Context, ch event.Channel, threadID, actorID string, at time.Time) (bool, channelIdleSnapshot, error) {
	threadID = strings.TrimSpace(threadID)
	if !ch.Valid() || ch == event.ChannelSystem || ch == event.ChannelOperator || threadID == "" {
		return false, channelIdleSnapshot{}, nil
	}
	now := t.opts.Now().UTC()
	if at.IsZero() {
		at = now
	} else {
		at = at.UTC()
	}
	at = at.Truncate(time.Microsecond)
	actorHash := opaqueActorHash(actorID)
	key := idleSnapshotKey(ch, threadID)

	for range 8 {
		expectedHash := ""
		hadPrev := false
		var prevAt time.Time
		var prevActorHash string
		prev, err := t.snapshots.GetSnapshot(ctx, key)
		if err == nil {
			expectedHash = prev.StateHash
			hadPrev = true
			var st channelIdleSnapshot
			if uerr := json.Unmarshal(prev.StateJSON, &st); uerr == nil {
				// 乱序旧互动不得倒退更新的互动时间或清除更新的重置态。
				if st.LastInteractionAt.After(at) {
					return true, st, nil
				}
				if !st.LastInteractionAt.IsZero() {
					if at.Sub(st.LastInteractionAt) >= time.Minute {
						prevAt = st.LastInteractionAt
						prevActorHash = st.LastActorHash
					} else {
						prevAt = st.PrevInteractionAt
						prevActorHash = st.PrevActorHash
					}
				}
			}
		} else if !errors.Is(err, self.ErrNotFound) {
			return false, channelIdleSnapshot{}, err
		}
		nextSnapState := channelIdleSnapshot{
			Channel:            ch,
			ThreadID:           threadID,
			LastInteractionAt:  at,
			PrevInteractionAt:  prevAt,
			LastActorHash:      actorHash,
			PrevActorHash:      prevActorHash,
			LastMilestoneHours: 0,
		}
		payload, err := json.Marshal(nextSnapState)
		if err != nil {
			return false, channelIdleSnapshot{}, err
		}
		_, swapped, err := t.snapshots.CompareAndSwapSnapshot(ctx, expectedHash, self.StateSnapshot{
			SnapshotKey:   key,
			Domain:        event.Environment,
			Scope:         event.ScopeSystem,
			OwnerPersonID: person.OwnerID,
			Channel:       ch,
			ThreadID:      threadID,
			StateJSON:     payload,
			ObservedAt:    now,
			UpdatedAt:     now,
		})
		if err != nil {
			return false, channelIdleSnapshot{}, err
		}
		if swapped {
			return hadPrev, nextSnapState, nil
		}
	}
	return false, channelIdleSnapshot{}, errors.New("并发更新通道互动静默快照冲突次数超限")
}

// Check 按 snapshot_key 升序分页全量扫描所有 env:idle: 快照，
// 按序推进跨越多档时的全部未触发阶梯，并通过 CAS 防止覆写并发 RecordInteraction。
func (t *IdleMilestoneTracker) Check(ctx context.Context) error {
	now := t.opts.Now().UTC()
	var errs []error
	afterKey := ""
	for {
		snaps, err := t.snapshots.ListSnapshotsByPrefix(ctx, event.Environment, SnapshotPrefixChannelIdle, afterKey, idleScanPageSize)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		if len(snaps) == 0 {
			break
		}
		for _, snap := range snaps {
			afterKey = snap.SnapshotKey
			if err := t.checkOne(ctx, snap, now); err != nil {
				errs = append(errs, err)
			}
		}
		if len(snaps) < idleScanPageSize {
			break
		}
	}
	return errors.Join(errs...)
}

func opaqueIdleEventID(ch event.Channel, threadID string, lastInteractionAt time.Time, milestoneHours int) string {
	// 按 contracts/event.md 严禁把原始私聊 ThreadID/账号编码进事件 ID 与 pg_notify 通知；
	// 仅使用不透明短十六进制摘要 + 固定宽度阶梯后缀（006h < 024h < 072h）以保持同刻多档升序。
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", ch, strings.TrimSpace(threadID), lastInteractionAt.UTC().Unix())))
	return fmt.Sprintf("evt:idle:%s:%03dh", hex.EncodeToString(sum[:8]), milestoneHours)
}

func (t *IdleMilestoneTracker) checkOne(ctx context.Context, snap self.StateSnapshot, now time.Time) error {
	var st channelIdleSnapshot
	if err := json.Unmarshal(snap.StateJSON, &st); err != nil {
		//nolint:nilerr // 忽略损坏的单条历史静默快照，避免阻断其他线程扫描
		return nil
	}
	if st.LastInteractionAt.IsZero() || !now.After(st.LastInteractionAt) {
		return nil
	}
	idleHours := now.Sub(st.LastInteractionAt).Hours()
	var crossed []int
	for _, m := range t.milestones {
		if idleHours >= float64(m) && m > st.LastMilestoneHours {
			crossed = append(crossed, m)
		}
	}
	if len(crossed) == 0 {
		return nil
	}

	curHash := snap.StateHash
	for _, m := range crossed {
		// 1. 先基于确定性幂等 DedupeKey + 不透明 evID 发布事件；若发布超时/失败，快照未推进，下轮自然重试。
		ev := event.Event{
			ID:          opaqueIdleEventID(st.Channel, st.ThreadID, st.LastInteractionAt, m),
			Domain:      event.Environment,
			Kind:        event.KindEnvChannelIdleMilestone,
			Scope:       event.ScopeSystem,
			Channel:     st.Channel,
			ThreadID:    st.ThreadID,
			Severity:    1,
			Delta:       int64(m),
			DedupeKey:   fmt.Sprintf("env:idle:%s:%s:%d:%dh", st.Channel, st.ThreadID, st.LastInteractionAt.Unix(), m),
			CoalesceKey: fmt.Sprintf("env:idle:%s:%s:%dh", st.Channel, st.ThreadID, m),
			OccurredAt:  now,
			ReceivedAt:  now,
		}
		if _, _, pubErr := t.pub.Publish(ctx, ev); pubErr != nil {
			return pubErr
		}

		// 2. 发布成功后再经 CAS 推进阶梯快照；若期间并发 RecordInteraction 致 swapped=false，
		//    新互动已重置且 Ingestor 会按互动周期校验忽略旧静默事件。
		nextState := st
		nextState.LastMilestoneHours = m
		payload, err := json.Marshal(nextState)
		if err != nil {
			return err
		}
		nextSnap := self.StateSnapshot{
			SnapshotKey:   snap.SnapshotKey,
			Domain:        event.Environment,
			Scope:         event.ScopeSystem,
			OwnerPersonID: person.OwnerID,
			Channel:       st.Channel,
			ThreadID:      st.ThreadID,
			StateJSON:     payload,
			ObservedAt:    now,
			UpdatedAt:     now,
		}
		res, swapped, err := t.snapshots.CompareAndSwapSnapshot(ctx, curHash, nextSnap)
		if err != nil {
			return err
		}
		if !swapped {
			return nil
		}
		st = nextState
		curHash = res.Snapshot.StateHash
	}
	return nil
}
