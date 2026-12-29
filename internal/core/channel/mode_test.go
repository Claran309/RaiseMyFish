package channel

import (
	"RaiseMyFish/internal/core/event"
	"slices"
	"testing"
)

func TestManagedOrder(t *testing.T) {
	if !slices.Equal(ManagedChannels, []event.Channel{event.ChannelLive, event.ChannelDM, event.ChannelComment, event.ChannelQQ}) {
		t.Fatal(ManagedChannels)
	}
	for _, ch := range ManagedChannels {
		if !IsManagedChannel(ch) {
			t.Fatal(ch)
		}
	}
	if IsManagedChannel(event.ChannelSystem) {
		t.Fatal("系统通道不可控")
	}
}
