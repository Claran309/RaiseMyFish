package obs

import (
	"fmt"
	"testing"
	"time"
)

func TestMetricsNonDeliveryBoundedAndSanitized(t *testing.T) {
	m := NewMetrics(16)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	for i := range 60 {
		m.RecordNonDelivery(NonDeliveryEvent{
			Stage:         "Policy_Rejected\n",
			Reason:        fmt.Sprintf("Reason_%d", i%3),
			Channel:       "live",
			ThreadID:      "live:test",
			OpportunityID: fmt.Sprintf("opp-%d", i),
			ActionID:      fmt.Sprintf("act-%d", i),
			At:            now.Add(time.Duration(i) * time.Second),
		})
	}
	reasons, recent := m.NonDeliverySnapshot()
	if len(reasons) != 3 || reasons["reason_0"] != 20 || reasons["reason_1"] != 20 || reasons["reason_2"] != 20 {
		t.Fatalf("未发送原因计数异常：%+v", reasons)
	}
	if len(recent) != maxRecentNonDeliveries {
		t.Fatalf("最近未发送事件应有界为 %d，实际 %d", maxRecentNonDeliveries, len(recent))
	}
	if recent[0].OpportunityID != "opp-10" || recent[len(recent)-1].OpportunityID != "opp-59" {
		t.Fatalf("最近未发送事件应保留最新窗口：first=%+v last=%+v", recent[0], recent[len(recent)-1])
	}
	if recent[0].Stage != "policy_rejected" {
		t.Fatalf("stage 应被清洗为安全码，实际 %q", recent[0].Stage)
	}
	snap := m.Snapshot()
	if snap.NonDeliveryReasons["reason_0"] != 20 || len(snap.RecentNonDeliveries) != maxRecentNonDeliveries {
		t.Fatalf("Snapshot 缺少未发送原因统计：%+v", snap.NonDeliveryReasons)
	}
}
