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
	if !recent[0].At.Equal(now.Add(10*time.Second)) || !recent[len(recent)-1].At.Equal(now.Add(59*time.Second)) {
		t.Fatalf("最近未发送事件应保留最新窗口：first=%+v last=%+v", recent[0], recent[len(recent)-1])
	}
	for _, ev := range recent {
		if ev.ThreadID != "" || ev.OpportunityID != "" {
			t.Fatal("未发送快照含会话标识")
		}
	}
	if recent[0].Stage != "policy_rejected" {
		t.Fatalf("stage 应被清洗为安全码，实际 %q", recent[0].Stage)
	}
	snap := m.Snapshot()
	if snap.NonDeliveryReasons["reason_0"] != 20 || len(snap.RecentNonDeliveries) != maxRecentNonDeliveries {
		t.Fatalf("Snapshot 缺少未发送原因统计：%+v", snap.NonDeliveryReasons)
	}
}

func TestMetricsNonDeliveryStrictASCIIAndBucketCap(t *testing.T) {
	m := NewMetrics(16)
	now := time.Date(2026, 12, 27, 12, 30, 0, 0, time.UTC)

	// 1. 非 ASCII 字符（中文、emoji 等）应被清洗，纯非 ASCII 回退 unknown。
	m.RecordNonDelivery(NonDeliveryEvent{
		Stage:   "策略_Policy_中文😀",
		Reason:  "阻塞_Block:Code-1.0🎉",
		Channel: "live中文",
		At:      now,
	})
	m.RecordNonDelivery(NonDeliveryEvent{
		Stage:  "纯中文阶段",
		Reason: "纯中文原因",
		At:     now.Add(time.Second),
	})
	reasons, recent := m.NonDeliverySnapshot()
	if len(recent) != 2 {
		t.Fatalf("应记录 2 条事件，实际 %d", len(recent))
	}
	if recent[0].Stage != "_policy_" || recent[0].Reason != "_block:code-1.0" || recent[0].Channel != "live" {
		t.Fatalf("严格 ASCII 清洗异常：%+v", recent[0])
	}
	if recent[1].Stage != "unknown" || recent[1].Reason != "unknown" {
		t.Fatalf("纯非 ASCII 应回退 unknown：%+v", recent[1])
	}
	if reasons["_block:code-1.0"] != 1 || reasons["unknown"] != 1 {
		t.Fatalf("ASCII 清洗后计数异常：%+v", reasons)
	}

	// 2. 桶数上限：写入 80 个不同原因码后，总桶数 <= 64 且溢出归并至 other。
	mCap := NewMetrics(16)
	for i := range 80 {
		mCap.RecordNonDelivery(NonDeliveryEvent{
			Stage:  "worker",
			Reason: fmt.Sprintf("custom_reason_%02d", i),
			At:     now.Add(time.Duration(i) * time.Second),
		})
	}
	capReasons, _ := mCap.NonDeliverySnapshot()
	if len(capReasons) > maxNonDeliveryReasonBuckets {
		t.Fatalf("原因码桶数超过上限 %d：actual=%d", maxNonDeliveryReasonBuckets, len(capReasons))
	}
	if capReasons[overflowNonDeliveryReason] != int64(80-(maxNonDeliveryReasonBuckets-1)) {
		t.Fatalf("溢出原因应归并至 other，实际 other=%d (len=%d)", capReasons[overflowNonDeliveryReason], len(capReasons))
	}
}
