package room

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/core/attention"
)

func TestOpportunityBounds(t *testing.T) {
	a := &actor{lastOpportunity: map[string]time.Time{}}
	now := time.Now()
	var wg sync.WaitGroup
	for i := range 1025 {
		wg.Go(func() {
			k := fmt.Sprint(i)
			a.markOpportunity(attention.Opportunity{AddresseeID: k, Topic: k, ObservationID: k, Kind: attention.KindLiveRoom, CreatedAt: now})
			a.recentRoomEvidence(now, time.Minute)
		})
	}
	wg.Wait()
	check := func(n int) {
		t.Helper()
		for _, m := range []map[string]time.Time{a.lastOpportunity, a.lastRoomTopics, a.lastRoomObs} {
			if len(m) != n {
				t.Errorf("条目数 %d, 期望 %d", len(m), n)
			}
		}
	}
	check(1024)
	a.markOpportunity(attention.Opportunity{AddresseeID: "new", Topic: "new", ObservationID: "new", Kind: attention.KindLiveRoom, CreatedAt: now.Add(3 * time.Minute)})
	check(1)
}
