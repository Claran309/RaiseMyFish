package sandboxmock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/world"
)

// 编译期契约校验：只读反证世界实现 ExperienceWorld / WorldSession / Checkpointable，
// 刻意不实现 SafeParkable，用于证明抢占路径可按可选接口正交分支，无需给只读世界强加冗余方法。
var (
	_ world.ExperienceWorld = (*ReadOnlyFeedWorld)(nil)
	_ world.WorldSession    = (*ReadOnlyFeedSession)(nil)
	_ world.Checkpointable  = (*ReadOnlyFeedSession)(nil)
)

// FeedItem 描述测试只读信息流中的单条内容。
type FeedItem struct {
	ID           string
	URI          string
	Title        string
	Summary      string
	FullText     string
	MetadataOnly bool
	StatusCode   int
}

// ReadOnlyFeedWorld 是用于双世界契约反证的只读内存信息流世界（模拟 media_watch 契约形态）。
type ReadOnlyFeedWorld struct {
	mu       sync.Mutex
	worldID  string
	items    []FeedItem
	degraded bool
	nowFn    func() time.Time
}

type readOnlyCheckpoint struct {
	SeenIDs  []string                          `json:"seen_ids"`
	StepSeq  int                               `json:"step_seq"`
	Executed map[string]world.WorldObservation `json:"executed"`
}

// NewReadOnlyFeedWorld 构造确定性内存只读信息流世界。
func NewReadOnlyFeedWorld(worldID string, items []FeedItem, degraded bool, nowFn func() time.Time) *ReadOnlyFeedWorld {
	if worldID == "" {
		worldID = "readonly_feed_counterproof"
	}
	if nowFn == nil {
		base := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)
		var ticks int64
		nowFn = func() time.Time {
			ticks++
			return base.Add(time.Duration(ticks) * time.Second)
		}
	}
	return &ReadOnlyFeedWorld{
		worldID:  worldID,
		items:    slices.Clone(items),
		degraded: degraded,
		nowFn:    nowFn,
	}
}

// Descriptor 返回只读信息流世界的静态描述。
func (w *ReadOnlyFeedWorld) Descriptor() world.WorldDescriptor {
	return world.WorldDescriptor{
		ID:             w.worldID,
		Kind:           world.KindReadOnlyFeed,
		ReadOnly:       true,
		DefaultStepTTL: world.DefaultStepTTL,
		SupportsResume: true,
	}
}

// ProbeDelta 零 LLM 探测未读条目变化度。
func (w *ReadOnlyFeedWorld) ProbeDelta(ctx context.Context, ownerPersonID string, _ []string) (world.WorldDeltaProbe, error) {
	if err := ctx.Err(); err != nil {
		return world.WorldDeltaProbe{}, err
	}
	if strings.TrimSpace(ownerPersonID) == "" {
		return world.WorldDeltaProbe{}, errors.New("sandboxmock: ownerPersonID 不能为空")
	}
	w.mu.Lock()
	degraded := w.degraded
	itemCount := len(w.items)
	now := w.nowFn()
	w.mu.Unlock()

	if degraded || itemCount == 0 {
		return world.WorldDeltaProbe{
			FreshnessScore: 0,
			ProbedAt:       now,
			Degraded:       degraded,
		}, nil
	}
	return world.WorldDeltaProbe{
		FreshnessScore: 0.75,
		CandidateHints: []string{"tech_article", "hardware_notes"},
		ProbedAt:       now,
		Degraded:       false,
	}, nil
}

// OpenSession 打开或从断点恢复只读信息流会话。
func (w *ReadOnlyFeedWorld) OpenSession(ctx context.Context, req world.OpenSessionRequest) (world.WorldSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.OwnerPersonID) == "" || strings.TrimSpace(req.SessionID) == "" {
		return nil, errors.New("sandboxmock: ownerPersonID 与 sessionID 均不能为空")
	}
	cp := readOnlyCheckpoint{
		Executed: make(map[string]world.WorldObservation),
	}
	if len(req.Checkpoint) > 0 {
		if err := json.Unmarshal(req.Checkpoint, &cp); err != nil {
			return nil, fmt.Errorf("%w: 解析只读世界断点失败: %w", world.ErrInvalidCheckpoint, err)
		}
		if cp.Executed == nil {
			cp.Executed = make(map[string]world.WorldObservation)
		}
	}
	seen := make(map[string]bool, len(cp.SeenIDs))
	for _, id := range cp.SeenIDs {
		seen[id] = true
	}
	return &ReadOnlyFeedSession{
		world:     w,
		sessionID: req.SessionID,
		seen:      seen,
		stepSeq:   cp.StepSeq,
		executed:  cp.Executed,
	}, nil
}

// ReadOnlyFeedSession 仅实现 WorldSession 与 Checkpointable（不实现 SafeParkable）。
type ReadOnlyFeedSession struct {
	mu         sync.Mutex
	world      *ReadOnlyFeedWorld
	sessionID  string
	seen       map[string]bool
	stepSeq    int
	executed   map[string]world.WorldObservation
	terminated bool
	closed     bool
}

// Observe 返回当前未读条目摘要与全部为 SideEffectNone / Interruptible=true 的可供性。
func (s *ReadOnlyFeedSession) Observe(ctx context.Context) (world.WorldSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return world.WorldSnapshot{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return world.WorldSnapshot{}, world.ErrSessionClosed
	}

	now := s.nextTime()
	unread := s.unreadItemsLocked()
	entities := []world.ObservedFact{
		{Key: "unread_count", Value: strconv.Itoa(len(unread)), TrustLevel: world.TrustHarnessVerified},
		{Key: "seen_count", Value: strconv.Itoa(len(s.seen)), TrustLevel: world.TrustHarnessVerified},
	}

	var affs []world.Affordance
	if !s.terminated {
		for _, item := range unread {
			affs = append(affs, world.Affordance{
				ID:            "inspect_item:" + item.ID,
				Verb:          world.VerbInspectDetail,
				Summary:       "只读查看条目详情 " + item.ID,
				SideEffect:    world.SideEffectNone,
				EstCostUnits:  1,
				Interruptible: true,
			})
		}
		affs = append(affs, world.Affordance{
			ID:            "leave_world",
			Verb:          world.VerbLeaveWorld,
			Summary:       "结束只读浏览",
			SideEffect:    world.SideEffectNone,
			EstCostUnits:  0,
			Interruptible: true,
		})
	}

	return world.WorldSnapshot{
		WorldID:       s.world.worldID,
		CapturedAt:    now,
		CursorSummary: fmt.Sprintf("seen=%d unread=%d", len(s.seen), len(unread)),
		Entities:      entities,
		Affordances:   affs,
	}, nil
}

// Act 执行只读浏览动作，支持 metadata_only 降级、幂等防重与自然结束。
func (s *ReadOnlyFeedSession) Act(ctx context.Context, action world.WorldAction) (world.WorldObservation, error) {
	if err := ctx.Err(); err != nil {
		return world.WorldObservation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return world.WorldObservation{}, world.ErrSessionClosed
	}
	if strings.TrimSpace(action.IdempotencyKey) == "" {
		return world.WorldObservation{}, fmt.Errorf("%w: idempotency_key 不能为空", world.ErrInvalidAction)
	}
	if prev, ok := s.executed[action.IdempotencyKey]; ok {
		return cloneObservation(prev), nil
	}

	now := s.nextTime()
	if action.AffordanceID == "leave_world" && action.Verb == world.VerbLeaveWorld && !s.terminated {
		s.stepSeq++
		s.terminated = true
		obs := s.finishObsLocked(action, now, "feed://"+s.world.worldID+"/leave", world.OutcomeOK, world.FidelityStateDelta, []world.ObservedFact{
			{Key: "leave_reason", Value: "voluntary_exit", TrustLevel: world.TrustHarnessVerified},
		}, true)
		s.executed[action.IdempotencyKey] = cloneObservation(obs)
		return obs, nil
	}

	if s.terminated || !strings.HasPrefix(action.AffordanceID, "inspect_item:") || action.Verb != world.VerbInspectDetail {
		return s.finishObsLocked(action, now, "feed://"+s.world.worldID+"/rejected", world.OutcomeRejected, world.FidelityStateDelta, []world.ObservedFact{
			{Key: "reason", Value: "affordance_unavailable", TrustLevel: world.TrustHarnessVerified},
		}, s.terminated), nil
	}

	itemID := strings.TrimPrefix(action.AffordanceID, "inspect_item:")
	var target *FeedItem
	for i := range s.world.items {
		if s.world.items[i].ID == itemID && !s.seen[itemID] {
			target = &s.world.items[i]
			break
		}
	}
	if target == nil {
		return s.finishObsLocked(action, now, "feed://"+s.world.worldID+"/missing", world.OutcomeRejected, world.FidelityStateDelta, []world.ObservedFact{
			{Key: "reason", Value: "item_already_seen_or_missing", TrustLevel: world.TrustHarnessVerified},
		}, false), nil
	}

	s.seen[target.ID] = true
	s.stepSeq++
	statusCode := target.StatusCode
	if statusCode == 0 {
		statusCode = 200
	}

	outcome := world.OutcomeOK
	fidelity := world.FidelityFullText
	facts := []world.ObservedFact{
		{Key: "item_id", Value: target.ID, TrustLevel: world.TrustHarnessVerified},
		{Key: "status_code", Value: strconv.Itoa(statusCode), TrustLevel: world.TrustHarnessVerified},
		{Key: "title", Value: target.Title, TrustLevel: world.TrustUntrustedExternal},
		{Key: "summary", Value: target.Summary, TrustLevel: world.TrustUntrustedExternal},
	}
	if target.MetadataOnly {
		outcome = world.OutcomePartialDegraded
		fidelity = world.FidelityMetadataOnly
		facts = append(facts, world.ObservedFact{
			Key:        "degrade_reason",
			Value:      "metadata_only_no_full_body",
			TrustLevel: world.TrustHarnessVerified,
		})
	} else {
		facts = append(facts, world.ObservedFact{
			Key:        "body",
			Value:      target.FullText,
			TrustLevel: world.TrustUntrustedExternal,
		})
	}

	if len(s.unreadItemsLocked()) == 0 {
		s.terminated = true
	}

	obs := s.finishObsLocked(action, now, target.URI, outcome, fidelity, facts, s.terminated)
	s.executed[action.IdempotencyKey] = cloneObservation(obs)
	return obs, nil
}

// SaveCheckpoint 保存已阅条目游标，恢复后不再重复浏览已阅内容。
func (s *ReadOnlyFeedSession) SaveCheckpoint(ctx context.Context) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, world.ErrSessionClosed
	}
	seenIDs := make([]string, 0, len(s.seen))
	for id := range s.seen {
		seenIDs = append(seenIDs, id)
	}
	slices.Sort(seenIDs)
	raw, err := json.Marshal(readOnlyCheckpoint{
		SeenIDs:  seenIDs,
		StepSeq:  s.stepSeq,
		Executed: s.executed,
	})
	if err != nil {
		return nil, fmt.Errorf("sandboxmock: 序列化只读断点失败: %w", err)
	}
	return json.RawMessage(raw), nil
}

// Close 幂等关闭只读会话。
func (s *ReadOnlyFeedSession) Close(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *ReadOnlyFeedSession) unreadItemsLocked() []FeedItem {
	out := make([]FeedItem, 0, len(s.world.items))
	for _, item := range s.world.items {
		if !s.seen[item.ID] {
			out = append(out, item)
		}
	}
	return out
}

func (s *ReadOnlyFeedSession) finishObsLocked(
	action world.WorldAction,
	observedAt time.Time,
	sourceURI string,
	outcome string,
	fidelity string,
	facts []world.ObservedFact,
	terminated bool,
) world.WorldObservation {
	obs := world.WorldObservation{
		ObservationID:   fmt.Sprintf("ro_obs_%s_%d", s.sessionID, s.stepSeq),
		WorldID:         s.world.worldID,
		SourceURI:       sourceURI,
		ObservedAt:      observedAt,
		ActionEcho:      action,
		OutcomeStatus:   outcome,
		FidelityLevel:   fidelity,
		ObjectiveFacts:  facts,
		Terminated:      terminated,
		UntrustedFields: world.CollectUntrustedFields(facts),
	}
	obs.EvidenceDigest = obs.ComputeEvidenceDigest()
	return obs
}

func (s *ReadOnlyFeedSession) nextTime() time.Time {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	return s.world.nowFn()
}
