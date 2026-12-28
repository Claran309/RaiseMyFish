package worker

import (
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"testing"
)

func TestQQNoReflection(t *testing.T) {
	if shouldReflect(attention.Opportunity{Channel: event.ChannelQQ}, "记下了", false) {
		t.Fatal("QQ 普通回复触发反思")
	}
}
