package obs

import (
	"strings"
	"time"
)

const (
	maxRecentNonDeliveries      = 50
	maxNonDeliveryReasonBuckets = 64
	overflowNonDeliveryReason   = "other"
)

// NonDeliveryEvent 是脱敏后的未发送原因记录，严禁包含消息正文、模型原文或观众 PII。
type NonDeliveryEvent struct {
	Stage         string    `json:"stage"`
	Reason        string    `json:"reason"`
	Channel       string    `json:"channel,omitempty"`
	ThreadID      string    `json:"thread_id,omitempty"`
	OpportunityID string    `json:"opportunity_id,omitempty"`
	ActionID      string    `json:"action_id,omitempty"`
	At            time.Time `json:"at"`
}

// RecordNonDelivery 记录一次机会或动作未进入已确认发送的结构化原因码。
func (m *Metrics) RecordNonDelivery(ev NonDeliveryEvent) {
	if m == nil {
		return
	}
	stage := sanitizeReasonCode(ev.Stage, "unknown")
	reason := sanitizeReasonCode(ev.Reason, "unknown")
	at := ev.At
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	clean := NonDeliveryEvent{
		Stage:         stage,
		Reason:        reason,
		Channel:       sanitizeReasonCode(ev.Channel, ""),
		ThreadID:      strings.TrimSpace(ev.ThreadID),
		OpportunityID: strings.TrimSpace(ev.OpportunityID),
		ActionID:      strings.TrimSpace(ev.ActionID),
		At:            at,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.nonDelivery == nil {
		m.nonDelivery = map[string]int64{}
	}
	bucket := reason
	if _, exists := m.nonDelivery[bucket]; !exists && len(m.nonDelivery) >= maxNonDeliveryReasonBuckets-1 {
		bucket = overflowNonDeliveryReason
	}
	m.nonDelivery[bucket]++
	m.recentNonDeliveries = append(m.recentNonDeliveries, clean)
	if len(m.recentNonDeliveries) > maxRecentNonDeliveries {
		m.recentNonDeliveries = append([]NonDeliveryEvent(nil), m.recentNonDeliveries[len(m.recentNonDeliveries)-maxRecentNonDeliveries:]...)
	}
}

// NonDeliverySnapshot 返回未发送原因聚合计数与最近事件副本。
func (m *Metrics) NonDeliverySnapshot() (map[string]int64, []NonDeliveryEvent) {
	if m == nil {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nonDeliverySnapshotLocked()
}

func (m *Metrics) nonDeliverySnapshotLocked() (map[string]int64, []NonDeliveryEvent) {
	var reasons map[string]int64
	if len(m.nonDelivery) > 0 {
		reasons = make(map[string]int64, len(m.nonDelivery))
		for k, v := range m.nonDelivery {
			reasons[k] = v
		}
	}
	var recent []NonDeliveryEvent
	if len(m.recentNonDeliveries) > 0 {
		recent = make([]NonDeliveryEvent, len(m.recentNonDeliveries))
		copy(recent, m.recentNonDeliveries)
	}
	return reasons, recent
}

func sanitizeReasonCode(raw, fallback string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	var b strings.Builder
	b.Grow(min(len(trimmed), 64))
	for i := 0; i < len(trimmed); i++ {
		if b.Len() >= 64 {
			break
		}
		c := trimmed[i]
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == ':' || c == '.':
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}
