package cognition

import "time"

type Schedule struct {
	L2Enabled, L3Enabled                   bool
	Quiet, Cooldown                        time.Duration
	Backlog, MaxNoops, MaxIntentChainDepth int
}

func (s Schedule) Defaults() Schedule {
	if s.Quiet <= 0 {
		s.Quiet = 90 * time.Second
	}
	if s.Cooldown <= 0 {
		s.Cooldown = time.Minute
	}
	if s.Backlog <= 0 {
		s.Backlog = 30
	}
	if s.MaxNoops <= 0 {
		s.MaxNoops = 3
	}
	if s.MaxIntentChainDepth <= 0 {
		s.MaxIntentChainDepth = 3
	}
	return s
}

type SignalKey struct {
	Partition
	Trigger TriggerKind
}
type TriggerState struct {
	LastSignalKey                      string
	CooldownUntil                      time.Time
	ConsecutiveNoops, IntentChainDepth int
}

// 意图在入队时消耗深度，换信号也不能补充。相同经历首条在死信后不自动重排。
func (v TriggerState) Admit(s Schedule, k TriggerKind, signal string, now time.Time) (TriggerState, bool) {
	if !s.L2Enabled || s.L3Enabled || signal == "" {
		return v, false
	}
	if k == IntentTrigger {
		if v.IntentChainDepth >= s.MaxIntentChainDepth || v.ConsecutiveNoops >= s.MaxNoops {
			return v, false
		}
		v.IntentChainDepth++
	} else if signal == v.LastSignalKey {
		return v, false
	}
	if k != ExperienceTrigger && now.Before(v.CooldownUntil) {
		return v, false
	}
	v.LastSignalKey = signal
	v.CooldownUntil = now.Add(s.Cooldown)
	return v, true
}

func (x ConsolidationCommit) ExternalProgress() bool {
	if x.Level != "l2" || x.Snapshot.CoveredToSeq <= x.Snapshot.CoveredFromSeq {
		return false
	}
	for _, e := range x.Snapshot.Dependencies.Events {
		if e.EventAuthenticity == RecordedInbound {
			return true
		}
	}
	return false
}
