package self

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"RaiseMyFish/internal/core/event"
)

// State 是有界、可衰减、事件驱动的自我状态。
type State struct {
	ID            string    `json:"id"`
	Energy        float64   `json:"energy"`
	Mood          float64   `json:"mood"`
	Arousal       float64   `json:"arousal"`
	SocialBattery float64   `json:"social_battery"`
	Engagement    float64   `json:"engagement"`
	Stress        float64   `json:"stress"`
	Boredom       float64   `json:"boredom"`
	UpdatedAt     time.Time `json:"updated_at"`
	Version       int64     `json:"version"`
}

// DefaultState 是启动时的中性状态。
func DefaultState(now time.Time) State {
	return State{ID: "self", Energy: 0.7, Mood: 0.6, Arousal: 0.4, SocialBattery: 0.7,
		Engagement: 0.5, Stress: 0.2, Boredom: 0.3, UpdatedAt: now, Version: 0}
}

// NormalizeState 限制所有值在 [0,1]。
func NormalizeState(s State) State {
	s.Energy = clamp01(s.Energy)
	s.Mood = clamp01(s.Mood)
	s.Arousal = clamp01(s.Arousal)
	s.SocialBattery = clamp01(s.SocialBattery)
	s.Engagement = clamp01(s.Engagement)
	s.Stress = clamp01(s.Stress)
	s.Boredom = clamp01(s.Boredom)
	if s.ID == "" {
		s.ID = "self"
	}
	return s
}

// Decay 按各维度的半衰期向中性值恢复。安静一段时间后，注意力先回落，社交电量再恢复。
func (s State) Decay(now time.Time, neutral State) State {
	if s.UpdatedAt.IsZero() || !now.After(s.UpdatedAt) {
		return NormalizeState(s)
	}
	elapsed := now.Sub(s.UpdatedAt)
	mix := func(current, target float64, halfLife time.Duration) float64 {
		return target + (current-target)*math.Exp2(-float64(elapsed)/float64(halfLife))
	}
	s.Energy = mix(s.Energy, neutral.Energy, 45*time.Minute)
	s.Mood = mix(s.Mood, neutral.Mood, 60*time.Minute)
	s.Arousal = mix(s.Arousal, neutral.Arousal, 7*time.Minute)
	s.SocialBattery = mix(s.SocialBattery, neutral.SocialBattery, 22*time.Minute)
	s.Engagement = mix(s.Engagement, neutral.Engagement, 10*time.Minute)
	s.Stress = mix(s.Stress, neutral.Stress, 15*time.Minute)
	s.Boredom = mix(s.Boredom, neutral.Boredom, 12*time.Minute)
	s.UpdatedAt = now
	return NormalizeState(s)
}

// At 返回当前估算值，同时保留底层最近一次状态事件的时间与版本。
func (s State) At(now time.Time) State {
	if s.ID == "" {
		return DefaultState(time.Time{})
	}
	lastEvent := s.UpdatedAt
	s = s.Decay(now, DefaultState(now))
	s.UpdatedAt = lastEvent
	return s
}

// ApplyEvent 应用新鲜、与主体相关的互动。强度随接近各自的上限或下限而减弱。
func (s State) ApplyEvent(e event.Event, now time.Time, selfID string) State {
	if !e.OccurredAt.IsZero() && (e.OccurredAt.After(now.Add(30*time.Second)) || now.Sub(e.OccurredAt) > 5*time.Minute) {
		return s
	}
	if event.HasTag(e.Tags, event.TagDMHistoryOnly) || event.HasTag(e.Tags, event.TagCommentHistoryOnly) {
		return s
	}
	if !s.UpdatedAt.IsZero() && now.Before(s.UpdatedAt) {
		now = s.UpdatedAt
	}
	next := s.Decay(now, DefaultState(now))
	switch {
	case e.Kind == event.KindActionSent && selfID != "" && e.ActorID == selfID:
		next.Energy = lower(next.Energy, 0.36, 0.035)
		next.Mood = raise(next.Mood, 0.72, 0.05)
		next.SocialBattery = lower(next.SocialBattery, 0.22, 0.085)
		next.Engagement = raise(next.Engagement, 0.87, 0.15)
		next.Boredom = lower(next.Boredom, 0.13, 0.16)
	case e.Kind == event.KindMessage && e.ActorID != "" && e.ActorID != selfID:
		if addressesSelf(e, selfID) {
			next.Arousal = raise(next.Arousal, 0.78, 0.12)
			next.Engagement = raise(next.Engagement, 0.85, 0.13)
			next.SocialBattery = lower(next.SocialBattery, 0.32, 0.035)
			next.Stress = raise(next.Stress, 0.70, 0.035)
			next.Boredom = lower(next.Boredom, 0.15, 0.12)
		} else if e.Channel == event.ChannelLive {
			next.Arousal = raise(next.Arousal, 0.50, 0.025)
			next.Engagement = raise(next.Engagement, 0.63, 0.035)
			next.Boredom = lower(next.Boredom, 0.24, 0.045)
		} else {
			return s
		}
	case e.Kind == event.KindMemberJoin && e.Channel == event.ChannelLive && e.ActorID != selfID:
		next.Arousal = raise(next.Arousal, 0.46, 0.015)
	default:
		return s
	}
	next.UpdatedAt = now
	next.Version++
	return next
}

func addressesSelf(e event.Event, selfID string) bool {
	if selfID == "" {
		return false
	}
	if e.AddresseeID == selfID {
		return true
	}
	if e.Channel == event.ChannelDM {
		receiver, _, _, valid := event.DMInboundKey(e)
		return valid && receiver == selfID && event.HasTag(e.Tags, event.TagDMReplyEligible)
	}
	if e.Channel == event.ChannelComment {
		p, ok := event.ParseCommentProvenance(e)
		return ok && p.RecvActor == selfID && (p.Feed == "reply" || p.Feed == "at")
	}
	return false
}

func raise(current, target, strength float64) float64 {
	return current + max(0, target-current)*strength
}

func lower(current, target, strength float64) float64 {
	return current - max(0, current-target)*strength
}

// ProactiveRestReason 决定是否暂缓可放弃的直播接话。点名和其他通道的回复不使用此门限。
func (s State) ProactiveRestReason() string {
	switch {
	case s.SocialBattery < 0.33:
		return "社交电量偏低"
	case s.Stress >= 0.65:
		return "压力偏高"
	case s.Energy < 0.30:
		return "能量偏低"
	default:
		return ""
	}
}

// ReplyGuidance 把极端状态转成简短的表达建议。
func (s State) ReplyGuidance() string {
	switch {
	case s.Stress >= 0.65:
		return "语气平稳，先回应对方的重点。"
	case s.Energy < 0.40 || s.SocialBattery < 0.40:
		return "表达简洁亲切，把话说完整。"
	case s.Mood >= 0.68 && s.Engagement >= 0.65:
		return "语气可以稍活泼，贴着眼前的话题。"
	default:
		return ""
	}
}

// StateStore 是单例自我状态持久化。
type StateStore interface {
	LoadState(context.Context) (State, error)
	SaveState(context.Context, State, int64) error
}

// StateService 负责加载、衰减并保存状态。
type StateService struct {
	store StateStore
	now   Clock
	mu    sync.Mutex
}

// NewStateService 构造状态服务。
func NewStateService(store StateStore, now Clock) (*StateService, error) {
	if store == nil {
		return nil, errors.New("自我状态存储不能为 nil")
	}
	if now == nil {
		now = time.Now
	}
	return &StateService{store: store, now: now}, nil
}

// Load 读取当前状态。
func (s *StateService) Load(ctx context.Context) (State, error) {
	return ReadStateAt(ctx, s.store, s.now().UTC())
}

// ReadStateAt 为注意力、模型上下文和面板提供相同的只读估算。
func ReadStateAt(ctx context.Context, store StateStore, now time.Time) (State, error) {
	state, err := store.LoadState(ctx)
	if errors.Is(err, ErrNotFound) {
		return DefaultState(time.Time{}), nil
	}
	if err != nil {
		return State{}, err
	}
	return state.At(now), nil
}

// Apply 读取、应用事件并保存。并发版本冲突时重新读取后应用。
func (s *StateService) Apply(ctx context.Context, e event.Event, selfID string) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	for attempt := 0; attempt < 4; attempt++ {
		state, err := s.store.LoadState(ctx)
		if errors.Is(err, ErrNotFound) {
			state = DefaultState(now)
		} else if err != nil {
			return State{}, err
		}
		next := state.ApplyEvent(e, now, selfID)
		if next.Version == state.Version {
			return state.At(now), nil
		}
		if err := s.store.SaveState(ctx, next, state.Version); !errors.Is(err, ErrNotFound) {
			return next, err
		}
	}
	return State{}, errors.New("保存自我状态时版本冲突")
}
