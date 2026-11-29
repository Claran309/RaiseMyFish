// Package account 提供本地账号状态机；不执行真实扫码、验证码或平台登录。
package account

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// State 是本地账号状态。
type State string

const (
	StateLoggedOut   State = "logged_out"
	StateLoggingIn   State = "logging_in"
	StateActive      State = "active"
	StateExpired     State = "expired"
	StateRiskControl State = "risk_control"
	StateReauth      State = "reauth"
)

// EventKind 是驱动状态变化的本地事件。
type EventKind string

const (
	EventLoginStarted    EventKind = "login_started"
	EventLoginSucceeded  EventKind = "login_succeeded"
	EventLoginFailed     EventKind = "login_failed"
	EventSessionExpired  EventKind = "session_expired"
	EventRiskControl     EventKind = "risk_control"
	EventReauthStarted   EventKind = "reauth_started"
	EventReauthSucceeded EventKind = "reauth_succeeded"
	EventReauthFailed    EventKind = "reauth_failed"
	EventLoggedOut       EventKind = "logged_out"
	EventHealthChecked   EventKind = "health_checked"
)

// ErrInvalidTransition 表示事件不适用于当前状态。
var ErrInvalidTransition = errors.New("账号状态迁移无效")

// HealthEvent 是账号状态/健康变化，只保存分类与说明，不保存凭据。
type HealthEvent struct {
	At     time.Time `json:"at"`
	Kind   EventKind `json:"kind"`
	From   State     `json:"from"`
	To     State     `json:"to"`
	Status string    `json:"status"`
	Note   string    `json:"note"`
}

// Snapshot 是可安全展示的账号状态。
type Snapshot struct {
	ID            string        `json:"id"`
	Platform      string        `json:"platform"`
	CredentialRef string        `json:"credential_ref"`
	State         State         `json:"state"`
	UpdatedAt     time.Time     `json:"updated_at"`
	LastEventAt   time.Time     `json:"last_event_at"`
	History       []HealthEvent `json:"history"`
}

// Machine 是单账号的本地状态机。
type Machine struct {
	mu        sync.Mutex
	snapshot  Snapshot
	maxEvents int
}

// NewMachine 构造初始为 logged_out 的账号状态机。
func NewMachine(id, platform, credentialRef string, now time.Time) *Machine {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return &Machine{
		snapshot: Snapshot{
			ID: strings.TrimSpace(id), Platform: strings.TrimSpace(platform),
			CredentialRef: strings.TrimSpace(credentialRef), State: StateLoggedOut,
			UpdatedAt: now.UTC(), LastEventAt: now.UTC(),
		},
		maxEvents: 100,
	}
}

// Transition 应用一个本地事件并返回新快照。
func (m *Machine) Transition(kind EventKind, note string, at time.Time) (Snapshot, error) {
	if m == nil {
		return Snapshot{}, errors.New("账号状态机不能为空")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = at.UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	from := m.snapshot.State
	next, ok := transition(from, kind)
	if !ok {
		return Snapshot{}, ErrInvalidTransition
	}
	m.snapshot.State = next
	m.snapshot.UpdatedAt = at
	m.snapshot.LastEventAt = at
	event := HealthEvent{
		At: at, Kind: kind, From: from, To: next, Status: string(next),
		Note: strings.TrimSpace(note),
	}
	m.snapshot.History = append(m.snapshot.History, event)
	if len(m.snapshot.History) > m.maxEvents {
		m.snapshot.History = append([]HealthEvent(nil), m.snapshot.History[len(m.snapshot.History)-m.maxEvents:]...)
	}
	return cloneSnapshot(m.snapshot), nil
}

// Snapshot 返回当前状态与有界健康事件。
func (m *Machine) Snapshot() Snapshot {
	if m == nil {
		return Snapshot{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneSnapshot(m.snapshot)
}

func transition(from State, kind EventKind) (State, bool) {
	switch kind {
	case EventLoginStarted:
		return StateLoggingIn, from == StateLoggedOut
	case EventLoginSucceeded:
		return StateActive, from == StateLoggingIn
	case EventLoginFailed:
		return StateLoggedOut, from == StateLoggingIn
	case EventSessionExpired:
		return StateExpired, from == StateActive
	case EventRiskControl:
		return StateRiskControl, from == StateActive
	case EventReauthStarted:
		return StateReauth, from == StateExpired || from == StateRiskControl
	case EventReauthSucceeded:
		return StateActive, from == StateReauth
	case EventReauthFailed:
		return StateLoggedOut, from == StateReauth
	case EventLoggedOut:
		return StateLoggedOut, from != StateLoggedOut
	case EventHealthChecked:
		return from, from == StateActive || from == StateExpired || from == StateRiskControl
	default:
		return from, false
	}
}

func cloneSnapshot(snapshot Snapshot) Snapshot {
	snapshot.History = append([]HealthEvent(nil), snapshot.History...)
	return snapshot
}
