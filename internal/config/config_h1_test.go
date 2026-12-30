package config

import "testing"

func TestH1Mode(t *testing.T) {
	c := Default()
	if c.Memory.CrossChannelMode != "shared_all" {
		t.Fatal("默认模式")
	}
	for _, mode := range []string{"scheme_c", "shared_all", "bad", ""} {
		c.Memory.CrossChannelMode = mode
		if (c.Validate() == nil) != (mode == "shared_all" || mode == "scheme_c") {
			t.Fatal(mode, c.Validate())
		}
	}
}
