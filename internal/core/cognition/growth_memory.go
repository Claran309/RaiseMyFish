package cognition

import (
	"math"
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

type Modality string

const (
	ModalityDialogue     Modality = "dialogue"
	ModalityMediaWatch   Modality = "media_watch"
	ModalitySandboxPlay  Modality = "sandbox_play"
	ModalityLocalCompute Modality = "local_compute"
	ModalitySelfReflect  Modality = "self_reflect"
)

type ExperienceInput struct {
	ExperienceEvent
	Modality             Modality
	TopicKey             string
	Importance           int
	EmotionalSalience    float64
	IsEmotionalMilestone bool
}

func (in ExperienceInput) Valid() bool {
	if in.OccurredAt.IsZero() || in.Importance < 0 || in.Importance > 10 || !(in.EmotionalSalience >= 0 && in.EmotionalSalience <= 1) || strings.TrimSpace(in.TopicKey) == "" {
		return false
	}
	switch in.Modality {
	case ModalityDialogue:
	case ModalityMediaWatch, ModalitySandboxPlay, ModalityLocalCompute, ModalitySelfReflect:
		if in.Scope != GrowthScopeSelf {
			return false
		}
	default:
		return false
	}
	e := in.ExperienceEvent
	if e.Scope == GrowthScopeSelf {
		if e.PersonID != person.OwnerID || e.OwnerPersonID != "" {
			return false
		}
		// 仅在副本上复用内部主人身份与来源校验，不扩大普通 Access.Valid 的可见域。
		e.Scope = event.ScopeSystem
		e.OwnerPersonID = person.OwnerID
	} else if e.Scope == event.ScopeSystem {
		return false
	}
	return e.Valid()
}

type AccessDay struct {
	Count int       `json:"count"`
	Last  time.Time `json:"last"`
}

type AccessDays map[string]AccessDay

func GrowthDay(at time.Time) string { return at.UTC().Add(8 * time.Hour).Format(time.DateOnly) }

func (days AccessDays) Add(at time.Time) {
	key := GrowthDay(at)
	day := days[key]
	day.Count++
	if at.After(day.Last) {
		day.Last = at.UTC()
	}
	days[key] = day
}

type Activation struct {
	Base, Recall float64
}

// SpacedActivation 使用桶内最近命中距今的小时数，排序后累加以稳定仿真结果。
func SpacedActivation(now time.Time, scope event.Scope, days AccessDays, importance, emotion float64, milestone bool) Activation {
	weight := 1.0
	if scope == event.ScopePublic || scope == event.ScopeRoom {
		weight = .25
	}
	keys := make([]string, 0, len(days))
	for k := range days {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	sum := 0.0
	for _, k := range keys {
		day := days[k]
		if day.Count <= 0 || day.Last.After(now) {
			continue
		}
		sum += weight * math.Log1p(float64(day.Count)) / math.Sqrt(max(1, now.Sub(day.Last).Hours()))
	}
	base := math.Log(sum) + importance + 1.8*emotion
	if milestone {
		base = max(base, -1.5)
	}
	return Activation{Base: base, Recall: 1 / (1 + math.Exp(-(base+2.5)/.6))}
}

func (a Activation) Archive(now, occurred time.Time, milestone bool) bool {
	return !milestone && now.Sub(occurred) > 45*24*time.Hour && a.Recall < .25
}

type HotExperience struct {
	ID, Body string
	Distance float64
}

type IntentSignal struct {
	Kind, SourceTable, SourceID, Detail string
}
