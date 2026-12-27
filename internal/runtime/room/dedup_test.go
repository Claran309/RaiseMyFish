package room

import (
	"fmt"
	"testing"
)

func TestNonDeliveryDedupBoundedFIFOEviction(t *testing.T) {
	d := newNonDeliveryDedup(3)
	for i := range 3 {
		evID := fmt.Sprintf("ev-%d", i)
		if !d.markOnce("room_gate", "channel_mode_blocked:collect_only", evID) {
			t.Fatalf("首次记录 %s 应返回 true", evID)
		}
		if d.markOnce("room_gate", "channel_mode_blocked:collect_only", evID) {
			t.Fatalf("重复记录 %s 应返回 false", evID)
		}
	}
	// 相同事件换不同 reason 不应被误去重。
	if !d.markOnce("attention", "actor_cooldown", "ev-0") {
		t.Fatal("不同 (stage, reason) 应独立记录")
	}
	// 此时最早的 (room_gate, channel_mode_blocked:collect_only, ev-0) 已被 FIFO 淘汰，容量严格保持 3。
	if len(d.seen) != 3 {
		t.Fatalf("去重集合容量应严格有界为 3，实际 %d", len(d.seen))
	}
	if !d.markOnce("room_gate", "channel_mode_blocked:collect_only", "ev-0") {
		t.Fatal("被淘汰的旧键再次进入应允许记录")
	}
}
