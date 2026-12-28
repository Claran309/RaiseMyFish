package legacy_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/legacy"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/viewer"
)

func TestDryRunAndQualityGatedImport(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 19, 0, 0, 0, time.UTC)
	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	backend.Now = func() time.Time { return now }
	source := fakeSource{data: legacy.Dataset{
		Events: map[string]legacy.EventRecord{
			"e1": {ID: "e1", Channel: "live", Direction: "in", Session: "live:1", FromID: "u1", FromName: "甲", Text: "我喜欢猫", Private: false},
		},
		Memories: []legacy.MemoryRecord{
			{ID: "m1", Kind: "preference", Content: "我喜欢猫", OwnerID: "u1",
				ThreadID: "live:1", Scope: event.ScopeRoom, Confidence: 0.9, Importance: 0.8,
				SourceEventIDs: []string{"e1"}},
			{ID: "m2", Kind: "preference", Content: "我喜欢猫", OwnerID: "u1",
				ThreadID: "live:1", Scope: event.ScopeRoom, Confidence: 0.9, Importance: 0.8,
				SourceEventIDs: []string{"e2"}},
			{ID: "m3", Kind: "preference", Content: "哈哈哈 随便说说", OwnerID: "u2",
				ThreadID: "live:1", Scope: event.ScopeRoom, Confidence: 0.9, Importance: 0.8},
			{ID: "m4", Kind: "fact", Content: "我喜欢狗", OwnerID: "u-secret",
				ThreadID: "dm:secret", Scope: event.ScopeUserPrivate, Confidence: 0.9, Importance: 0.8},
		},
		Viewers: []legacy.ViewerRecord{
			{OwnerID: "u1", DisplayName: "甲", Scope: event.ScopeRoom,
				Summary: "自述喜欢猫", StableFacts: []string{"我喜欢猫"}, Confidence: 0.8,
				SourceEventIDs: []string{"e1"}},
			{OwnerID: "u-secret", DisplayName: "秘密", Scope: event.ScopeUserPrivate,
				ThreadID: "dm:secret", Summary: "私信档案", StableFacts: []string{"喜欢狗"}, Confidence: 0.8},
		},
		Relations: []legacy.RelationRecord{
			{FromUID: "u1", ToUID: "u2", Predicate: "friend", Confidence: 0.7},
		},
		Schema: legacy.SchemaReport{Tables: map[string]legacy.TableSchema{
			"memory_records":   {Present: true, Loaded: true, Columns: []string{"id", "kind"}},
			"viewer_profiles":  {Present: true, Loaded: true, Columns: []string{"uid", "name"}},
			"memory_relations": {Present: true, Loaded: false, Missing: []string{"source_event_ids"}},
		}},
	}}
	importer, err := legacy.NewImporter(source, backend.Memory, backend.Viewer, backend.LegacyImport,
		func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	report, err := importer.Run(ctx, legacy.Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.DryRun || report.MemoriesKept != 2 || report.Duplicates != 1 ||
		report.Quarantined == 0 || report.ViewersKept != 2 || report.RelationsKept != 1 {
		t.Fatalf("dry-run 报告错误：%+v", report)
	}
	if !report.Schema.Tables["memory_records"].Loaded ||
		len(report.Schema.Tables["memory_relations"].Missing) != 1 {
		t.Fatalf("dry-run 未显式报告旧库 schema 缺字段：%+v", report.Schema)
	}
	items, _ := backend.Memory.ListRecentByOwner(ctx, "u1", now.Add(-time.Hour), 20)
	if len(items) != 0 {
		t.Fatalf("dry-run 不得写库：%+v", items)
	}

	report, err = importer.Run(ctx, legacy.Options{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if report.MemoriesKept != 2 || report.Duplicates != 1 {
		t.Fatalf("正式导入统计错误：%+v", report)
	}
	items, err = backend.Memory.ListRecentByOwner(ctx, "u1", now.Add(-time.Hour), 20)
	if err != nil || len(items) != 1 || items[0].Content != "我喜欢猫" ||
		items[0].ThreadID != "" {
		t.Fatalf("高质量偏好未导入：%+v %v", items, err)
	}
	noise, _ := backend.Memory.ListRecentByOwner(ctx, "u2", now.Add(-time.Hour), 20)
	if len(noise) != 0 {
		t.Fatalf("低质量垃圾不得进入长期事实：%+v", noise)
	}
	if _, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "", "u1"); err != nil {
		t.Fatalf("公开观众档案未导入：%v", err)
	}
	if _, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "live:1", "u1"); err != viewer.ErrNotFound {
		t.Fatalf("无线程旧导入档案不得泄漏到真实房间查询：%v", err)
	}
	profile, _ := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "", "u1")
	foundRelation := false
	for _, fact := range profile.StableFacts {
		foundRelation = foundRelation || strings.Contains(fact, "friend")
	}
	if !foundRelation {
		t.Fatalf("旧关系未导入观众事实：%+v", profile)
	}
	if _, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "live:1", "u-secret"); err != viewer.ErrNotFound {
		t.Fatalf("DM 档案不得以 room scope 可见：%v", err)
	}
	results, err := backend.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:1"},
		ThreadID: "live:1", Text: "喜欢狗", Now: now, Limit: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if result.Item.OwnerID == "u-secret" || strings.Contains(result.Item.Content, "狗") {
			t.Fatalf("DM 迁移记忆泄漏到公开搜索：%+v", results)
		}
	}
}

type fakeSource struct{ data legacy.Dataset }

func (s fakeSource) Load(context.Context) (legacy.Dataset, error) { return s.data, nil }
