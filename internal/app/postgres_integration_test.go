package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/scene"
)

func TestPostgresAppEndToEnd(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 应用集成测试")
	}
	t.Setenv("FISH_REFACTOR_DSN", dsn)
	ctx := context.Background()
	dir := t.TempDir()
	personaDir := filepath.Join(dir, "persona")
	if err := os.MkdirAll(personaDir, 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"meta.yaml":  "name: integration\nversion: v1\nchannels: [live, dm]\n",
		"soul.md":    "你是测试鱼。",
		"rules.md":   "事实高于人格。",
		"samples.md": "嗯。",
		"context.md": "## live\n短句。\n## dm\n可以长一点。\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(personaDir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := configv2.Default()
	cfg.Persona.Dir = personaDir
	cfg.Web.Enabled = false
	cfg.LLM.Enabled = false
	cfg.Action.DryRun = true
	cfg.Action.AutoApproveLive = true
	cfg.Action.AutoApproveDM = true
	cfg.Context.MaxPromptTokens = 3000
	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	now := time.Now().UTC().Truncate(time.Microsecond)
	threadID := "room-pg-app-" + now.Format("20060102150405.000000")
	if _, err := a.Ingest(ctx, event.Event{
		ID: threadID + "-e1", ThreadID: threadID, Channel: event.ChannelLive, ActorID: "u-a",
		ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ingest(ctx, event.Event{
		ID: threadID + "-e2", ThreadID: threadID, Channel: event.ChannelLive, ActorID: "u-b",
		ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage, Text: "为什么叫他 A？",
		OccurredAt: now.Add(time.Second), ReceivedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, threadID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if stats := requireDryRunStats(t, a); stats.Sent != 1 || stats.Attempts != 1 {
		t.Fatalf("PG 全链路应发送一条：%+v", stats)
	}
	snaps, err := a.Stores.Contexts.ListSnapshots(ctx, threadID, 1)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("PG 上下文快照缺失：%v", err)
	}
	if !strings.Contains(snaps[0].Rendered, "以后叫我 A") {
		t.Fatalf("PG 上下文缺少原始事件：%s", snaps[0].Rendered)
	}
}

func TestPostgresHistoricalDMsDoNotSend(t *testing.T) {
	if os.Getenv("FISH_REFACTOR_DSN") == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 私信回填测试")
	}
	ctx := context.Background()
	cfg := postgresTestConfig(t)
	cfg.Action.AutoApproveDM = true
	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	now := time.Now().UTC()
	peer := "viewer-" + now.Format("150405.000000000")
	threadID := "dm:" + cfg.Identity.SelfID + ":" + peer
	ingest := func(id string, occurredAt time.Time) {
		t.Helper()
		_, err := a.Ingest(ctx, event.MarkDMInboundEligible(event.Event{
			ID: id, ThreadID: threadID, Channel: event.ChannelDM, Kind: event.KindMessage,
			ActorID: peer, AddresseeID: cfg.Identity.SelfID, Scope: event.ScopeUserPrivate,
			Text: "鱼在吗？", OccurredAt: occurredAt, ReceivedAt: now, Salience: 1,
		}, cfg.Identity.SelfID, peer, id))
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, threadID); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	oldID := threadID + "-history"
	ingest(oldID, now.Add(-24*time.Hour))
	if _, err := a.Stores.Events.Get(ctx, oldID); err != nil {
		t.Fatalf("补拉历史消息应落库：%v", err)
	}
	if stats := requireDryRunStats(t, a); stats.Attempts != 0 {
		t.Fatalf("补拉历史消息不应投递：%+v", stats)
	}
	freshID := threadID + "-fresh"
	ingest(freshID, now)
	lister := a.Stores.Actions.(action.Lister)
	confirmed, err := lister.ListActions(ctx, action.StatusAcked, 50)
	if err != nil {
		t.Fatal(err)
	}
	stats := requireDryRunStats(t, a)
	for _, act := range confirmed {
		if act.ThreadID == threadID && act.ReplyToEventID == freshID && stats.Sent == 1 && stats.Attempts == 1 {
			return
		}
	}
	t.Fatalf("新私信应仅模拟投递一次：%+v", stats)
}

func requireDryRunStats(t *testing.T, a *App) dryrun.Stats {
	t.Helper()
	stats, ok := a.DryRunStats()
	if !ok {
		t.Fatal("应用未装配模拟发送器")
	}
	return stats
}

func TestPostgresRestartDoesNotResend(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 重启测试")
	}
	t.Setenv("FISH_REFACTOR_DSN", dsn)
	ctx := context.Background()
	cfg := postgresTestConfig(t)
	cfg.Action.AutoApproveLive = true
	now := time.Now().UTC().Truncate(time.Microsecond)
	threadID := "room-pg-restart-" + now.Format("20060102150405.000000")
	first, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []event.Event{
		{ID: threadID + "-1", ThreadID: threadID, Channel: event.ChannelLive, ActorID: "u-a",
			ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now, ReceivedAt: now},
		{ID: threadID + "-2", ThreadID: threadID, Channel: event.ChannelLive, ActorID: "u-b",
			ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage, Text: "为什么叫他 A？",
			OccurredAt: now.Add(time.Second), ReceivedAt: now.Add(time.Second)},
	} {
		if _, err := first.Ingest(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Room.Wait(ctx, threadID); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(ctx)
	if err := second.Room.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	lister := second.Stores.Actions.(action.Lister)
	actions, err := lister.ListActions(ctx, action.StatusAcked, 100)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, act := range actions {
		if act.ThreadID == threadID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("重启后同一线程应只有一个 acked 动作，实际 %d", count)
	}
}

func TestPostgresRunStartupWarmRestoresScene(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 启动恢复测试")
	}
	t.Setenv("FISH_REFACTOR_DSN", dsn)
	ctx := context.Background()
	cfg := postgresTestConfig(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	threadID := "room-pg-warm-" + now.Format("20060102150405.000000")
	first, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []event.Event{
		{ID: threadID + "-1", ThreadID: threadID, Channel: event.ChannelLive, ActorID: "u-a",
			ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now, ReceivedAt: now},
		{ID: threadID + "-2", ThreadID: threadID, Channel: event.ChannelLive, ActorID: "u-b",
			ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage, Text: "为什么叫他 A？",
			OccurredAt: now.Add(time.Second), ReceivedAt: now.Add(time.Second)},
	} {
		if _, err := first.Ingest(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Room.Wait(ctx, threadID); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}

	second, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- second.Run(runCtx, time.Hour) }()
	waitFor(t, 5*time.Second, func() bool {
		if second.Room.ActorCount() == 0 {
			return false
		}
		sc, err := second.Room.Snapshot(ctx, threadID)
		return err == nil && len(sc.Aliases) > 0 && len(scene.OpenQuestionsFor(sc)) > 0
	})
	select {
	case <-second.WarmDone():
	case <-time.After(5 * time.Second):
		t.Fatal("生产 Run 未完成启动恢复")
	}
	select {
	case <-second.Started():
	case <-time.After(5 * time.Second):
		t.Fatal("生产 Run 未完成启动")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("生产 Run 退出错误：%v", err)
	}
	if err := second.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresViewerMemoryExtractAndContextInjection(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 观众记忆注入测试")
	}
	t.Setenv("FISH_REFACTOR_DSN", dsn)
	ctx := context.Background()
	cfg := postgresTestConfig(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	threadID := "room-pg-viewer-" + now.Format("20060102150405.000000")
	viewerID := threadID + "-viewer"
	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if cursor, ok := a.Stores.Memory.(memory.ExtractionCursorStore); ok {
		last, err := a.Stores.Events.LastSeq(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := cursor.SaveMemoryExtractSeq(ctx, "events", last); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []event.Event{
		{ID: threadID + "-pref", ThreadID: threadID, Channel: event.ChannelLive, ActorID: viewerID,
			ActorName: "猫猫", Kind: event.KindMessage, Text: "我喜欢猫", OccurredAt: now, ReceivedAt: now},
	} {
		if _, err := a.Ingest(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Room.Wait(ctx, threadID); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ingest(ctx, event.Event{
		ID: threadID + "-q", ThreadID: threadID, Channel: event.ChannelLive, ActorID: viewerID,
		ActorName: "猫猫", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "我喜欢什么？", OccurredAt: now.Add(time.Second), ReceivedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, threadID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := a.Stores.Contexts.ListSnapshots(ctx, threadID, 5)
	if err != nil || len(snaps) == 0 {
		t.Fatalf("PG 上下文缺失：%v", err)
	}
	found := false
	for _, snapshot := range snaps {
		if strings.Contains(snapshot.Rendered, "我喜欢猫") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("PG 提炼偏好未回注上下文：%+v", snaps)
	}
	profile, err := a.Stores.Viewer.GetProfile(ctx, event.ScopeRoom, threadID, viewerID)
	if err != nil || !strings.Contains(profile.Summary, "喜欢猫") {
		t.Fatalf("PG 观众档案未更新：%+v %v", profile, err)
	}
}

func postgresTestConfig(t *testing.T) configv2.Config {
	t.Helper()
	dir := t.TempDir()
	personaDir := filepath.Join(dir, "persona")
	if err := os.MkdirAll(personaDir, 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"meta.yaml":  "name: integration\nversion: v1\nchannels: [live, dm]\n",
		"soul.md":    "你是测试鱼。",
		"rules.md":   "事实高于人格。",
		"samples.md": "嗯。",
		"context.md": "## live\n短句。\n## dm\n可以长一点。\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(personaDir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := configv2.Default()
	cfg.Persona.Dir = personaDir
	cfg.Web.Enabled = false
	cfg.LLM.Enabled = false
	cfg.Action.DryRun = true
	cfg.Context.MaxPromptTokens = 3000
	return cfg
}
