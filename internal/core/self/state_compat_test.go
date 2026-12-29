package self

import (
	"encoding/json"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestLegacyDimensions(t *testing.T) {
	var old State
	if err := json.Unmarshal([]byte(`{"id":"self","arousal":0.91,"boredom":0.07,"social_battery":0.8,"updated_at":"2026-01-01T00:00:00Z"}`), &old); err != nil {
		t.Fatal(err)
	}
	now := old.UpdatedAt.Add(time.Hour)
	next := old.ApplyEvent(event.Event{Kind: event.KindMessage, ActorID: "peer", AddresseeID: "fish"}, now, "fish")
	raw, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	var restored State
	if err = json.Unmarshal(raw, &restored); err != nil || restored.Arousal != 0.91 || restored.Boredom != 0.07 || restored.SocialBattery >= old.SocialBattery || restored.Stress <= old.Stress {
		t.Errorf("状态往返异常 %s %v", raw, err)
	}
	if got := old.ApplyEvent(event.Event{Kind: event.KindMemberJoin, Channel: event.ChannelLive, ActorID: "peer"}, now, "fish"); got != old {
		t.Error("仅影响旧维度的入场不应推进版本")
	}
}
