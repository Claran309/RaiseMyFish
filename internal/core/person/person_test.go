package person

import (
	"testing"

	"RaiseMyFish/internal/core/event"
)

func TestThreeGates(t *testing.T) {
	for _, scope := range []event.Scope{event.ScopeUserPrivate, event.ScopeSystem} {
		a := Access{Scope: scope, OwnerPersonID: OwnerID}
		for i := range 8 {
			u := Audience{Account: Account{Channel: event.ChannelDM}, IsPrivate: i&1 != 0, AllowPrivateChannel: i&2 != 0}
			if i&4 != 0 {
				u.PersonID = OwnerID
			}
			if Visible(a, u) != (i == 7) {
				t.Fatalf("作用域 %s 门控组合 %d", scope, i)
			}
		}
		// 公开通道与 QQ 群线程即使伪造 IsPrivate=true 且 AllowPrivateChannel=true 也必须拒绝。
		for _, bad := range []Audience{
			{Account: Account{Channel: event.ChannelLive}, PersonID: OwnerID, ThreadID: "live:room:1", IsPrivate: true, AllowPrivateChannel: true},
			{Account: Account{Channel: event.ChannelComment}, PersonID: OwnerID, ThreadID: "comment:1", IsPrivate: true, AllowPrivateChannel: true},
			{Account: Account{Channel: event.ChannelSystem}, PersonID: OwnerID, IsPrivate: true, AllowPrivateChannel: true},
			{Account: Account{Channel: ""}, PersonID: OwnerID, IsPrivate: true, AllowPrivateChannel: true},
			{Account: Account{Channel: event.ChannelQQ}, PersonID: OwnerID, ThreadID: "qq:group:999", IsPrivate: true, AllowPrivateChannel: true},
			{Account: Account{Channel: event.ChannelQQ}, PersonID: OwnerID, ThreadID: "qq:bot:GROUP:999", IsPrivate: true, AllowPrivateChannel: true},
		} {
			if Visible(a, bad) {
				t.Fatalf("非私聊通道/群线程不应可见 %s: %+v", scope, bad)
			}
		}
	}
	if Visible(Access{Scope: event.ScopeSystem, OwnerPersonID: "other"}, Audience{Account: Account{Channel: event.ChannelDM}, PersonID: "other", IsPrivate: true, AllowPrivateChannel: true}) {
		t.Fatal("系统受众必须是主人")
	}
}
