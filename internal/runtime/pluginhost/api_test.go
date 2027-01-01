package pluginhost

import (
	"RaiseMyFish/internal/config"
	p "RaiseMyFish/internal/core/plugin"
	"testing"
)

func TestDirectoryServices(t *testing.T) {
	r, err := NewRegistry(Options{Config: config.Plugins{Enabled: true, Dir: "../../../plugins"}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	a := p.Access{Channel: "qq", Scope: "group", Role: "owner", At: true}
	for cmd, id := range map[string]string{"/parse": "link_parser", "/weather": "weather", "/bili": "bili_sub"} {
		if m, ok := r.Match(a, cmd); !ok || m.ID != id {
			t.Errorf("未发现 %s", id)
			continue
		}
		if r.Disable(id) != nil || r.Enable(id) != nil || r.Reload(id) != nil {
			t.Fatal(id)
		}
	}
}
