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

// Decay 按每分钟速率把状态向中性值拉回；只做有界衰减。
func (s State) Decay(now time.Time, neutral State) State {
	if s.UpdatedAt.IsZero() || !now.After(s.UpdatedAt) {
		return NormalizeState(s)
	}
	minutes := now.Sub(s.UpdatedAt).Minutes()
	if minutes <= 0 {
		return NormalizeState(s)
	}
	rate := 0.015
	factor := math.Exp(-rate * minutes)
	mix := func(cur, target float64) float64 { return target + (cur-target)*factor }
	s.Energy = mix(s.Energy, neutral.Energy)
	s.Mood = mix(s.Mood, neutral.Mood)
	s.Arousal = mix(s.Arousal, neutral.Arousal)
	s.SocialBattery = mix(s.SocialBattery, neutral.SocialBattery)
	s.Engagement = mix(s.Engagement, neutral.Engagement)
	s.Stress = mix(s.Stress, neutral.Stress)
	s.Boredom = mix(s.Boredom, neutral.Boredom)
	s.UpdatedAt = now
	return NormalizeState(s)
}

// ApplyEvent 根据事件类型做小幅、有界的自我状态更新。
func (s State) ApplyEvent(e event.Event, now time.Time) State {
	s = s.Decay(now, DefaultState(now))
	switch e.Kind {
	case event.KindMessage:
		s.Engagement += 0.03
		s.SocialBattery -= 0.015
		s.Boredom -= 0.02
		if e.AddresseeID != "" {
			s.Arousal += 0.03
			s.Engagement += 0.04
		}
		if containsAny(e.Text, "吵", "滚", "讨厌", "垃圾") {
			s.Stress += 0.08
			s.Mood -= 0.04
		}
	case event.KindMemberJoin:
		s.Arousal += 0.02
		s.Engagement += 0.01
	case event.KindActionSent:
		s.Engagement += 0.05
		s.SocialBattery -= 0.02
	case event.KindPresence:
		s.Energy -= 0.02
	}
	s.UpdatedAt = now
	s.Version++
	return NormalizeState(s)
}

func containsAny(text string, words ...string) bool {
	for _, w := range words {
		if w != "" && len(w) <= len(text) {
			for i := 0; i+len(w) <= len(text); i++ {
				if text[i:i+len(w)] == w {
					return true
				}
			}
		}
	}
	return false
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

// Load 读取状态并做时间衰减。
func (s *StateService) Load(ctx context.Context) (State, error) {
	now := s.now().UTC()
	state, err := s.store.LoadState(ctx)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return DefaultState(now), nil
		}
		return State{}, err
	}
	return state.Decay(now, DefaultState(now)), nil
}

// Apply 读取、应用事件并保存；version 冲突由调用方重试。
func (s *StateService) Apply(ctx context.Context, e event.Event) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	state, err := s.store.LoadState(ctx)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return State{}, err
		}
		state = DefaultState(now)
	}
	next := state.ApplyEvent(e, now)
	if err := s.store.SaveState(ctx, next, state.Version); err != nil {
		return State{}, err
	}
	return next, nil
}
