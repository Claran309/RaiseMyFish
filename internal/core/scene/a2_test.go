package scene

import (
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestA2Observed(t *testing.T) {
	sc := applyTopics(Scene{}, event.Event{Tags: []string{"direct", "question", "mention", event.TagDMReplyEligible, "猫"}})
	if len(sc.Topics) != 1 || sc.Topics[0].Name != "猫" {
		t.Error(sc.Topics)
	}
	sc.Recent = []RecentEvent{{Ref: event.Ref{ID: "turn-a", Kind: event.KindMessage}}}
	if !strings.Contains(Digest(sc, time.Time{}), "turn-a") {
		t.Error("缺少未回复记录")
	}
	sc.RecentActions = []SelfAction{{Verified: true, ReplyTo: "turn-a"}}
	if strings.Contains(Digest(sc, time.Time{}), "turn-a") {
		t.Error("已回复")
	}
}
