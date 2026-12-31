package selfperception

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
)

const (
	SnapshotKeyRuntimeContext = "self:runtime_context"
	selfSystemExternalUserID  = "system:self"
	incidentRetentionWindow   = 7 * 24 * time.Hour
)

// IngestorDeps 配置 SelfExperienceIngestor 所需依赖。
type IngestorDeps struct {
	Queue       event.SelfQueue
	Events      event.Log
	Snapshots   self.StateSnapshotStore
	Experiences cognition.ExperienceService
	Options     Options
}

// IngestOutcome 描述单次自身/时间感知事件消费结果，便于观测与测试断言。
type IngestOutcome struct {
	EventID             string
	Domain              event.Domain
	Kind                event.Kind
	PublicSummary       string
	PersistedExperience bool
	ExperienceInserted  bool
	UpdatedRuntime      bool
	FilteredReason      string
}

type runtimeIdleEntry struct {
	Channel    event.Channel `json:"channel"`
	ThreadID   string        `json:"thread_id"`
	Hours      int64         `json:"hours"`
	Summary    string        `json:"summary"`
	ObservedAt time.Time     `json:"observed_at"`
}

type channelIncidentRecord struct {
	EventID       string    `json:"event_id"`
	SourceEventID string    `json:"source_event_id"`
	Resolved      bool      `json:"resolved"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type runtimeContextState struct {
	LocalDate        string                           `json:"local_date,omitempty"`
	TimeSegmentKey   string                           `json:"time_segment_key,omitempty"`
	TimeSegment      string                           `json:"time_segment,omitempty"`
	TimeZone         string                           `json:"timezone,omitempty"`
	Notes            []self.RuntimeSelfNote           `json:"notes,omitempty"`
	ThreadIdle       map[string]runtimeIdleEntry      `json:"thread_idle,omitempty"`
	ThreadResetAt    map[string]time.Time             `json:"thread_reset_at,omitempty"`
	ChannelIncidents map[string]channelIncidentRecord `json:"channel_incidents,omitempty"`
}

type runtimeActivityEntry struct {
	LastAt        time.Time
	PrevAt        time.Time
	LastActorHash string
	PrevActorHash string
}

const maxInMemActorActivity = 512

// Ingestor 是 V4-M3.5 的 SelfExperienceIngestor：
// 1. 仅消费 event_outbox 中 Domain IN ('system','account','environment') 的独立游标，绝不干扰 silence.Gate 与 conversation；
// 2. 强制经过 M3 Sanitized Projector 与敏感模式二次校验；
// 3. 执行 Write Filter（防记忆膨胀），仅高价值跃迁幂等写入 cog_experience（含单次断连周期合并）；
// 4. 维护最近 24h 精简脱敏运行时自身/时间状态，专供 Tier 2 动态上下文注入。
type Ingestor struct {
	queue       event.SelfQueue
	events      event.Log
	snapshots   self.StateSnapshotStore
	experiences cognition.ExperienceService
	opts        Options
	loc         *time.Location

	mu             sync.RWMutex
	state          runtimeContextState
	threadActivity map[string]runtimeActivityEntry
	actorActivity  map[string]runtimeActivityEntry
}

var _ self.RuntimePerceptionReader = (*Ingestor)(nil)

func NewIngestor(d IngestorDeps) (*Ingestor, error) {
	if d.Queue == nil {
		return nil, errors.New("SelfExperienceIngestor 缺少 SelfQueue")
	}
	opts, loc, err := d.Options.withDefaults()
	if err != nil {
		return nil, err
	}
	return &Ingestor{
		queue:       d.Queue,
		events:      d.Events,
		snapshots:   d.Snapshots,
		experiences: d.Experiences,
		opts:        opts,
		loc:         loc,
		state: runtimeContextState{
			TimeZone:         opts.TimeZone,
			ThreadIdle:       make(map[string]runtimeIdleEntry),
			ThreadResetAt:    make(map[string]time.Time),
			ChannelIncidents: make(map[string]channelIncidentRecord),
		},
		threadActivity: make(map[string]runtimeActivityEntry),
		actorActivity:  make(map[string]runtimeActivityEntry),
	}, nil
}

// Warm 从持久化快照恢复最近 24h 运行时自身与时间上下文，并核对互动重置状态防止已清空的静默提示复燃。
func (in *Ingestor) Warm(ctx context.Context) error {
	if in.snapshots == nil {
		return nil
	}
	now := in.opts.Now().UTC()

	var loaded runtimeContextState
	hasLoaded := false
	if snap, err := in.snapshots.GetSnapshot(ctx, SnapshotKeyRuntimeContext); err == nil {
		if uerr := json.Unmarshal(snap.StateJSON, &loaded); uerr == nil {
			hasLoaded = true
		}
	} else if !errors.Is(err, self.ErrNotFound) {
		return err
	}

	var ts timeSegmentSnapshot
	hasTS := false
	if snap, err := in.snapshots.GetSnapshot(ctx, SnapshotKeyTimeLastSegment); err == nil {
		if uerr := json.Unmarshal(snap.StateJSON, &ts); uerr == nil && ts.Segment != "" {
			hasTS = true
		}
	} else if !errors.Is(err, self.ErrNotFound) {
		return err
	}

	// 核对每个恢复的 ThreadIdle 是否已被最新互动快照重置，杜绝 Warm 复燃。
	if hasLoaded && len(loaded.ThreadIdle) > 0 {
		for key, entry := range loaded.ThreadIdle {
			if resetAt, ok := loaded.ThreadResetAt[key]; ok && !entry.ObservedAt.After(resetAt) {
				delete(loaded.ThreadIdle, key)
				continue
			}
			idleKey := idleSnapshotKey(entry.Channel, entry.ThreadID)
			if snap, err := in.snapshots.GetSnapshot(ctx, idleKey); err == nil {
				var st channelIdleSnapshot
				if uerr := json.Unmarshal(snap.StateJSON, &st); uerr == nil {
					if st.LastMilestoneHours == 0 || st.LastInteractionAt.After(entry.ObservedAt) {
						delete(loaded.ThreadIdle, key)
					}
				}
			}
		}
	}

	// 恢复通道互动时间戳快照，支持重启后向同作用域提供可靠上次互动间隔。
	warmedActivity := make(map[string]runtimeActivityEntry)
	afterKey := ""
	for {
		snaps, err := in.snapshots.ListSnapshotsByPrefix(ctx, event.Environment, SnapshotPrefixChannelIdle, afterKey, idleScanPageSize)
		if err != nil {
			break
		}
		if len(snaps) == 0 {
			break
		}
		for _, snap := range snaps {
			afterKey = snap.SnapshotKey
			var st channelIdleSnapshot
			if uerr := json.Unmarshal(snap.StateJSON, &st); uerr != nil || !st.Channel.Valid() || strings.TrimSpace(st.ThreadID) == "" {
				continue
			}
			tKey := string(st.Channel) + ":" + strings.TrimSpace(st.ThreadID)
			warmedActivity[tKey] = runtimeActivityEntry{
				LastAt:        st.LastInteractionAt,
				PrevAt:        st.PrevInteractionAt,
				LastActorHash: st.LastActorHash,
				PrevActorHash: st.PrevActorHash,
			}
		}
		if len(snaps) < idleScanPageSize {
			break
		}
	}

	in.mu.Lock()
	defer in.mu.Unlock()
	if in.threadActivity == nil {
		in.threadActivity = make(map[string]runtimeActivityEntry)
	}
	if in.actorActivity == nil {
		in.actorActivity = make(map[string]runtimeActivityEntry)
	}
	for k, v := range warmedActivity {
		in.threadActivity[k] = v
	}
	if hasLoaded {
		if loaded.ThreadIdle == nil {
			loaded.ThreadIdle = make(map[string]runtimeIdleEntry)
		}
		if loaded.ThreadResetAt == nil {
			loaded.ThreadResetAt = make(map[string]time.Time)
		}
		if loaded.ChannelIncidents == nil {
			loaded.ChannelIncidents = make(map[string]channelIncidentRecord)
		}
		in.state = loaded
	}
	if hasTS {
		in.state.LocalDate = ts.Date
		in.state.TimeSegmentKey = ts.Segment
		in.state.TimeSegment = event.TimeSegmentLabel(event.TimeSegmentCode(ts.Segment))
		if ts.TimeZone != "" {
			in.state.TimeZone = ts.TimeZone
		}
	}
	in.pruneLocked(now)
	return nil
}

// Run 持续监听并消费非对话域 outbox 事件，遇监听中断仍每 5 秒轮询，ctx 取消即优雅退出。
func (in *Ingestor) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			_ = in.queue.Listen(ctx, wake)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	defer func() { cancel(); <-done }()

	for ctx.Err() == nil {
		_, err := in.Step(ctx)
		if err == nil {
			continue
		}
		if !errors.Is(err, event.ErrNotFound) {
			return err
		}
		check, stop := context.WithTimeout(ctx, 3*time.Second)
		next, err := in.queue.NextDueSelf(check)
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

// Step 认领并处理单条非对话域 outbox 记录，处理完毕后按独立租约令牌确认 FinishSelf。
func (in *Ingestor) Step(ctx context.Context) (IngestOutcome, error) {
	stepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	d, err := in.queue.ClaimSelf(stepCtx)
	if err != nil {
		return IngestOutcome{}, err
	}
	out, err := in.ProcessDelivery(stepCtx, d)
	if err != nil {
		return out, err
	}
	if err := in.queue.FinishSelf(stepCtx, d); err != nil {
		return out, err
	}
	return out, nil
}

// ProcessDelivery 对单条非对话域事件执行 Sanitized Projector、Write Filter、运行时上下文更新与高价值经历沉淀。
func (in *Ingestor) ProcessDelivery(ctx context.Context, d event.Delivery) (IngestOutcome, error) {
	now := in.opts.Now().UTC()
	if d.Event.Domain == "" || d.Event.Domain == event.Conversation {
		return IngestOutcome{
			EventID:        d.Event.ID,
			Domain:         d.Event.Domain,
			Kind:           d.Event.Kind,
			FilteredReason: "conversation_domain_ignored",
		}, nil
	}

	// 1. 强制经过 M3 Sanitized Projector 重新投影，彻底隔离 RawPayload / 脏字段。
	// PG 持久化只保留瞬时值，重放投影前恢复配置时区。
	if d.Event.Kind == event.KindSystemRestartRecovered {
		d.Event.OccurredAt = d.Event.OccurredAt.In(in.loc)
	}
	e, err := d.Event.Normalize(now)
	if err != nil {
		return IngestOutcome{}, fmt.Errorf("自身感知事件投影失败: %w", err)
	}
	if event.ValidatePublicSummary(e.PublicSummary) != nil {
		//nolint:nilerr // 敏感摘要经脱敏闸门拦截后完成消费，避免脏消息无限重试
		return IngestOutcome{
			EventID:        e.ID,
			Domain:         e.Domain,
			Kind:           e.Kind,
			FilteredReason: "unsafe_public_summary_blocked",
		}, nil
	}

	out := IngestOutcome{
		EventID:       e.ID,
		Domain:        e.Domain,
		Kind:          e.Kind,
		PublicSummary: e.PublicSummary,
	}

	// 2. 更新 24h 精简脱敏运行时上下文（仅注入 PromptTier2Dynamic）。
	updated, err := in.updateRuntimeContext(ctx, e, now)
	if err != nil {
		return out, err
	}
	out.UpdatedRuntime = updated

	// 3. 执行 Write Filter（防记忆膨胀）：仅高价值跃迁幂等写入 cog_experience。
	persist, reason := in.shouldPersistExperience(e)
	if !persist {
		out.FilteredReason = reason
		return out, nil
	}
	if in.experiences == nil {
		out.FilteredReason = "experience_service_unconfigured"
		return out, nil
	}

	persisted, inserted, filterReason, err := in.persistExperience(ctx, e, now)
	if err != nil {
		return out, err
	}
	out.PersistedExperience = persisted
	out.ExperienceInserted = inserted
	if filterReason != "" {
		out.FilteredReason = filterReason
	}
	return out, nil
}

// shouldPersistExperience 判定事件是否通过 M3.5 Write Filter 准入 cog_experience。
func (in *Ingestor) shouldPersistExperience(e event.Event) (bool, string) {
	switch e.Kind {
	// 高频/例行节律信号绝不写入 cog_experience（防记忆膨胀）
	case event.KindEnvTimeSegmentChanged,
		event.KindEnvNewDayStarted,
		event.KindEnvChannelIdleMilestone,
		event.KindWeatherChanged:
		return false, "rhythm_context_only"

	// 重启恢复：仅停机 >= 300s（默认 5m）且 Severity >= 2 写入，短重启不膨胀记忆
	case event.KindSystemRestartRecovered:
		if e.Severity >= 2 && e.Delta >= int64(in.opts.RestartMinDowntime.Seconds()) {
			return true, ""
		}
		return false, "short_restart_filtered"

	// 通道断连/恢复、路由降级/恢复：仅持续/有效跃迁（Severity >= 2）写入，瞬时抖动不写
	case event.KindSystemChannelDisconnected,
		event.KindSystemChannelReconnected,
		event.KindSystemRoutingDegraded,
		event.KindSystemRoutingRecovered,
		event.KindRouteDegraded:
		if e.Severity >= 2 {
			return true, ""
		}
		return false, "transient_jitter_filtered"

	// 能力清单变更：非空 Diff（Severity >= 2）必写
	case event.KindSystemCapabilityChanged, event.KindCapabilityDiff:
		if e.Severity >= 2 {
			return true, ""
		}
		return false, "low_severity_filtered"

	// 预留 account 域高价值事件支持（供 V4-M3.5-2 无缝消费）
	case event.KindAccountProfileChanged,
		event.KindAvatarChanged,
		event.KindAccountLiveStarted,
		event.KindAccountLiveEnded:
		if e.Severity >= 2 {
			return true, ""
		}
		return false, "low_severity_filtered"

	case event.KindAccountFollowerDeltaSummary, event.KindFollowerDelta:
		if e.Severity >= 2 && e.Delta != 0 {
			return true, ""
		}
		return false, "minor_follower_delta_filtered"

	case event.KindAccountRiskControlTriggered, event.KindAccountAuthExpired:
		if e.Severity >= 3 {
			return true, ""
		}
		return false, "low_severity_filtered"
	}
	return false, "unrecognized_kind_filtered"
}

func (in *Ingestor) persistExperience(ctx context.Context, e event.Event, now time.Time) (persisted, inserted bool, filterReason string, err error) {
	// 单次通道断连周期合并：同一断连周期（sys:ch:<ch>:inc:<unix>）在 cog_experience 中最终仅保留 1 条活跃经历。
	incidentKey := ""
	if e.Kind == event.KindSystemChannelDisconnected || e.Kind == event.KindSystemChannelReconnected {
		incidentKey = strings.TrimSpace(e.CoalesceKey)
	}
	if incidentKey != "" {
		in.mu.RLock()
		inc, exists := in.state.ChannelIncidents[incidentKey]
		in.mu.RUnlock()
		if exists {
			switch e.Kind {
			case event.KindSystemChannelDisconnected:
				if inc.Resolved {
					return false, false, "channel_incident_already_resolved", nil
				}
				if inc.EventID != "" && inc.EventID != e.ID {
					return false, false, "channel_incident_already_recorded", nil
				}
			case event.KindSystemChannelReconnected:
				if inc.Resolved && inc.EventID != "" && inc.EventID != e.ID {
					return false, false, "channel_incident_already_resolved", nil
				}
				if !inc.Resolved && inc.SourceEventID != "" && inc.SourceEventID != normalizeOpaqueSourceID(e.ID) {
					// 已有持续断连中期记录，恢复到达时撤回旧中间记录再写入最终恢复记录，确保活跃经历恰好 1 条。
					if terr := in.experiences.ApplyTombstone(ctx, cognition.RedactionTombstone{
						SourceEventID: inc.SourceEventID,
						OperatorID:    cognition.OperatorSystem,
						Operation:     cognition.Retract,
						Reason:        cognition.Correction,
						At:            now,
					}); terr != nil {
						return false, false, "", fmt.Errorf("合并撤回旧断连经历失败: %w", terr)
					}
				}
			}
		}
	}

	sourceID := e.ID
	sourceSeq := e.Seq
	if sourceSeq <= 0 {
		if in.events == nil {
			return false, false, "", errors.New("写入 cog_experience 缺少正整数 source_seq 与事件日志")
		}
		res, aerr := in.events.Append(ctx, e)
		if aerr != nil {
			return false, false, "", fmt.Errorf("补录自身感知事件日志失败: %w", aerr)
		}
		sourceID = res.Event.ID
		sourceSeq = res.Event.Seq
	}

	opaqueSrc := normalizeOpaqueSourceID(sourceID)
	expID := "exp:self:" + opaqueSrc
	if len(expID) > 128 {
		sum := sha256.Sum256([]byte(sourceID))
		expID = "exp:self:" + hex.EncodeToString(sum[:16])
	}

	access := person.Access{Scope: event.ScopePublic}
	if e.Severity >= 3 || e.Kind == event.KindAccountRiskControlTriggered || e.Kind == event.KindAccountAuthExpired {
		access = person.Access{Scope: event.ScopeSystem, OwnerPersonID: person.OwnerID}
	}

	res, err := in.experiences.IngestExperience(ctx, cognition.ExperienceIngestInput{
		ID:                expID,
		SourceEventID:     opaqueSrc,
		SourceSeq:         sourceSeq,
		OccurredAt:        e.OccurredAt,
		Original:          person.Account{Channel: event.ChannelSystem, ExternalUserID: selfSystemExternalUserID},
		Access:            access,
		IngestSource:      cognition.IngestSystemObserved,
		EventAuthenticity: cognition.SystemObserved,
		ClaimVeracity:     cognition.VerifiedFact,
		SourceType:        cognition.SystemObs,
		Body:              e.PublicSummary,
	})
	if err != nil {
		return false, false, "", fmt.Errorf("沉淀自身感知经历失败: %w", err)
	}

	if incidentKey != "" {
		resolved := e.Kind == event.KindSystemChannelReconnected
		in.mu.Lock()
		if in.state.ChannelIncidents == nil {
			in.state.ChannelIncidents = make(map[string]channelIncidentRecord)
		}
		in.state.ChannelIncidents[incidentKey] = channelIncidentRecord{
			EventID:       e.ID,
			SourceEventID: opaqueSrc,
			Resolved:      resolved,
			UpdatedAt:     now,
		}
		in.pruneLocked(now)
		snapshotCopy := in.cloneStateLocked()
		in.mu.Unlock()
		if perr := in.saveRuntimeSnapshot(ctx, snapshotCopy, now); perr != nil {
			return true, res.Inserted, "", perr
		}
	}
	return true, res.Inserted, "", nil
}

func (in *Ingestor) isStaleIdleEvent(ctx context.Context, e event.Event, observed time.Time) bool {
	key := string(e.Channel) + ":" + e.ThreadID
	in.mu.RLock()
	resetAt, hasReset := in.state.ThreadResetAt[key]
	in.mu.RUnlock()
	if hasReset && !observed.After(resetAt) {
		return true
	}
	if in.snapshots == nil {
		return false
	}
	snap, err := in.snapshots.GetSnapshot(ctx, idleSnapshotKey(e.Channel, e.ThreadID))
	if err != nil {
		return false
	}
	var st channelIdleSnapshot
	if uerr := json.Unmarshal(snap.StateJSON, &st); uerr != nil {
		return false
	}
	if !st.LastInteractionAt.IsZero() {
		if st.LastInteractionAt.After(observed) {
			return true
		}
		if e.Delta > 0 && observed.Sub(st.LastInteractionAt) < time.Duration(e.Delta)*time.Hour {
			return true
		}
	}
	if evEpoch, ok := parseIdleEventInteractionUnix(e.DedupeKey); ok && evEpoch < st.LastInteractionAt.Unix() {
		return true
	}
	return false
}

// parseIdleEventInteractionUnix 解析 env:idle:<ch>:<thread>:<unix>:<m>h 中的互动时间戳。
func parseIdleEventInteractionUnix(dedupeKey string) (int64, bool) {
	if !strings.HasPrefix(dedupeKey, SnapshotPrefixChannelIdle) {
		return 0, false
	}
	parts := strings.Split(dedupeKey, ":")
	if len(parts) < 5 {
		return 0, false
	}
	ts, err := strconv.ParseInt(parts[len(parts)-2], 10, 64)
	if err != nil || ts <= 0 {
		return 0, false
	}
	return ts, true
}

func (in *Ingestor) updateRuntimeContext(ctx context.Context, e event.Event, now time.Time) (bool, error) {
	observed := e.OccurredAt
	if observed.IsZero() {
		observed = now
	} else {
		observed = observed.UTC()
	}

	if e.Kind == event.KindEnvChannelIdleMilestone && in.isStaleIdleEvent(ctx, e, observed) {
		return false, nil
	}

	in.mu.Lock()
	if in.state.ThreadIdle == nil {
		in.state.ThreadIdle = make(map[string]runtimeIdleEntry)
	}
	if in.state.ThreadResetAt == nil {
		in.state.ThreadResetAt = make(map[string]time.Time)
	}
	if in.state.ChannelIncidents == nil {
		in.state.ChannelIncidents = make(map[string]channelIncidentRecord)
	}

	local := observed.In(in.loc)
	switch e.Kind {
	case event.KindEnvTimeSegmentChanged:
		in.state.LocalDate = local.Format("2006-01-02")
		in.state.TimeSegmentKey = event.TimeSegmentName(e.Delta)
		in.state.TimeSegment = event.TimeSegmentLabel(e.Delta)
		in.state.TimeZone = in.opts.TimeZone
	case event.KindEnvNewDayStarted:
		in.state.LocalDate = local.Format("2006-01-02")
		in.state.TimeZone = in.opts.TimeZone
	case event.KindEnvChannelIdleMilestone:
		key := string(e.Channel) + ":" + e.ThreadID
		if resetAt, ok := in.state.ThreadResetAt[key]; ok && !observed.After(resetAt) {
			in.mu.Unlock()
			return false, nil
		}
		if prev, ok := in.state.ThreadIdle[key]; ok && prev.Hours > e.Delta && !observed.After(prev.ObservedAt.Add(time.Minute)) {
			in.mu.Unlock()
			return false, nil
		}
		in.state.ThreadIdle[key] = runtimeIdleEntry{
			Channel:    e.Channel,
			ThreadID:   e.ThreadID,
			Hours:      e.Delta,
			Summary:    e.PublicSummary,
			ObservedAt: observed,
		}
	default:
		if e.Kind == event.KindSystemChannelDisconnected && e.CoalesceKey != "" {
			if inc, ok := in.state.ChannelIncidents[e.CoalesceKey]; ok && inc.Resolved {
				in.mu.Unlock()
				return false, nil
			}
		}
		noteScope := event.ScopePublic
		if e.Severity >= 3 || e.Kind == event.KindAccountRiskControlTriggered || e.Kind == event.KindAccountAuthExpired {
			noteScope = event.ScopeSystem
		}
		note := self.RuntimeSelfNote{
			EventID:    e.ID,
			Domain:     e.Domain,
			Kind:       e.Kind,
			Scope:      noteScope,
			Severity:   e.Severity,
			Summary:    e.PublicSummary,
			ObservedAt: observed,
		}
		// 若通道恢复命中同一断连周期的旧断连提示，原地替换为最新恢复提示。
		replaceTargetID := ""
		if e.Kind == event.KindSystemChannelReconnected && e.CoalesceKey != "" {
			if inc, ok := in.state.ChannelIncidents[e.CoalesceKey]; ok && !inc.Resolved {
				replaceTargetID = inc.EventID
			}
		}
		replaced := false
		for i := range in.state.Notes {
			if in.state.Notes[i].EventID == note.EventID || (replaceTargetID != "" && in.state.Notes[i].EventID == replaceTargetID) {
				in.state.Notes[i] = note
				replaced = true
				break
			}
		}
		if !replaced {
			in.state.Notes = append(in.state.Notes, note)
		}
	}
	in.pruneLocked(now)
	snapshotCopy := in.cloneStateLocked()
	in.mu.Unlock()

	if err := in.saveRuntimeSnapshot(ctx, snapshotCopy, now); err != nil {
		return false, err
	}
	return true, nil
}

func (in *Ingestor) saveRuntimeSnapshot(ctx context.Context, snapshotCopy runtimeContextState, now time.Time) error {
	if in.snapshots == nil {
		return nil
	}
	payload, err := json.Marshal(snapshotCopy)
	if err != nil {
		return err
	}
	_, err = in.snapshots.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   SnapshotKeyRuntimeContext,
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

// HasThreadIdle 判断内存中是否存在指定线程的静默提示。
func (in *Ingestor) HasThreadIdle(ch event.Channel, threadID string) bool {
	key := string(ch) + ":" + strings.TrimSpace(threadID)
	in.mu.RLock()
	_, ok := in.state.ThreadIdle[key]
	in.mu.RUnlock()
	return ok
}

// ClearThreadIdle 清除内存中的线程静默提示并持久化重置时间戳，防止进程重启 Warm 或迟到旧事件复燃。
func (in *Ingestor) ClearThreadIdle(ctx context.Context, ch event.Channel, threadID string, resetAt time.Time) error {
	threadID = strings.TrimSpace(threadID)
	if !ch.Valid() || threadID == "" {
		return nil
	}
	now := in.opts.Now().UTC()
	if resetAt.IsZero() {
		resetAt = now
	} else {
		resetAt = resetAt.UTC()
	}
	key := string(ch) + ":" + threadID

	in.mu.Lock()
	if in.state.ThreadResetAt == nil {
		in.state.ThreadResetAt = make(map[string]time.Time)
	}
	if prev, ok := in.state.ThreadResetAt[key]; !ok || resetAt.After(prev) {
		in.state.ThreadResetAt[key] = resetAt
	}
	delete(in.state.ThreadIdle, key)
	in.pruneLocked(now)
	snapshotCopy := in.cloneStateLocked()
	in.mu.Unlock()

	return in.saveRuntimeSnapshot(ctx, snapshotCopy, now)
}

func (in *Ingestor) pruneLocked(now time.Time) {
	cutoff := now.Add(-in.opts.RuntimeContextWindow)
	kept := make([]self.RuntimeSelfNote, 0, len(in.state.Notes))
	for _, n := range in.state.Notes {
		if n.ObservedAt.Before(cutoff) {
			continue
		}
		kept = append(kept, n)
	}
	maxKeep := max(in.opts.RuntimeMaxNotes*2, 10)
	if len(kept) > maxKeep {
		kept = kept[len(kept)-maxKeep:]
	}
	in.state.Notes = kept
	for k, v := range in.state.ThreadIdle {
		if v.ObservedAt.Before(cutoff) {
			delete(in.state.ThreadIdle, k)
		}
	}
	incCutoff := now.Add(-incidentRetentionWindow)
	for k, v := range in.state.ChannelIncidents {
		// 仅对已恢复（Resolved == true）的断连周期应用 7 天 TTL；未恢复周期保留至完成合并。
		if v.Resolved && !v.UpdatedAt.IsZero() && v.UpdatedAt.Before(incCutoff) {
			delete(in.state.ChannelIncidents, k)
		}
	}
	resetCutoff := now.Add(-incidentRetentionWindow)
	for k, ts := range in.state.ThreadResetAt {
		if ts.Before(resetCutoff) {
			delete(in.state.ThreadResetAt, k)
		}
	}
}

func (in *Ingestor) cloneStateLocked() runtimeContextState {
	out := in.state
	out.Notes = append([]self.RuntimeSelfNote(nil), in.state.Notes...)
	out.ThreadIdle = make(map[string]runtimeIdleEntry, len(in.state.ThreadIdle))
	for k, v := range in.state.ThreadIdle {
		out.ThreadIdle[k] = v
	}
	out.ThreadResetAt = make(map[string]time.Time, len(in.state.ThreadResetAt))
	for k, v := range in.state.ThreadResetAt {
		out.ThreadResetAt[k] = v
	}
	out.ChannelIncidents = make(map[string]channelIncidentRecord, len(in.state.ChannelIncidents))
	for k, v := range in.state.ChannelIncidents {
		out.ChannelIncidents[k] = v
	}
	return out
}

// RecordThreadInteraction 记录同作用域最新与上一次互动时间（含匿名化 actor 哈希），
// 防止当前新到达消息在编译上下文前覆写掉上一次互动时间，同时严格不存原始 PII。
func (in *Ingestor) RecordThreadInteraction(ch event.Channel, threadID string, st channelIdleSnapshot, actorID string, at time.Time) {
	threadID = strings.TrimSpace(threadID)
	if !ch.Valid() || threadID == "" || at.IsZero() {
		return
	}
	key := string(ch) + ":" + threadID
	actorHash := opaqueActorHash(actorID)

	in.mu.Lock()
	defer in.mu.Unlock()
	if in.threadActivity == nil {
		in.threadActivity = make(map[string]runtimeActivityEntry)
	}
	if in.actorActivity == nil {
		in.actorActivity = make(map[string]runtimeActivityEntry)
	}
	in.threadActivity[key] = runtimeActivityEntry{
		LastAt:        st.LastInteractionAt,
		PrevAt:        st.PrevInteractionAt,
		LastActorHash: st.LastActorHash,
		PrevActorHash: st.PrevActorHash,
	}
	if actorHash != "" {
		aKey := key + "|" + actorHash
		cur := in.actorActivity[aKey]
		if !cur.LastAt.After(at) {
			prevAt := cur.PrevAt
			if !cur.LastAt.IsZero() && at.Sub(cur.LastAt) >= time.Minute {
				prevAt = cur.LastAt
			}
			in.actorActivity[aKey] = runtimeActivityEntry{
				LastAt:        at,
				PrevAt:        prevAt,
				LastActorHash: actorHash,
				PrevActorHash: actorHash,
			}
			if len(in.actorActivity) > maxInMemActorActivity {
				in.pruneActorActivityLocked()
			}
		}
	}
}

func (in *Ingestor) pruneActorActivityLocked() {
	var oldestKey string
	var oldestAt time.Time
	for k, v := range in.actorActivity {
		if oldestKey == "" || v.LastAt.Before(oldestAt) {
			oldestKey = k
			oldestAt = v.LastAt
		}
	}
	if oldestKey != "" {
		delete(in.actorActivity, oldestKey)
	}
}

func selectPriorInteraction(entry runtimeActivityEntry, now time.Time) (time.Time, string) {
	if !entry.LastAt.IsZero() && now.Sub(entry.LastAt) >= time.Minute {
		return entry.LastAt, entry.LastActorHash
	}
	if !entry.PrevAt.IsZero() && entry.PrevAt.Before(now) {
		return entry.PrevAt, entry.PrevActorHash
	}
	return time.Time{}, ""
}

// RuntimeView 返回经受众与 24h 时间窗裁剪的运行时自身/时间上下文，严格保证零跨线程静默泄露、零跨人/私聊泄露与零 owner 告警泄露。
func (in *Ingestor) RuntimeView(_ context.Context, q self.RuntimePerceptionQuery) self.RuntimePerceptionView {
	now := q.Now
	if now.IsZero() {
		now = in.opts.Now().UTC()
	} else {
		now = now.UTC()
	}
	cutoff := now.Add(-in.opts.RuntimeContextWindow)
	local := now.In(in.loc)
	segKey, segCode := SegmentForLocalTime(local)

	in.mu.RLock()
	defer in.mu.RUnlock()

	tz := in.state.TimeZone
	if tz == "" {
		tz = in.opts.TimeZone
	}
	view := self.RuntimePerceptionView{
		LocalDate:      local.Format("2006-01-02"),
		LocalTime:      local.Format("15:04"),
		TimeSegmentKey: segKey,
		TimeSegment:    event.TimeSegmentLabel(segCode),
		TimeZone:       tz,
	}

	threadID := strings.TrimSpace(q.ThreadID)
	if q.Channel.Valid() && threadID != "" {
		// 私聊查询仅允许 DM/QQ；DM 通道按私聊严格同人隔离（兼容既有未显式置 Private=true 的 DM 查询）。
		allowThread := !q.Private || q.Channel == event.ChannelDM || q.Channel == event.ChannelQQ
		isPrivate := q.Private || q.Channel == event.ChannelDM
		if allowThread {
			key := string(q.Channel) + ":" + threadID
			if entry, ok := in.state.ThreadIdle[key]; ok && !entry.ObservedAt.Before(cutoff) {
				if resetAt, hasReset := in.state.ThreadResetAt[key]; !hasReset || entry.ObservedAt.After(resetAt) {
					view.ThreadIdleNote = entry.Summary
				}
			}
			qHash := opaqueActorHash(q.ActorID)
			if qHash != "" {
				if aEntry, ok := in.actorActivity[key+"|"+qHash]; ok {
					if at, _ := selectPriorInteraction(aEntry, now); !at.IsZero() {
						view.LastInteractionAt = at
						view.LastInteractionSameActor = true
					}
				}
			}
			if view.LastInteractionAt.IsZero() {
				if tEntry, ok := in.threadActivity[key]; ok {
					if at, actorHash := selectPriorInteraction(tEntry, now); !at.IsZero() {
						if isPrivate {
							// 私聊严格同人隔离：若已知历史互动者哈希且与当前请求者不符，绝不返回。
							if qHash == "" || actorHash == "" || actorHash == qHash {
								view.LastInteractionAt = at
								view.LastInteractionSameActor = true
							}
						} else {
							view.LastInteractionAt = at
							view.LastInteractionSameActor = qHash != "" && actorHash == qHash
						}
					}
				}
			}
		}
	}

	notes := make([]self.RuntimeSelfNote, 0, in.opts.RuntimeMaxNotes)
	for i := len(in.state.Notes) - 1; i >= 0 && len(notes) < in.opts.RuntimeMaxNotes; i-- {
		n := in.state.Notes[i]
		if n.ObservedAt.Before(cutoff) {
			continue
		}
		if n.Scope == event.ScopeSystem && !q.AllowOwnerSystem {
			continue
		}
		notes = append(notes, n)
	}
	// 按时间正序呈现给模型
	for i, j := 0, len(notes)-1; i < j; i, j = i+1, j-1 {
		notes[i], notes[j] = notes[j], notes[i]
	}
	view.RecentSelf = notes
	return view
}

func normalizeOpaqueSourceID(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) > 0 && len(raw) <= 128 && isOpaqueID(raw) {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	return "self-" + hex.EncodeToString(sum[:16])
}

func isOpaqueID(s string) bool {
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune(":._-", r)
		if !ok {
			return false
		}
	}
	return true
}
