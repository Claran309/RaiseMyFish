package event

import (
	"testing"
	"time"
)

func TestNormalizeAndVisibility(t *testing.T) {
	now := time.Date(2026, 11, 25, 20, 0, 0, 0, time.Local)
	e, err := Event{Channel: ChannelLive, ThreadID: "room-1", Text: "hi"}.Normalize(now)
	if err != nil {
		t.Fatalf("归一化失败：%v", err)
	}
	if e.ID == "" || e.DedupeKey == "" || e.Scope != ScopePublic || !e.OccurredAt.Equal(now) {
		t.Fatalf("归一化结果不完整：%+v", e)
	}
	if !Visible(ScopeRoom, "", Audience{ThreadID: "room-1"}) {
		t.Fatal("room scope 应对同线程公开受众可见")
	}
	if Visible(ScopeUserPrivate, "u1", Audience{ThreadID: "dm-1", ActorID: "u2", Private: true}) {
		t.Fatal("私密记忆不能跨用户可见")
	}
	if !Visible(ScopeUserPrivate, "u1", Audience{ThreadID: "dm-1", ActorID: "u1", Private: true}) {
		t.Fatal("本人私密受众应可见")
	}
}

func TestNormalizeRejectsInvalidChannel(t *testing.T) {
	if _, err := (Event{Channel: "unknown", ThreadID: "t"}).Normalize(time.Now()); err == nil {
		t.Fatal("无效通道应被拒绝")
	}
}
