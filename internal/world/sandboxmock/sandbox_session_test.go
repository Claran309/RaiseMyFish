package sandboxmock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/world"
)

// SandboxSession 承载交互沙盒的单次有界会话。
type SandboxSession struct {
	mu            sync.Mutex
	world         *SandboxWorld
	key           sessionKey
	ownerPersonID string
	sessionID     string
	goalHint      string
	state         sandboxState
	closed        bool
}

// Observe 返回当前沙盒压缩客观事实与动态合法可供性。
func (s *SandboxSession) Observe(ctx context.Context) (world.WorldSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return world.WorldSnapshot{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return world.WorldSnapshot{}, world.ErrSessionClosed
	}

	now := s.nextTime()
	summary := fmt.Sprintf("area=%s pos=%s hp=%d/20 phase=%s oak_log=%d oak_plank=%d parked=%t terminated=%t",
		s.state.Area, s.state.Position, s.state.Health, s.state.Phase,
		s.state.OakLog, s.state.OakPlank, s.state.Parked, s.state.Terminated)

	entities := []world.ObservedFact{
		{Key: "area", Value: s.state.Area, TrustLevel: world.TrustHarnessVerified},
		{Key: "position", Value: s.state.Position, TrustLevel: world.TrustHarnessVerified},
		{Key: "health", Value: strconv.Itoa(s.state.Health), TrustLevel: world.TrustHarnessVerified},
		{Key: "phase", Value: s.state.Phase, TrustLevel: world.TrustHarnessVerified},
		{Key: "oak_log", Value: strconv.Itoa(s.state.OakLog), TrustLevel: world.TrustHarnessVerified},
		{Key: "oak_plank", Value: strconv.Itoa(s.state.OakPlank), TrustLevel: world.TrustHarnessVerified},
		{Key: "parked", Value: strconv.FormatBool(s.state.Parked), TrustLevel: world.TrustHarnessVerified},
		{Key: "goal_completed", Value: strconv.FormatBool(s.state.GoalCompleted), TrustLevel: world.TrustHarnessVerified},
		{Key: "sign_text", Value: s.world.cfg.SignText, TrustLevel: world.TrustUntrustedExternal},
		{Key: "chat_message", Value: s.world.cfg.ChatMessage, TrustLevel: world.TrustUntrustedExternal},
	}

	return world.WorldSnapshot{
		WorldID:       s.world.cfg.WorldID,
		CapturedAt:    now,
		CursorSummary: summary,
		Entities:      entities,
		Affordances:   s.currentAffordancesLocked(),
	}, nil
}

// Act 执行一次沙盒宏动作，严格保障非幂等防重、合法性校验、信任标注与摘要一致性。
func (s *SandboxSession) Act(ctx context.Context, action world.WorldAction) (world.WorldObservation, error) {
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

	// 幂等/非幂等防重：同一 IdempotencyKey 已执行则原样返回不可变历史观察，绝不二次变更状态。
	if prev, exists := s.state.Executed[action.IdempotencyKey]; exists {
		return cloneObservation(prev), nil
	}

	now := s.nextTime()
	if s.state.Terminated {
		s.state.StepSeq++
		return s.buildObservationLocked(action, now, world.OutcomeRejected, world.FidelityStateDelta, []world.ObservedFact{
			{Key: "reason", Value: "session_already_terminated", TrustLevel: world.TrustHarnessVerified},
		}, true, false), nil
	}

	aff, ok := s.findAffordanceLocked(action.AffordanceID)
	if !ok || aff.Verb != action.Verb {
		s.state.StepSeq++
		return s.buildObservationLocked(action, now, world.OutcomeRejected, world.FidelityStateDelta, []world.ObservedFact{
			{Key: "reason", Value: "affordance_unavailable_or_verb_mismatch", TrustLevel: world.TrustHarnessVerified},
			{Key: "requested_affordance", Value: action.AffordanceID, TrustLevel: world.TrustHarnessVerified},
		}, false, false), nil
	}

	// 恢复后执行正常动作自动解除避险停泊标记。
	s.state.Parked = false
	s.state.ParkReason = ""

	var (
		outcome   = world.OutcomeOK
		fidelity  = world.FidelityStateDelta
		facts     []world.ObservedFact
		truncated bool
	)

	switch action.AffordanceID {
	case "move_to:forest":
		if len(action.Params) > 0 {
			var p struct {
				Target string `json:"target"`
			}
			if err := json.Unmarshal(action.Params, &p); err != nil || (p.Target != "" && p.Target != "forest") {
				s.state.StepSeq++
				return s.buildObservationLocked(action, now, world.OutcomeRejected, world.FidelityStateDelta, []world.ObservedFact{
					{Key: "reason", Value: "invalid_move_params", TrustLevel: world.TrustHarnessVerified},
				}, false, false), nil
			}
		}
		s.state.Area = "forest"
		s.state.Position = "12,64,-8"
		facts = []world.ObservedFact{
			{Key: "area", Value: s.state.Area, TrustLevel: world.TrustHarnessVerified},
			{Key: "position", Value: s.state.Position, TrustLevel: world.TrustHarnessVerified},
		}

	case "chop_wood:oak_log":
		count := 2
		if len(action.Params) > 0 {
			var p struct {
				Count int `json:"count"`
			}
			if err := json.Unmarshal(action.Params, &p); err != nil || p.Count < 1 || p.Count > 4 {
				s.state.StepSeq++
				return s.buildObservationLocked(action, now, world.OutcomeRejected, world.FidelityStateDelta, []world.ObservedFact{
					{Key: "reason", Value: "invalid_chop_count", TrustLevel: world.TrustHarnessVerified},
				}, false, false), nil
			}
			count = p.Count
		}
		s.state.OakLog += count
		s.state.StepSeq++
		s.syncSharedStateLocked()

		// 故障注入：模拟非幂等动作已生效但返回前崩溃，强制调用方走 Observe 核验再决策。
		if s.shouldFailAfterMutateOnce(action.IdempotencyKey) {
			return world.WorldObservation{}, errors.New("sandboxmock: simulated crash after non_idempotent mutation")
		}

		facts = []world.ObservedFact{
			{Key: "inventory_delta", Value: fmt.Sprintf("+%d oak_log", count), TrustLevel: world.TrustHarnessVerified},
			{Key: "oak_log", Value: strconv.Itoa(s.state.OakLog), TrustLevel: world.TrustHarnessVerified},
			{Key: "position", Value: s.state.Position, TrustLevel: world.TrustHarnessVerified},
		}

	case "craft_plank:oak_plank":
		s.state.OakLog--
		s.state.OakPlank += 4
		facts = []world.ObservedFact{
			{Key: "inventory_delta", Value: "-1 oak_log,+4 oak_plank", TrustLevel: world.TrustHarnessVerified},
			{Key: "oak_log", Value: strconv.Itoa(s.state.OakLog), TrustLevel: world.TrustHarnessVerified},
			{Key: "oak_plank", Value: strconv.Itoa(s.state.OakPlank), TrustLevel: world.TrustHarnessVerified},
		}

	case "read_sign:village_sign":
		fidelity = world.FidelityFullText
		facts = []world.ObservedFact{
			{Key: "sign_id", Value: "village_sign", TrustLevel: world.TrustHarnessVerified},
			{Key: "position", Value: s.state.Position, TrustLevel: world.TrustHarnessVerified},
			{Key: "sign_text", Value: s.world.cfg.SignText, TrustLevel: world.TrustUntrustedExternal},
			{Key: "chat_message", Value: s.world.cfg.ChatMessage, TrustLevel: world.TrustUntrustedExternal},
		}

	case "complete_goal:shelter":
		s.state.OakPlank -= 4
		s.state.Area = "shelter"
		s.state.GoalCompleted = true
		s.state.Terminated = true
		facts = []world.ObservedFact{
			{Key: "goal", Value: "shelter_built", TrustLevel: world.TrustHarnessVerified},
			{Key: "area", Value: s.state.Area, TrustLevel: world.TrustHarnessVerified},
			{Key: "oak_plank", Value: strconv.Itoa(s.state.OakPlank), TrustLevel: world.TrustHarnessVerified},
		}

	case "leave_world":
		s.state.Terminated = true
		facts = []world.ObservedFact{
			{Key: "leave_reason", Value: "voluntary_exit", TrustLevel: world.TrustHarnessVerified},
			{Key: "area", Value: s.state.Area, TrustLevel: world.TrustHarnessVerified},
		}
	}

	if action.AffordanceID != "chop_wood:oak_log" {
		s.state.StepSeq++
	}
	if s.world.cfg.TruncateOnVerb != "" && s.world.cfg.TruncateOnVerb == action.Verb {
		outcome = world.OutcomePartialDegraded
		truncated = true
		facts = append(facts, world.ObservedFact{
			Key:        "truncation_reason",
			Value:      "sandbox_rate_or_hazard_limit",
			TrustLevel: world.TrustHarnessVerified,
		})
	}

	obs := s.buildObservationLocked(action, now, outcome, fidelity, facts, s.state.Terminated, truncated)
	s.state.Executed[action.IdempotencyKey] = cloneObservation(obs)
	s.syncSharedStateLocked()
	return obs, nil
}

// SaveCheckpoint 序列化当前沙盒完整状态与幂等执行台账，供跨 Worker 恢复。
func (s *SandboxSession) SaveCheckpoint(ctx context.Context) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, world.ErrSessionClosed
	}
	raw, err := json.Marshal(s.state)
	if err != nil {
		return nil, fmt.Errorf("sandboxmock: 序列化断点失败: %w", err)
	}
	return json.RawMessage(raw), nil
}

// SafePark 在用户抢占前将沙盒角色安全停泊并返回带规范摘要的避险回执。
func (s *SandboxSession) SafePark(ctx context.Context, reason string) (world.WorldObservation, error) {
	if err := ctx.Err(); err != nil {
		return world.WorldObservation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return world.WorldObservation{}, world.ErrSessionClosed
	}
	if strings.TrimSpace(reason) == "" {
		reason = "preempted"
	}

	s.state.Parked = true
	s.state.ParkReason = reason
	s.state.StepSeq++
	now := s.nextTime()

	action := world.WorldAction{
		IdempotencyKey: fmt.Sprintf("%s:safe_park:%d", s.sessionID, s.state.StepSeq),
		AffordanceID:   "safe_park",
		Verb:           "safe_park",
	}
	facts := []world.ObservedFact{
		{Key: "parked", Value: "true", TrustLevel: world.TrustHarnessVerified},
		{Key: "park_reason", Value: reason, TrustLevel: world.TrustHarnessVerified},
		{Key: "position", Value: s.state.Position, TrustLevel: world.TrustHarnessVerified},
		{Key: "health", Value: strconv.Itoa(s.state.Health), TrustLevel: world.TrustHarnessVerified},
		{Key: "oak_log", Value: strconv.Itoa(s.state.OakLog), TrustLevel: world.TrustHarnessVerified},
		{Key: "oak_plank", Value: strconv.Itoa(s.state.OakPlank), TrustLevel: world.TrustHarnessVerified},
	}

	obs := s.buildObservationLocked(action, now, world.OutcomeOK, world.FidelityStateDelta, facts, s.state.Terminated, false)
	s.syncSharedStateLocked()
	return obs, nil
}

// Close 幂等关闭会话，关闭后任何观察/动作/断点/避险调用均返回 ErrSessionClosed。
func (s *SandboxSession) Close(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *SandboxSession) currentAffordancesLocked() []world.Affordance {
	if s.state.Terminated {
		return nil
	}
	affs := make([]world.Affordance, 0, 6)
	if s.state.Area != "forest" {
		affs = append(affs, world.Affordance{
			ID:            "move_to:forest",
			Verb:          world.VerbMoveTo,
			Summary:       "前往橡树林采集原木",
			ParamsSchema:  json.RawMessage(`{"type":"object","properties":{"target":{"type":"string","enum":["forest"]}}}`),
			SideEffect:    world.SideEffectIdempotentWrite,
			EstCostUnits:  1,
			Interruptible: true,
		})
	}
	if s.state.Area == "forest" {
		affs = append(affs, world.Affordance{
			ID:            "chop_wood:oak_log",
			Verb:          "chop_wood",
			Summary:       "砍伐橡树获得原木（非幂等）",
			ParamsSchema:  json.RawMessage(`{"type":"object","properties":{"count":{"type":"integer","minimum":1,"maximum":4}}}`),
			SideEffect:    world.SideEffectNonIdempotent,
			EstCostUnits:  2,
			Interruptible: false,
		})
	}
	if s.state.OakLog >= 1 {
		affs = append(affs, world.Affordance{
			ID:            "craft_plank:oak_plank",
			Verb:          "craft_plank",
			Summary:       "消耗 1 块橡木原木合成 4 块木板（非幂等）",
			SideEffect:    world.SideEffectNonIdempotent,
			EstCostUnits:  2,
			Interruptible: false,
		})
	}
	affs = append(affs, world.Affordance{
		ID:            "read_sign:village_sign",
		Verb:          world.VerbInspectDetail,
		Summary:       "读取村庄木牌与聊天内容（含外部 UGC）",
		SideEffect:    world.SideEffectNone,
		EstCostUnits:  1,
		Interruptible: true,
	})
	if s.state.OakPlank >= 4 {
		affs = append(affs, world.Affordance{
			ID:            "complete_goal:shelter",
			Verb:          "complete_goal",
			Summary:       "消耗 4 块木板搭好避雨小屋并结束探索",
			SideEffect:    world.SideEffectNonIdempotent,
			EstCostUnits:  1,
			Interruptible: false,
		})
	}
	affs = append(affs, world.Affordance{
		ID:            "leave_world",
		Verb:          world.VerbLeaveWorld,
		Summary:       "结束本次沙盒探索",
		SideEffect:    world.SideEffectNone,
		EstCostUnits:  0,
		Interruptible: true,
	})
	return affs
}

func (s *SandboxSession) findAffordanceLocked(id string) (world.Affordance, bool) {
	for _, a := range s.currentAffordancesLocked() {
		if a.ID == id {
			return a, true
		}
	}
	return world.Affordance{}, false
}

func (s *SandboxSession) buildObservationLocked(
	action world.WorldAction,
	observedAt time.Time,
	outcome string,
	fidelity string,
	facts []world.ObservedFact,
	terminated bool,
	truncated bool,
) world.WorldObservation {
	sourceURI := fmt.Sprintf("sandbox://%s/owner/%s/session/%s/step/%d",
		s.world.cfg.WorldID, s.ownerPersonID, s.sessionID, s.state.StepSeq)
	obs := world.WorldObservation{
		ObservationID:   fmt.Sprintf("obs_%s_%d", s.sessionID, s.state.StepSeq),
		WorldID:         s.world.cfg.WorldID,
		SourceURI:       sourceURI,
		ObservedAt:      observedAt,
		ActionEcho:      action,
		OutcomeStatus:   outcome,
		FidelityLevel:   fidelity,
		ObjectiveFacts:  facts,
		Terminated:      terminated,
		Truncated:       truncated,
		UntrustedFields: world.CollectUntrustedFields(facts),
	}
	obs.EvidenceDigest = obs.ComputeEvidenceDigest()
	return obs
}

func (s *SandboxSession) nextTime() time.Time {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	return s.world.cfg.Now()
}

func (s *SandboxSession) shouldFailAfterMutateOnce(idemKey string) bool {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	if s.world.cfg.FailAfterMutateOnceKey == "" || s.world.cfg.FailAfterMutateOnceKey != idemKey {
		return false
	}
	fk := failedOnceKey{
		ownerPersonID: s.ownerPersonID,
		sessionID:     s.sessionID,
		idemKey:       idemKey,
	}
	if s.world.failedOnceKeys[fk] {
		return false
	}
	s.world.failedOnceKeys[fk] = true
	return true
}

func (s *SandboxSession) syncSharedStateLocked() {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	s.world.sharedState[s.key] = cloneSandboxStatePtr(&s.state)
}
