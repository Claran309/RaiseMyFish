package app

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"github.com/jackc/pgx/v5"
)

func TestPostgresLiveRoomRestart(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 PostgreSQL 测试库")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg := postgresTestConfig(t)
	t.Setenv(cfg.DB.DSNEnv, liveRoomSchemaDSN(t, ctx, dsn))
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
	if tick, err := first.Tick(ctx); err != nil || tick.Opportunities != 1 {
		t.Fatalf("PostgreSQL 应确认一次房间发言：%+v，%v", tick, err)
	}
	if stats := requireDryRunStats(t, first); stats.Sent != 1 || stats.Attempts != 1 {
		t.Fatalf("房间发言应仅投递一次：%+v", stats)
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
		requireDryRunStats(t, restarted).Attempts != 0 {
		t.Fatalf("同组证据重启后重复入队或投递：%+v，%v", tick, err)
	}
}

// liveRoomSchemaDSN 隔离整包共享库里的单例自我状态与其他用例留下的待恢复线程。
func liveRoomSchemaDSN(t *testing.T, ctx context.Context, dsn string) string {
	t.Helper()
	pgConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("无法解析 PostgreSQL 测试库连接配置")
	}
	if !strings.Contains(pgConfig.Database, "_test") && !strings.Contains(pgConfig.Database, "_refactor") {
		t.Fatal("只在 _test 或 _refactor 库中建立测试 schema")
	}
	conn, err := pgx.ConnectConfig(ctx, pgConfig)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("live_restart_%d", time.Now().UnixNano())
	name := pgx.Identifier{schema}.Sanitize()
	cleanupParent := context.WithoutCancel(ctx)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(cleanupParent, 5*time.Second)
		defer cancel()
		if err := conn.Close(cleanupCtx); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(cleanupParent, 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(cleanupCtx, "DROP SCHEMA "+name+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	searchPath := schema + ",public"
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("无法解析 PostgreSQL 测试库 URL")
		}
		q := u.Query()
		q.Set("search_path", searchPath)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " search_path=" + searchPath
}
