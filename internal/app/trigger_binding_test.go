package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/reasoner"
)

func TestInterleavedUsersBindToolsAndContextToOwnTrigger(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 19, 0, 0, 0, time.UTC)
	backend := newTestBackend(now)
	if _, err := backend.Memory.Upsert(ctx, memory.Item{
		ID: "mem-a-cat", ThreadID: "live:trigger-binding", Kind: memory.KindPreference, Scope: event.ScopeRoom,
		OwnerID: "u-a", Content: "我的猫叫团子", Authority: memory.AuthorityFact,
		Importance: 0.9, Confidence: 0.9, Strength: 1,
		ValidFrom: now, Status: memory.StatusActive, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	script := func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			if strings.Contains(req.User, "已经查到") {
				return reasoner.Response{Text: "你的猫叫团子，我记着。"}, nil
			}
			return reasoner.Response{Text: `{"action":"memory_search","args":""}`}, nil
		}
		return reasoner.Response{Text: "你好呀。"}, nil
	}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Backend: backend,
		Now: func() time.Time { return now }, Script: script,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "trigger-a", ThreadID: "live:trigger-binding", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "查我的猫", Salience: 1, OccurredAt: now,
	})
	ingest(t, ctx, a, event.Event{
		ID: "trigger-b", ThreadID: "live:trigger-binding", Channel: event.ChannelLive,
		ActorID: "u-b", ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now.Add(time.Millisecond),
	})
	if err := a.Room.Wait(ctx, "live:trigger-binding"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := backend.Contexts.ListSnapshots(ctx, "live:trigger-binding", 10)
	if err != nil {
		t.Fatal(err)
	}
	var target string
	for _, snapshot := range snaps {
		if len(snapshot.Triggers) == 1 && snapshot.Triggers[0].EventID == "trigger-a" &&
			len(snapshot.ToolEvidence) > 0 {
			target = snapshot.Rendered
			foundTriggerRef := false
			for _, item := range snapshot.Manifest.Items {
				foundTriggerRef = foundTriggerRef ||
					(item.Kind == "trigger_event" && item.ID == "trigger-a")
			}
			if !foundTriggerRef {
				t.Fatalf("manifest 缺少 trigger event 来源：%+v", snapshot.Manifest.Items)
			}
			if !strings.Contains(snapshot.ToolEvidence[0].Summary, "团子") {
				t.Fatalf("A 的工具证据应围绕 A：%+v", snapshot.ToolEvidence)
			}
		}
	}
	if target == "" {
		t.Fatalf("A 的机会快照缺少稳定触发段：%+v", snaps)
	}
	if !strings.Contains(target, "本轮触发") || !strings.Contains(target, "查我的猫") ||
		!strings.Contains(target, `本轮要回复：uid="u-a"`) || !strings.Contains(target, `昵称="甲"`) {
		t.Fatalf("触发段未明确回复对象与事件：\n%s", target)
	}
}
