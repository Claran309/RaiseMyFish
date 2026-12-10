package action

import (
	"encoding/json"

	"RaiseMyFish/internal/core/event"
)

// AckedEventKey 返回确认事件的持久化去重键。
func AckedEventKey(actionID string) string { return "action-acked:" + actionID }

// AckedEvent 从已确认动作构建经历事件，重放使用同一个回执时间。
func (a Action) AckedEvent(selfName string) (event.Event, bool) {
	if !a.Said() {
		return event.Event{}, false
	}
	payload, _ := json.Marshal(map[string]string{"action_id": a.ID})
	return event.Event{
		DedupeKey: AckedEventKey(a.ID), Source: "action_ledger",
		Channel: a.Channel, ThreadID: a.ThreadID, ActorID: a.ActorID, ActorName: selfName,
		AddresseeID: a.AddresseeID, ReplyTo: a.ReplyToEventID, Kind: event.KindActionSent,
		Text: a.Text, Scope: a.EventScope(), Payload: payload, OccurredAt: a.AckedAt.UTC(),
	}, true
}
