package silence

import (
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	s "RaiseMyFish/internal/core/silence"
)

func TestRestartEchoAndBudget(t *testing.T) {
	ctx := t.Context()
	g, _, _, _, _ := fixture(t)
	now := g.now()
	g.now = func() time.Time { return now }
	ledger := inmem.New().Actions
	for i, id := range []string{"first", "second"} {
		p := action.Proposal{ID: id, IdempotencyKey: id, ThreadID: "room", Channel: event.ChannelLive, Text: id, AddresseeID: "u"}
		if _, _, err := ledger.Propose(ctx, p); err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.Authorize(ctx, id, action.Decision{Allowed: true}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ledger.ClaimSend(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.RecordReceipt(ctx, action.Receipt{ActionID: id, Verified: true, ReceivedAt: now.Add(time.Duration(i-2) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	acts, err := ledger.RecentAcknowledged(ctx, now.Add(-10*time.Minute), now, 512)
	if err != nil {
		t.Fatal(err)
	}
	g.WarmActions(acts)
	k := s.Room{Channel: event.ChannelLive, Thread: "room"}
	reason, b, err := g.check(ctx, k, 0)
	if err != nil || reason != "min_gap" || b.ConsecutiveSelf != 2 || !b.LastSpoke.Equal(now.Add(-time.Second)) {
		t.Errorf("冷却 %s %+v %v", reason, b, err)
	}
	if g.checkDirect(k, "u") == "" {
		t.Error("未恢复用户冷却")
	}
	if reason, err := g.commitDirect(ctx, k, "other", Snapshot{}, "first"); err != nil || reason != "duplicate_echo" {
		t.Errorf("防重 %s %v", reason, err)
	}
	now = now.Add(10*time.Minute - time.Second)
	if reason, err := g.commitDirect(ctx, k, "other", Snapshot{}, "first"); err != nil || reason != "" {
		t.Errorf("原始回执窗口应已过期 %s %v", reason, err)
	}
	k.Thread = "other"
	if reason, err := g.commitDirect(ctx, k, "u", Snapshot{}, "first"); err != nil || reason != "" {
		t.Errorf("跨线程 %s %v", reason, err)
	}
}
