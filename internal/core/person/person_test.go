package person

import (
	"testing"

	"RaiseMyFish/internal/core/event"
)

func TestThreeGates(t *testing.T) {
	for _, scope := range []event.Scope{event.ScopeUserPrivate, event.ScopeSystem} {
		a := Access{Scope: scope, OwnerPersonID: OwnerID}
		for i := range 8 {
			u := Audience{IsPrivate: i&1 != 0, AllowPrivateChannel: i&2 != 0}
			if i&4 != 0 {
				u.PersonID = OwnerID
			}
			if Visible(a, u) != (i == 7) {
				t.Fatalf("作用域 %s 门控组合 %d", scope, i)
			}
		}
	}
	if Visible(Access{Scope: event.ScopeSystem, OwnerPersonID: "other"}, Audience{PersonID: "other", IsPrivate: true, AllowPrivateChannel: true}) {
		t.Fatal("系统受众必须是主人")
	}
}
