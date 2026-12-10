package inmem

import (
	"context"
	"testing"
	"time"

	"RaiseMyFish/internal/core/self"
)

func TestInmemPresenceScopedQueryIsolation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	end := now.Add(-30 * time.Minute)
	const (
		internalReason = "SYNTH_INMEM_INTERNAL_REASON_EF09"
		public         = "SYNTH_INMEM_PUBLIC_REASON_EF09"
	)

	store := New()
	gap, err := store.Self.RecordGap(ctx, self.PresenceInterval{
		Online: false, StartedAt: now.Add(-2 * time.Hour), LastSeenAt: end, EndedAt: &end,
		ReasonCode: "owner_injected", ReasonText: internalReason, PublicText: public,
		Source: "test", Confidence: 1, CreatedAt: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	cur, err := store.Self.OpenPresence(ctx, self.PresenceInterval{
		Online: true, StartedAt: now, LastSeenAt: now,
		ReasonCode: "resumed", ReasonText: internalReason, PublicText: public,
		Source: "test", Confidence: 1, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	hiddenCur, err := self.CurrentPresenceFor(ctx, store.Self, false)
	if err != nil || hiddenCur.ID != cur.ID || hiddenCur.ReasonText != "" || hiddenCur.PublicText != public {
		t.Fatalf("未授权内存查询不得返回 CurrentPresence ReasonText：%+v %v", hiddenCur, err)
	}
	visibleCur, err := self.CurrentPresenceFor(ctx, store.Self, true)
	if err != nil || visibleCur.ID != cur.ID || visibleCur.ReasonText != internalReason {
		t.Fatalf("授权内存查询应返回 CurrentPresence ReasonText：%+v %v", visibleCur, err)
	}

	hiddenList, err := self.ListPresenceFor(ctx, store.Self, now.Add(-3*time.Hour), now.Add(time.Minute), 50, false)
	if err != nil || len(hiddenList) != 2 {
		t.Fatalf("未授权内存列表查询失败：len=%d err=%v", len(hiddenList), err)
	}
	for _, p := range hiddenList {
		if p.ReasonText != "" {
			t.Fatalf("未授权内存列表查询不得返回 ReasonText：%+v", p)
		}
	}

	visibleList, err := self.ListPresenceFor(ctx, store.Self, now.Add(-3*time.Hour), now.Add(time.Minute), 50, true)
	if err != nil || len(visibleList) != 2 {
		t.Fatalf("授权内存列表查询失败：len=%d err=%v", len(visibleList), err)
	}
	foundGap := false
	for _, p := range visibleList {
		if p.ID == gap.ID && p.ReasonText == internalReason {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("授权内存列表查询应保留底层 ReasonText：%+v", visibleList)
	}
}
