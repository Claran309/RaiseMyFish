package inmem

import (
	"fmt"
	"testing"
	"time"

	"RaiseMyFish/internal/core/silence"
)

func TestCooldownCapacity(t *testing.T) {
	c := NewCooldowns()
	now := time.Now()
	for i := range 1025 {
		if _, err := c.RecordDirect(t.Context(), silence.Room{Thread: fmt.Sprint(i)}, now.Add(time.Duration(i)*time.Second), 1, 1); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.rooms) != 1024 {
		t.Fatalf("房间预算数量 %d", len(c.rooms))
	}
	if _, ok := c.rooms[silence.Room{Thread: "0"}]; ok {
		t.Fatal("最早预算未驱逐")
	}
	if _, err := c.Feedback(t.Context(), silence.Room{Thread: "next"}, now.Add(2*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	if len(c.rooms) != 1 {
		t.Fatalf("过期预算仍存在 %d", len(c.rooms))
	}
}
