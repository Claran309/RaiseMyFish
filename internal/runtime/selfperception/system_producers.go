package selfperception

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
)

const (
	SnapshotKeyHeartbeat          = "system:heartbeat"
	SnapshotKeyCapabilityManifest = "system:capability_manifest"
	SnapshotPrefixChannel         = "system:channel:"
	SnapshotPrefixRouting         = "system:routing:"
)

// HeartbeatMonitor 维护运行心跳并在重启时计算真实停机时长，产出 system.restart_recovered。
type HeartbeatMonitor struct {
	snapshots self.StateSnapshotStore
	pub       Publisher
	opts      Options
}

func NewHeartbeatMonitor(snapshots self.StateSnapshotStore, pub Publisher, opts Options) *HeartbeatMonitor {
	return &HeartbeatMonitor{snapshots: snapshots, pub: pub, opts: opts}
}

type heartbeatState struct {
	HeartbeatAt string `json:"heartbeat_at"`
	Status      string `json:"status"`
}

// CheckRestart 对比上次持久化的 system:heartbeat，计算停机秒数并刷新当前心跳快照。
// downtime_seconds >= RestartMinDowntime(默认 300s) 时 Severity=2，短重启 Severity=1。
func (m *HeartbeatMonitor) CheckRestart(ctx context.Context) (int64, error) {
	now := m.opts.Now().UTC()
	var downtimeSec int64
	prev, err := m.snapshots.GetSnapshot(ctx, SnapshotKeyHeartbeat)
	if err == nil && !prev.ObservedAt.IsZero() && now.After(prev.ObservedAt) {
		downtimeSec = int64(now.Sub(prev.ObservedAt).Seconds())
		if downtimeSec > 0 {
			severity := 1
			if downtimeSec >= int64(m.opts.RestartMinDowntime.Seconds()) {
				severity = 2
			}
			raw, _ := json.Marshal(map[string]any{
				"previous_heartbeat_at": prev.ObservedAt.UTC().Format(time.RFC3339),
				"recovered_at":          now.Format(time.RFC3339),
				"downtime_seconds":      downtimeSec,
			})
			loc, err := LoadLocation(m.opts.TimeZone)
			if err != nil {
				return 0, err
			}
			ev := event.Event{
				Domain:      event.System,
				Kind:        event.KindSystemRestartRecovered,
				Scope:       event.ScopeSystem,
				Channel:     event.ChannelSystem,
				ThreadID:    "system:self",
				Severity:    severity,
				Delta:       downtimeSec,
				DedupeKey:   fmt.Sprintf("sys:restart:%d", prev.ObservedAt.UTC().Unix()),
				CoalesceKey: "sys:restart",
				RawPayload:  raw,
				OccurredAt:  now.In(loc),
				ReceivedAt:  now,
			}
			if _, _, pubErr := m.pub.Publish(ctx, ev); pubErr != nil {
				return 0, pubErr
			}
		}
	} else if err != nil && !errors.Is(err, self.ErrNotFound) {
		return 0, err
	}
	if err := m.Beat(ctx); err != nil {
		return downtimeSec, err
	}
	return downtimeSec, nil
}

// Beat 刷新 system:heartbeat 快照，供下次重启计算停机时长。
func (m *HeartbeatMonitor) Beat(ctx context.Context) error {
	now := m.opts.Now().UTC()
	payload, err := json.Marshal(heartbeatState{
		HeartbeatAt: now.Format(time.RFC3339),
		Status:      "online",
	})
	if err != nil {
		return err
	}
	_, err = m.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   SnapshotKeyHeartbeat,
		Domain:        event.System,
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

// ChannelMonitor 监听通道断连与重连钩子，走 M3 Debounce（默认 window=30s, max_wait=60s）过滤瞬时闪断。
type ChannelMonitor struct {
	mu        sync.Mutex
	snapshots self.StateSnapshotStore
	pub       Publisher
	opts      Options
	down      map[event.Channel]*channelDownState
}

type channelDownState struct {
	since            time.Time
	sustainedEmitted bool
	lastRawReason    string
	healthySince     time.Time
}

func NewChannelMonitor(snapshots self.StateSnapshotStore, pub Publisher, opts Options) *ChannelMonitor {
	return &ChannelMonitor{
		snapshots: snapshots,
		pub:       pub,
		opts:      opts,
		down:      make(map[event.Channel]*channelDownState),
	}
}

func channelIncidentKey(ch event.Channel, since time.Time) string {
	return fmt.Sprintf("sys:ch:%s:inc:%d", ch, since.UTC().Unix())
}

// OnDisconnected 记录通道断连并经 M3 Debounce 发出 system.channel_disconnected。
// 评论仅在防抖确认后发布一次有效跃迁。其余通道持续时长未达 ChannelSustainedMin(60s) 时为 Severity=1（不膨胀 cog_experience），达到或超过后提升为 Severity=2。
func (m *ChannelMonitor) OnDisconnected(ctx context.Context, ch event.Channel, rawDetail string) error {
	if !ch.Valid() {
		return fmt.Errorf("无效通道: %q", ch)
	}
	now := m.opts.Now().UTC()
	m.mu.Lock()
	st, exists := m.down[ch]
	if !exists {
		st = &channelDownState{since: now, lastRawReason: rawDetail}
		m.down[ch] = st
	} else if rawDetail != "" {
		st.lastRawReason = rawDetail
	}
	if ch == event.ChannelComment {
		defer m.mu.Unlock()
		st.healthySince = time.Time{}
		return m.commentDownLocked(ctx, st, now)
	}
	elapsedSec := int64(now.Sub(st.since).Seconds())
	severity := 1
	dedupeKey := fmt.Sprintf("sys:ch:%s:down:%d:init:%d", ch, st.since.Unix(), now.Unix())
	if elapsedSec >= int64(m.opts.ChannelSustainedMin.Seconds()) {
		severity = 2
		st.sustainedEmitted = true
		dedupeKey = fmt.Sprintf("sys:ch:%s:down:%d:sustained", ch, st.since.Unix())
	}
	since := st.since
	m.mu.Unlock()

	if err := m.saveChannelSnapshot(ctx, ch, "disconnected", since, now); err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]any{
		"channel":         string(ch),
		"down_since":      since.Format(time.RFC3339),
		"elapsed_seconds": elapsedSec,
		"detail":          rawDetail,
	})
	afterSec := min(60, max(1, int(m.opts.ChannelDebounce.Seconds())))
	ev := event.Event{
		Domain:       event.System,
		Kind:         event.KindSystemChannelDisconnected,
		Scope:        event.ScopeSystem,
		Channel:      ch,
		ThreadID:     "system:channel:" + string(ch),
		Severity:     severity,
		Delta:        elapsedSec,
		DedupeKey:    dedupeKey,
		CoalesceKey:  channelIncidentKey(ch, since),
		AfterSeconds: afterSec,
		RawPayload:   raw,
		OccurredAt:   now,
		ReceivedAt:   now,
	}
	_, _, err := m.pub.Publish(ctx, ev)
	return err
}

// OnReconnected 记录通道恢复；短于防抖窗口的瞬时闪断仅以 Severity=1 刷新轻量上下文而不写入 cog_experience，
// 有效断连后的最终恢复以 Severity=2 沿同一周期 CoalesceKey 合并沉淀。
func (m *ChannelMonitor) OnReconnected(ctx context.Context, ch event.Channel) error {
	if !ch.Valid() {
		return fmt.Errorf("无效通道: %q", ch)
	}
	now := m.opts.Now().UTC()
	m.mu.Lock()
	st, exists := m.down[ch]
	if !exists {
		m.mu.Unlock()
		return nil
	}
	if ch == event.ChannelComment {
		defer m.mu.Unlock()
		if !st.sustainedEmitted {
			delete(m.down, ch)
			return nil
		}
		// 需要连续健康观测，单次成功不能结束当前断线周期。
		if st.healthySince.IsZero() {
			st.healthySince = now
			return nil
		}
		if now.Sub(st.healthySince) < m.opts.ChannelDebounce {
			return nil
		}
	} else {
		delete(m.down, ch)
		m.mu.Unlock()
	}

	elapsedSec := max(int64(0), int64(now.Sub(st.since).Seconds()))
	severity := 1
	if st.sustainedEmitted || elapsedSec >= int64(m.opts.ChannelDebounce.Seconds()) {
		severity = 2
	}
	if err := m.saveChannelSnapshot(ctx, ch, "connected", st.since, now); err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]any{
		"channel":          string(ch),
		"down_since":       st.since.Format(time.RFC3339),
		"recovered_at":     now.Format(time.RFC3339),
		"outage_seconds":   elapsedSec,
		"transient_flappy": severity == 1,
	})
	afterSec := min(60, max(1, int(m.opts.ChannelDebounce.Seconds())))
	ev := event.Event{
		Domain:       event.System,
		Kind:         event.KindSystemChannelReconnected,
		Scope:        event.ScopeSystem,
		Channel:      ch,
		ThreadID:     "system:channel:" + string(ch),
		Severity:     severity,
		Delta:        elapsedSec,
		DedupeKey:    fmt.Sprintf("sys:ch:%s:up:%d", ch, st.since.Unix()),
		CoalesceKey:  channelIncidentKey(ch, st.since),
		AfterSeconds: afterSec,
		RawPayload:   raw,
		OccurredAt:   now,
		ReceivedAt:   now,
	}
	_, _, err := m.pub.Publish(ctx, ev)
	if err == nil && ch == event.ChannelComment {
		delete(m.down, ch)
	}
	return err
}

// Tick 检查评论防抖窗口及其他通道的持续断连晋升。
func (m *ChannelMonitor) Tick(ctx context.Context) error {
	now := m.opts.Now().UTC()
	type pending struct {
		ch         event.Channel
		since      time.Time
		elapsedSec int64
		reason     string
	}
	var toEmit []pending
	var errs []error
	m.mu.Lock()
	for ch, st := range m.down {
		if ch == event.ChannelComment {
			if err := m.commentDownLocked(ctx, st, now); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if st.sustainedEmitted {
			continue
		}
		elapsedSec := int64(now.Sub(st.since).Seconds())
		if elapsedSec >= int64(m.opts.ChannelSustainedMin.Seconds()) {
			st.sustainedEmitted = true
			toEmit = append(toEmit, pending{
				ch: ch, since: st.since, elapsedSec: elapsedSec, reason: st.lastRawReason,
			})
		}
	}
	m.mu.Unlock()

	afterSec := min(60, max(1, int(m.opts.ChannelDebounce.Seconds())))
	for _, item := range toEmit {
		raw, _ := json.Marshal(map[string]any{
			"channel":         string(item.ch),
			"down_since":      item.since.Format(time.RFC3339),
			"elapsed_seconds": item.elapsedSec,
			"detail":          item.reason,
		})
		ev := event.Event{
			Domain:       event.System,
			Kind:         event.KindSystemChannelDisconnected,
			Scope:        event.ScopeSystem,
			Channel:      item.ch,
			ThreadID:     "system:channel:" + string(item.ch),
			Severity:     2,
			Delta:        item.elapsedSec,
			DedupeKey:    fmt.Sprintf("sys:ch:%s:down:%d:sustained", item.ch, item.since.Unix()),
			CoalesceKey:  channelIncidentKey(item.ch, item.since),
			AfterSeconds: afterSec,
			RawPayload:   raw,
			OccurredAt:   now,
			ReceivedAt:   now,
		}
		if _, _, err := m.pub.Publish(ctx, ev); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// 评论轮询的每秒健康采样和周期检查共用同一跃迁，队列防抖无法撤销已写入的事件。
func (m *ChannelMonitor) commentDownLocked(ctx context.Context, st *channelDownState, now time.Time) error {
	elapsed := now.Sub(st.since)
	if st.sustainedEmitted || elapsed < m.opts.ChannelDebounce {
		return nil
	}
	const ch = event.ChannelComment
	if err := m.saveChannelSnapshot(ctx, ch, "disconnected", st.since, now); err != nil {
		return err
	}
	seconds := int64(elapsed.Seconds())
	raw, _ := json.Marshal(map[string]any{"channel": ch, "down_since": st.since.Format(time.RFC3339), "elapsed_seconds": seconds, "detail": st.lastRawReason})
	_, _, err := m.pub.Publish(ctx, event.Event{
		Domain: event.System, Kind: event.KindSystemChannelDisconnected, Scope: event.ScopeSystem,
		Channel: ch, ThreadID: "system:channel:" + string(ch), Severity: 2, Delta: seconds,
		DedupeKey:   fmt.Sprintf("sys:ch:%s:down:%d:sustained", ch, st.since.Unix()),
		CoalesceKey: channelIncidentKey(ch, st.since), RawPayload: raw, OccurredAt: now, ReceivedAt: now,
	})
	if err == nil {
		st.sustainedEmitted = true
	}
	return err
}

func (m *ChannelMonitor) saveChannelSnapshot(ctx context.Context, ch event.Channel, status string, since, now time.Time) error {
	if m.snapshots == nil {
		return nil
	}
	payload, err := json.Marshal(map[string]any{
		"channel": string(ch),
		"status":  status,
		"since":   since.UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	_, err = m.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   SnapshotPrefixChannel + string(ch),
		Domain:        event.System,
		Scope:         event.ScopeSystem,
		OwnerPersonID: person.OwnerID,
		Channel:       ch,
		ThreadID:      "",
		StateJSON:     payload,
		ObservedAt:    now,
		UpdatedAt:     now,
	})
	return err
}

// RoutingMonitor 监测 LLM 主备降级/限流回退与恢复，按 5m 固定窗折叠并彻底隔离内部供应商/成本/堆栈。
type RoutingMonitor struct {
	mu        sync.Mutex
	snapshots self.StateSnapshotStore
	pub       Publisher
	opts      Options
	degraded  map[string]*routingDegradedState
}

type routingDegradedState struct {
	since            time.Time
	sustainedEmitted bool
	lastMeta         map[string]any
}

func NewRoutingMonitor(snapshots self.StateSnapshotStore, pub Publisher, opts Options) *RoutingMonitor {
	return &RoutingMonitor{
		snapshots: snapshots,
		pub:       pub,
		opts:      opts,
		degraded:  make(map[string]*routingDegradedState),
	}
}

func normalizeTier(tier string) string {
	t := strings.ToLower(strings.TrimSpace(tier))
	if t == "" {
		return "default"
	}
	return t
}

// OnDegraded 在路由降级/限流回退时按 CoalesceKey="sys:route:<tier>" 5m 固定窗折叠发出事件。
// rawMeta（供应商名、URL、HTTP 码、USD 成本、堆栈等）仅保留在 scope='system' 的 RawPayload，绝不进入 PublicSummary。
func (m *RoutingMonitor) OnDegraded(ctx context.Context, tier string, rawMeta map[string]any) error {
	tier = normalizeTier(tier)
	now := m.opts.Now().UTC()
	m.mu.Lock()
	st, exists := m.degraded[tier]
	if !exists {
		st = &routingDegradedState{since: now, lastMeta: rawMeta}
		m.degraded[tier] = st
	} else if len(rawMeta) > 0 {
		st.lastMeta = rawMeta
	}
	elapsedSec := int64(now.Sub(st.since).Seconds())
	severity := 1
	winSec := max(int64(1), int64(m.opts.RoutingWindow.Seconds()))
	dedupeKey := fmt.Sprintf("sys:route:%s:deg:%d:w%d", tier, st.since.Unix(), now.Unix()/winSec)
	if elapsedSec >= int64(m.opts.RoutingSustainedMin.Seconds()) {
		severity = 2
		st.sustainedEmitted = true
		dedupeKey = fmt.Sprintf("sys:route:%s:deg:%d:sustained", tier, st.since.Unix())
	}
	since := st.since
	m.mu.Unlock()

	if err := m.saveRoutingSnapshot(ctx, tier, "degraded", since, now); err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]any{
		"tier":            tier,
		"degraded_since":  since.Format(time.RFC3339),
		"elapsed_seconds": elapsedSec,
		"meta":            rawMeta,
	})
	ev := event.Event{
		Domain:        event.System,
		Kind:          event.KindSystemRoutingDegraded,
		Scope:         event.ScopeSystem,
		Channel:       event.ChannelSystem,
		ThreadID:      "system:routing",
		Severity:      severity,
		Delta:         elapsedSec,
		DedupeKey:     dedupeKey,
		CoalesceKey:   "sys:route:" + tier,
		WindowSeconds: int(winSec),
		RawPayload:    raw,
		OccurredAt:    now,
		ReceivedAt:    now,
	}
	_, _, err := m.pub.Publish(ctx, ev)
	return err
}

// OnRecovered 在降级路由恢复正常时发出 system.routing_recovered；持续降级 >= 2m 的恢复以 Severity=2 沉淀。
func (m *RoutingMonitor) OnRecovered(ctx context.Context, tier string) error {
	tier = normalizeTier(tier)
	now := m.opts.Now().UTC()
	m.mu.Lock()
	st, exists := m.degraded[tier]
	if !exists {
		m.mu.Unlock()
		return nil
	}
	delete(m.degraded, tier)
	m.mu.Unlock()

	elapsedSec := max(int64(0), int64(now.Sub(st.since).Seconds()))
	severity := 1
	if st.sustainedEmitted || elapsedSec >= int64(m.opts.RoutingSustainedMin.Seconds()) {
		severity = 2
	}
	if err := m.saveRoutingSnapshot(ctx, tier, "healthy", st.since, now); err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]any{
		"tier":             tier,
		"degraded_since":   st.since.Format(time.RFC3339),
		"recovered_at":     now.Format(time.RFC3339),
		"degraded_seconds": elapsedSec,
	})
	winSec := max(1, int(m.opts.RoutingWindow.Seconds()))
	ev := event.Event{
		Domain:        event.System,
		Kind:          event.KindSystemRoutingRecovered,
		Scope:         event.ScopeSystem,
		Channel:       event.ChannelSystem,
		ThreadID:      "system:routing",
		Severity:      severity,
		Delta:         elapsedSec,
		DedupeKey:     fmt.Sprintf("sys:route:%s:rec:%d", tier, st.since.Unix()),
		CoalesceKey:   "sys:route:" + tier,
		WindowSeconds: winSec,
		RawPayload:    raw,
		OccurredAt:    now,
		ReceivedAt:    now,
	}
	_, _, err := m.pub.Publish(ctx, ev)
	return err
}

// Tick 将持续降级 >= 2m 的路由晋升为 Severity=2 沉淀事件。
func (m *RoutingMonitor) Tick(ctx context.Context) error {
	now := m.opts.Now().UTC()
	type pending struct {
		tier       string
		since      time.Time
		elapsedSec int64
		meta       map[string]any
	}
	var toEmit []pending
	m.mu.Lock()
	for tier, st := range m.degraded {
		if st.sustainedEmitted {
			continue
		}
		elapsedSec := int64(now.Sub(st.since).Seconds())
		if elapsedSec >= int64(m.opts.RoutingSustainedMin.Seconds()) {
			st.sustainedEmitted = true
			toEmit = append(toEmit, pending{
				tier: tier, since: st.since, elapsedSec: elapsedSec, meta: st.lastMeta,
			})
		}
	}
	m.mu.Unlock()

	var errs []error
	winSec := max(1, int(m.opts.RoutingWindow.Seconds()))
	for _, item := range toEmit {
		raw, _ := json.Marshal(map[string]any{
			"tier":            item.tier,
			"degraded_since":  item.since.Format(time.RFC3339),
			"elapsed_seconds": item.elapsedSec,
			"meta":            item.meta,
		})
		ev := event.Event{
			Domain:        event.System,
			Kind:          event.KindSystemRoutingDegraded,
			Scope:         event.ScopeSystem,
			Channel:       event.ChannelSystem,
			ThreadID:      "system:routing",
			Severity:      2,
			Delta:         item.elapsedSec,
			DedupeKey:     fmt.Sprintf("sys:route:%s:deg:%d:sustained", item.tier, item.since.Unix()),
			CoalesceKey:   "sys:route:" + item.tier,
			WindowSeconds: winSec,
			RawPayload:    raw,
			OccurredAt:    now,
			ReceivedAt:    now,
		}
		if _, _, err := m.pub.Publish(ctx, ev); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *RoutingMonitor) saveRoutingSnapshot(ctx context.Context, tier, status string, since, now time.Time) error {
	if m.snapshots == nil {
		return nil
	}
	// 快照严禁存放凭据/供应商秘钥，仅记录脱敏状态。
	payload, err := json.Marshal(map[string]any{
		"tier":   tier,
		"status": status,
		"since":  since.UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	_, err = m.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   SnapshotPrefixRouting + tier,
		Domain:        event.System,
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

// CapabilityManifest 描述启动时规范化的能力清单（工具、通道与关键特性开关）。
type CapabilityManifest struct {
	Tools    []string `json:"tools"`
	Channels []string `json:"channels"`
	Features []string `json:"features"`
}

// Normalized 返回去重、排序、带类型前缀规范化后的能力清单（不修改原切片）。
func (c CapabilityManifest) Normalized() CapabilityManifest {
	return CapabilityManifest{
		Tools:    normalizeCapSlice(c.Tools, "tool:"),
		Channels: normalizeCapSlice(c.Channels, "channel:"),
		Features: normalizeCapSlice(c.Features, "feature:"),
	}
}

func (c CapabilityManifest) allCodes() []string {
	n := c.Normalized()
	out := make([]string, 0, len(n.Tools)+len(n.Channels)+len(n.Features))
	out = append(out, n.Tools...)
	out = append(out, n.Channels...)
	out = append(out, n.Features...)
	sort.Strings(out)
	return out
}

func normalizeCapSlice(items []string, prefix string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" {
			continue
		}
		if !strings.HasPrefix(v, prefix) {
			v = prefix + v
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// CapabilityDetector 在启动时将规范化能力清单与 system:capability_manifest 做集合 Diff。
type CapabilityDetector struct {
	snapshots self.StateSnapshotStore
	pub       Publisher
	opts      Options
}

func NewCapabilityDetector(snapshots self.StateSnapshotStore, pub Publisher, opts Options) *CapabilityDetector {
	return &CapabilityDetector{snapshots: snapshots, pub: pub, opts: opts}
}

type capabilitySnapshotState struct {
	Revision int64              `json:"revision"`
	Manifest CapabilityManifest `json:"manifest"`
}

func decodeCapabilitySnapshot(raw json.RawMessage) (capabilitySnapshotState, error) {
	var envelope struct {
		Revision int64               `json:"revision"`
		Manifest *CapabilityManifest `json:"manifest"`
		Tools    []string            `json:"tools"`
		Channels []string            `json:"channels"`
		Features []string            `json:"features"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return capabilitySnapshotState{}, err
	}
	rev := envelope.Revision
	if rev < 1 {
		rev = 1
	}
	if envelope.Manifest != nil {
		return capabilitySnapshotState{Revision: rev, Manifest: envelope.Manifest.Normalized()}, nil
	}
	return capabilitySnapshotState{
		Revision: rev,
		Manifest: (CapabilityManifest{
			Tools:    envelope.Tools,
			Channels: envelope.Channels,
			Features: envelope.Features,
		}).Normalized(),
	}, nil
}

// Check 对比当前能力清单与持久化快照：
//  1. 首次初始化仅落基线快照（Revision=1）；
//  2. 零变更直接短路不发事件；
//  3. 非空 Diff 携带单调递增 Revision 纳入幂等键（支持 A→B→A→B 往返变更），
//     先发布事件成功再推进快照，确保发布瞬时失败后重启可幂等恢复。
func (d *CapabilityDetector) Check(ctx context.Context, manifest CapabilityManifest) (added, removed []string, err error) {
	now := d.opts.Now().UTC()
	norm := manifest.Normalized()

	prevSnap, err := d.snapshots.GetSnapshot(ctx, SnapshotKeyCapabilityManifest)
	if err != nil {
		if !errors.Is(err, self.ErrNotFound) {
			return nil, nil, err
		}
		payload, merr := json.Marshal(capabilitySnapshotState{Revision: 1, Manifest: norm})
		if merr != nil {
			return nil, nil, merr
		}
		_, uerr := d.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
			SnapshotKey:   SnapshotKeyCapabilityManifest,
			Domain:        event.System,
			Scope:         event.ScopeSystem,
			OwnerPersonID: person.OwnerID,
			Channel:       event.ChannelSystem,
			ThreadID:      "",
			StateJSON:     payload,
			ObservedAt:    now,
			UpdatedAt:     now,
		})
		return nil, nil, uerr
	}

	prevState, err := decodeCapabilitySnapshot(prevSnap.StateJSON)
	if err != nil {
		return nil, nil, fmt.Errorf("解析历史能力清单快照失败: %w", err)
	}
	added, removed = diffStringSets(prevState.Manifest.allCodes(), norm.allCodes())
	if len(added) == 0 && len(removed) == 0 {
		return nil, nil, nil
	}

	prevRaw, err := json.Marshal(prevState.Manifest)
	if err != nil {
		return nil, nil, err
	}
	_, prevHash, err := self.CanonicalStateHash(prevRaw)
	if err != nil {
		return nil, nil, err
	}
	currRaw, err := json.Marshal(norm)
	if err != nil {
		return nil, nil, err
	}
	_, currHash, err := self.CanonicalStateHash(currRaw)
	if err != nil {
		return nil, nil, err
	}
	nextRev := prevState.Revision + 1
	prevPrefix := prevHash
	if len(prevPrefix) > 12 {
		prevPrefix = prevPrefix[:12]
	}
	currPrefix := currHash
	if len(currPrefix) > 12 {
		currPrefix = currPrefix[:12]
	}
	safeTags := event.BuildCapabilityTags(added, removed)
	raw, _ := json.Marshal(map[string]any{
		"revision": nextRev,
		"added":    added,
		"removed":  removed,
	})
	ev := event.Event{
		Domain:      event.System,
		Kind:        event.KindSystemCapabilityChanged,
		Scope:       event.ScopeSystem,
		Channel:     event.ChannelSystem,
		ThreadID:    "system:self",
		Severity:    2,
		Tags:        safeTags,
		DedupeKey:   fmt.Sprintf("sys:cap:v%d:%s:%s", nextRev, prevPrefix, currPrefix),
		CoalesceKey: "sys:cap",
		RawPayload:  raw,
		OccurredAt:  now,
		ReceivedAt:  now,
	}
	// 先发布成功再推进快照：若发布瞬时失败，快照维持旧 Revision，下次重启可按同一键重试恢复。
	if _, _, err := d.pub.Publish(ctx, ev); err != nil {
		return nil, nil, err
	}
	nextPayload, err := json.Marshal(capabilitySnapshotState{Revision: nextRev, Manifest: norm})
	if err != nil {
		return nil, nil, err
	}
	if _, err := d.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   SnapshotKeyCapabilityManifest,
		Domain:        event.System,
		Scope:         event.ScopeSystem,
		OwnerPersonID: person.OwnerID,
		Channel:       event.ChannelSystem,
		ThreadID:      "",
		StateJSON:     nextPayload,
		ObservedAt:    now,
		UpdatedAt:     now,
	}); err != nil {
		return nil, nil, err
	}
	return added, removed, nil
}

func diffStringSets(oldItems, newItems []string) (added, removed []string) {
	oldSet := make(map[string]struct{}, len(oldItems))
	for _, s := range oldItems {
		oldSet[s] = struct{}{}
	}
	newSet := make(map[string]struct{}, len(newItems))
	for _, s := range newItems {
		newSet[s] = struct{}{}
		if _, ok := oldSet[s]; !ok {
			added = append(added, s)
		}
	}
	for _, s := range oldItems {
		if _, ok := newSet[s]; !ok {
			removed = append(removed, s)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}
