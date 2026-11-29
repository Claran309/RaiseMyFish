package app

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
)

func TestPostgresLiveRoomRestart(t *testing.T) {
	if os.Getenv("FISH_REFACTOR_DSN") == "" {
		t.Skip("未设置 PostgreSQL 测试库")
	}
	ctx := context.Background()
	cfg := postgresTestConfig(t)
	cfg.Action.AutoApproveLive = true
	cfg.Attention.LiveRoomProactive = true
	cfg.Watch.Enabled = false
	first, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close(ctx)
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := fmt.Sprint(now.UnixNano())
	thread := "live:room-restart-" + suffix
	obsID := "obs-restart-" + suffix
	messages := []event.Event{
		{ID: "a-restart-" + suffix, ActorID: "a", Text: "这顶滑雪帽真醒目"},
		{ID: "b-restart-" + suffix, ActorID: "b", Text: "滑雪帽歪到一边了"},
	}
	if err := first.Stores.Perception.SaveObservation(ctx, perception.Observation{
		ID: obsID, ThreadID: thread, Start: now.Add(-time.Second), End: now,
		Modality: perception.ModalityVideo, Scope: event.ScopeRoom, Summary: "桌上放着一顶滑雪帽",
	}); err != nil {
		t.Fatal(err)
	}
	for _, msg := range messages {
		hints := event.ClassifyMessage(msg.Text, cfg.Identity.SelfID, cfg.Identity.SelfName, false)
		msg.Channel, msg.Kind, msg.Scope, msg.ThreadID = event.ChannelLive, event.KindMessage, event.ScopePublic, thread
		msg.OccurredAt, msg.ReceivedAt, msg.Salience, msg.Tags = now, now, hints.Salience, hints.Tags
		if _, err := first.Ingest(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Room.Wait(ctx, thread); err != nil {
		t.Fatal(err)
	}
	if tick, err := first.Tick(ctx); err != nil || tick.Opportunities != 1 || first.Sender.(*dryrun.Sender).Stats().Sent != 1 {
		t.Fatalf("PostgreSQL 应确认一次房间发言：%+v，%v", tick, err)
	}
	if err := first.Room.Wait(ctx, thread); err != nil {
		t.Fatal(err)
	}
	acked, err := first.Stores.Attention.ListOpportunities(ctx, attention.StatusCompleted, 100)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(acked, func(op attention.Opportunity) bool { return op.ThreadID == thread })
	if i < 0 {
		t.Fatal("找不到持久化的房间机会")
	}
	op := acked[i]
	action, err := first.Stores.Actions.GetByKey(ctx, "reply:"+op.ID)
	if err != nil || !action.Said() || action.AddresseeID != "" || action.ReplyToEventID != "" {
		t.Fatalf("房间动作目标或回执不符：%+v，%v", action, err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}

	restarted, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(ctx)
	if err := restarted.Room.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	sc, err := restarted.Room.Snapshot(ctx, thread)
	if err != nil || len(sc.Recent) != 3 || !time.Now().Before(now.Add(attention.LiveEvidenceWindow)) {
		t.Fatalf("重启后证据仍应在场景及时间窗内：recent=%d，%v", len(sc.Recent), err)
	}
	loaded, err := restarted.Stores.Attention.GetOpportunity(ctx, op.ID)
	if err != nil || loaded.Kind != attention.KindLiveRoom || loaded.Status != attention.StatusCompleted ||
		loaded.ObservationID != obsID || len(loaded.Triggers) != 2 || loaded.Reason == "" ||
		!slices.Equal(loaded.EventIDs, []string{messages[0].ID, messages[1].ID}) {
		t.Fatalf("重启读出的机会来源不符：%+v，%v", loaded, err)
	}
	if tick, err := restarted.Tick(ctx); err != nil || tick.Opportunities != 0 ||
		restarted.Sender.(*dryrun.Sender).Stats().Attempts != 0 {
		t.Fatalf("同组证据重启后重复入队或投递：%+v，%v", tick, err)
	}
}
