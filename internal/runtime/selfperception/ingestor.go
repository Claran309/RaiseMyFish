package selfperception

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

type runtimeContextState struct {
	LocalDate      string                      `json:"local_date,omitempty"`
	TimeSegmentKey string                      `json:"time_segment_key,omitempty"`
	TimeSegment    string                      `json:"time_segment,omitempty"`
	TimeZone       string                      `json:"timezone,omitempty"`
	Notes          []self.RuntimeSelfNote      `json:"notes,omitempty"`
	ThreadIdle     map[string]runtimeIdleEntry `json:"thread_idle,omitempty"`
}

// Ingestor 是 V4-M3.5 的 SelfExperienceIngestor：
// 1. 仅消费 event_outbox 中 Domain IN ('system','account','environment') 的独立游标，绝不干扰 silence.Gate 与 conversation；
// 2. 强制经过 M3 Sanitized Projector 与敏感模式二次校验；
// 3. 执行 Write Filter（防记忆膨胀），仅高价值跃迁幂等写入 cog_experience；
// 4. 维护最近 24h 精简脱敏运行时自身/时间状态，专供 Tier 2 动态上下文注入。
type Ingestor struct {
	queue       event.SelfQueue
	events      event.Log
	snapshots   self.StateSnapshotStore
	experiences cognition.ExperienceService
	opts        Options
	loc         *time.Location

	mu    sync.RWMutex
	state runtimeContextState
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
			TimeZone:   opts.TimeZone,
			ThreadIdle: make(map[string]runtimeIdleEntry),
		},
	}, nil
}

// Warm 从持久化快照恢复最近 24h 运行时自身与时间上下文（跨重启连续性）。
func (in *Ingestor) Warm(ctx context.Context) error {
	if in.snapshots == nil {
		return nil
	}
	now := in.opts.Now().UTC()
	in.mu.Lock()
	defer in.mu.Unlock()

	if snap, err := in.snapshots.GetSnapshot(ctx, SnapshotKeyRuntimeContext); err == nil {
		var loaded runtimeContextState
		if uerr := json.Unmarshal(snap.StateJSON, &loaded); uerr == nil {
			if loaded.ThreadIdle == nil {
				loaded.ThreadIdle = make(map[string]runtimeIdleEntry)
			}
			in.state = loaded
		}
	} else if !errors.Is(err, self.ErrNotFound) {
		return err
	}

	if snap, err := in.snapshots.GetSnapshot(ctx, SnapshotKeyTimeLastSegment); err == nil {
		var ts timeSegmentSnapshot
		if uerr := json.Unmarshal(snap.StateJSON, &ts); uerr == nil && ts.Segment != "" {
			in.state.LocalDate = ts.Date
			in.state.TimeSegmentKey = ts.Segment
			in.state.TimeSegment = event.TimeSegmentLabel(event.TimeSegmentCode(ts.Segment))
			if ts.TimeZone != "" {
				in.state.TimeZone = ts.TimeZone
			}
		}
	} else if !errors.Is(err, self.ErrNotFound) {
		return err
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
	if err := in.updateRuntimeContext(ctx, e, now); err != nil {
		return out, err
	}
	out.UpdatedRuntime = true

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

	inserted, err := in.persistExperience(ctx, e)
	if err != nil {
		return out, err
	}
	out.PersistedExperience = true
	out.ExperienceInserted = inserted
	return out, nil
}

// ShouldPersistExperience 判定事件是否通过 M3.5 Write Filter 准入 cog_experience。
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

func (in *Ingestor) persistExperience(ctx context.Context, e event.Event) (bool, error) {
	sourceID := e.ID
	sourceSeq := e.Seq
	if sourceSeq <= 0 {
		if in.events == nil {
			return false, errors.New("写入 cog_experience 缺少正整数 source_seq 与事件日志")
		}
		res, err := in.events.Append(ctx, e)
		if err != nil {
			return false, fmt.Errorf("补录自身感知事件日志失败: %w", err)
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
		return false, fmt.Errorf("沉淀自身感知经历失败: %w", err)
	}
	return res.Inserted, nil
}

func (in *Ingestor) updateRuntimeContext(ctx context.Context, e event.Event, now time.Time) error {
	observed := e.OccurredAt
	if observed.IsZero() {
		observed = now
	} else {
		observed = observed.UTC()
	}

	in.mu.Lock()
	if in.state.ThreadIdle == nil {
		in.state.ThreadIdle = make(map[string]runtimeIdleEntry)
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
		in.state.ThreadIdle[key] = runtimeIdleEntry{
			Channel:    e.Channel,
			ThreadID:   e.ThreadID,
			Hours:      e.Delta,
			Summary:    e.PublicSummary,
			ObservedAt: observed,
		}
	default:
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
		// 按 EventID 幂等去重更新，防止重放膨胀。
		replaced := false
		for i := range in.state.Notes {
			if in.state.Notes[i].EventID == note.EventID {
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

func (in *Ingestor) ClearThreadIdle(ch event.Channel, threadID string) {
	key := string(ch) + ":" + strings.TrimSpace(threadID)
	in.mu.Lock()
	delete(in.state.ThreadIdle, key)
	in.mu.Unlock()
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
}

func (in *Ingestor) cloneStateLocked() runtimeContextState {
	out := in.state
	out.Notes = append([]self.RuntimeSelfNote(nil), in.state.Notes...)
	out.ThreadIdle = make(map[string]runtimeIdleEntry, len(in.state.ThreadIdle))
	for k, v := range in.state.ThreadIdle {
		out.ThreadIdle[k] = v
	}
	return out
}

// RuntimeView 返回经受众与 24h 时间窗裁剪的运行时自身/时间上下文，严格保证零跨线程静默泄露、零 owner 告警泄露。
func (in *Ingestor) RuntimeView(_ context.Context, q self.RuntimePerceptionQuery) self.RuntimePerceptionView {
	now := q.Now
	if now.IsZero() {
		now = in.opts.Now().UTC()
	} else {
		now = now.UTC()
	}
	cutoff := now.Add(-in.opts.RuntimeContextWindow)
	local := now.In(in.loc)

	in.mu.RLock()
	defer in.mu.RUnlock()

	view := self.RuntimePerceptionView{
		LocalDate:      in.state.LocalDate,
		TimeSegmentKey: in.state.TimeSegmentKey,
		TimeSegment:    in.state.TimeSegment,
		TimeZone:       in.state.TimeZone,
	}
	if view.LocalDate == "" || view.TimeSegmentKey == "" {
		segKey, segCode := SegmentForLocalTime(local)
		view.LocalDate = local.Format("2006-01-02")
		view.TimeSegmentKey = segKey
		view.TimeSegment = event.TimeSegmentLabel(segCode)
		view.TimeZone = in.opts.TimeZone
	}

	if q.Channel.Valid() && strings.TrimSpace(q.ThreadID) != "" {
		key := string(q.Channel) + ":" + strings.TrimSpace(q.ThreadID)
		if entry, ok := in.state.ThreadIdle[key]; ok && !entry.ObservedAt.Before(cutoff) {
			view.ThreadIdleNote = entry.Summary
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
