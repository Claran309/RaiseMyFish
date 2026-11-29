package social_test

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/social"
)

func TestMergeKeepsObservationWindowAndSamples(t *testing.T) {
	now := time.Date(2026, 11, 26, 13, 0, 0, 0, time.UTC)
	first := social.Observation{
		ID: "s1", ThreadID: "room-1", Topic: "评价", EntityID: "u-a", EntityName: "甲",
		Stance: "humor", Summary: "甲有点幽默", Confidence: 0.3, SampleCount: 1,
		WindowStart: now, WindowEnd: now, SourceEventIDs: []string{"e1"},
	}
	all := social.Merge(nil, first, 30*time.Minute)
	next := social.Observation{
		ID: "s2", ThreadID: "room-1", Topic: "评价", EntityID: "u-a", EntityName: "甲",
		Stance: "humor", Summary: "还是觉得甲幽默", Confidence: 0.4, SampleCount: 1,
		WindowStart: now.Add(10 * time.Minute), WindowEnd: now.Add(10 * time.Minute),
		SourceEventIDs: []string{"e2", "e1"},
	}
	all = social.Merge(all, next, 30*time.Minute)
	if len(all) != 1 {
		t.Fatalf("同窗口同实体应合并：%+v", all)
	}
	if all[0].SampleCount != 2 || len(all[0].SourceEventIDs) != 2 {
		t.Fatalf("样本/证据合并错误：%+v", all[0])
	}
	if all[0].WindowEnd.Before(now.Add(10 * time.Minute)) {
		t.Fatalf("窗口结束时间未前移：%+v", all[0])
	}
	late := next
	late.ID = "s3"
	late.WindowStart = now.Add(2 * time.Hour)
	late.WindowEnd = now.Add(2 * time.Hour)
	all = social.Merge(all, late, 30*time.Minute)
	if len(all) != 2 {
		t.Fatalf("窗口外不应合并：%+v", all)
	}
}
