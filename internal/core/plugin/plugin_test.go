package plugin

import "testing"

func TestLock(t *testing.T) {
	p := PermissionSpec{AllowedChannels: []string{"qq"}, AllowedScopes: []string{"group"}, MinRole: "trusted", RequireAtInGroup: true}
	for _, a := range []Access{{"qq", "group", "owner", false}, {"qq", "group", "anyone", true}, {"qq", "group", "", true}, {"dm", "group", "owner", true}} {
		if p.Allows(a) {
			t.Fatal(a)
		}
	}
	a := Access{"qq", "group", "owner", true}
	if !p.Allows(a) {
		t.Fatal("owner")
	}
	p.Capabilities = []string{"oops"}
	if p.Allows(a) {
		t.Fatal("unknown")
	}
}
