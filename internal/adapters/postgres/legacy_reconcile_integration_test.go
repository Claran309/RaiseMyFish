package postgres

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/legacy"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/viewer"
)

func TestPostgresLegacyReconcileAndIncrementalImport(t *testing.T) {
	ctx := context.Background()
	target := integrationStore(t)
	defer target.Close()

	// 在同一隔离测试实例内创建独立 schema 模拟旧库，测完清理，绝不触碰正式库。
	legacySchema := fmt.Sprintf("legacy_src_%d", time.Now().UnixNano())
	if err := target.DB.WithContext(ctx).Exec("CREATE SCHEMA " + legacySchema).Error; err != nil {
		t.Fatalf("创建临时旧库 schema 失败：%v", err)
	}
	defer func() {
		_ = target.DB.WithContext(context.Background()).Exec("DROP SCHEMA IF EXISTS " + legacySchema + " CASCADE").Error
	}()

	legacyDSN := os.Getenv("FISH_REFACTOR_DSN")
	sep := "?"
	for i := 0; i < len(legacyDSN); i++ {
		if legacyDSN[i] == '?' {
			sep = "&"
			break
		}
	}
	legacyStore, err := Open(ctx, legacyDSN+sep+"search_path="+legacySchema, 10*time.Second, PoolOptions{})
	if err != nil {
		t.Fatalf("连接临时旧库 schema 失败：%v", err)
	}
	defer legacyStore.Close()

	// 建立与旧版一致的最小表结构（只放脱敏夹具数据）。
	ddl := []string{
		`CREATE TABLE events (
			id TEXT PRIMARY KEY,
			channel TEXT NOT NULL,
			dir TEXT NOT NULL,
			session TEXT NOT NULL DEFAULT '',
			from_id TEXT NOT NULL DEFAULT '',
			from_name TEXT NOT NULL DEFAULT '',
			text TEXT NOT NULL DEFAULT '',
			private BOOLEAN NOT NULL DEFAULT FALSE,
			at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE memory_records (
			id TEXT PRIMARY KEY,
			source TEXT NOT NULL DEFAULT 'content',
			kind TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			importance DOUBLE PRECISION NOT NULL DEFAULT 0.5,
			confidence DOUBLE PRECISION NOT NULL DEFAULT 0.6,
			private BOOLEAN NOT NULL DEFAULT FALSE,
			channel TEXT NOT NULL DEFAULT '',
			session TEXT NOT NULL DEFAULT '',
			event_ids TEXT[] NOT NULL DEFAULT '{}',
			archived BOOLEAN NOT NULL DEFAULT FALSE,
			from_id TEXT,
			from_name TEXT,
			asserted_by_id TEXT,
			asserted_by_name TEXT,
			subject TEXT,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE viewer_profiles (
			uid TEXT PRIMARY KEY,
			name TEXT NOT NULL DEFAULT '',
			hits INT NOT NULL DEFAULT 0,
			replies INT NOT NULL DEFAULT 0,
			profile_summary TEXT NOT NULL DEFAULT '',
			profile_summary_stable TEXT NOT NULL DEFAULT '',
			profile_summary_recent TEXT NOT NULL DEFAULT '',
			profile_summary_source_ids JSONB NOT NULL DEFAULT '[]'::jsonb
		)`,
		`CREATE TABLE memory_entities (
			id TEXT PRIMARY KEY,
			uid TEXT
		)`,
		`CREATE TABLE memory_relations (
			from_entity_id TEXT NOT NULL,
			to_entity_id TEXT NOT NULL,
			predicate TEXT NOT NULL,
			confidence DOUBLE PRECISION NOT NULL DEFAULT 0.7,
			source_event_ids TEXT[] NOT NULL DEFAULT '{}'
		)`,
	}
	for _, stmt := range ddl {
		if err := legacyStore.DB.WithContext(ctx).Exec(stmt).Error; err != nil {
			t.Fatalf("初始化临时旧库表失败：%v", err)
		}
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := fmt.Sprintf("%d", now.UnixNano())
	uidRecovered := "u-rec-" + suffix
	uidHost := "u-host-" + suffix
	uidExisting := "u-exist-" + suffix
	uidDM := "u-dm-" + suffix
	uidMixed := "u-mix-" + suffix
	uidNoSrc := "u-nosrc-" + suffix

	// 写入脱敏历史事件（含一条未被任何记忆或档案引用的无关事件，验证按需查询且不回灌入站）。
	if err := legacyStore.DB.WithContext(ctx).Exec(`INSERT INTO events(id,channel,dir,session,from_id,from_name,text,private,at) VALUES
		(?,?,?,?,?,?,?,?,?),
		(?,?,?,?,?,?,?,?,?),
		(?,?,?,?,?,?,?,?,?),
		(?,?,?,?,?,?,?,?,?),
		(?,?,?,?,?,?,?,?,?)`,
		"ev-pub-"+suffix, "live", "in", "live:99", uidRecovered, "观众甲", "我答应周末分享攻略", false, now.Add(-2*time.Hour),
		"ev-host-"+suffix, "live", "in", "live:99", uidHost, "主持人乙", "观众丙是观众丁的妈妈，大家别叫错", false, now.Add(-2*time.Hour),
		"ev-dm-"+suffix, "dm", "in", "self:"+uidDM, uidDM, "私信用户", "SECRET_PG_DM_EVENT", true, now.Add(-2*time.Hour),
		"ev-mix-pub-"+suffix, "live", "in", "live:99", uidMixed, "混合观众", "今天来打卡", false, now.Add(-2*time.Hour),
		"ev-unused-"+suffix, "live", "in", "live:99", "u-unused", "路人", "无关闲聊", false, now.Add(-2*time.Hour),
	).Error; err != nil {
		t.Fatal(err)
	}

	// 写入旧库记忆与观众档案。
	if err := legacyStore.DB.WithContext(ctx).Exec(`INSERT INTO memory_records
		(id,source,kind,title,summary,importance,confidence,private,channel,session,event_ids,archived,from_id,from_name,asserted_by_id,asserted_by_name,subject,created_at) VALUES
		(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?),
		(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?),
		(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?),
		(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"m-rec-"+suffix, "owner_direct", "promise", "周末分享攻略", "我答应周末分享攻略", 0.85, 0.9, false, "live", "live:99", stringArray{"ev-pub-" + suffix}, false, "", "", "", "", "viewer", now.Add(-time.Hour),
		"m-host-"+suffix, "content", "fact", "房间关系", "观众丙是观众丁的妈妈，大家别叫错", 0.9, 0.9, false, "live", "live:99", stringArray{"ev-host-" + suffix}, false, "", "", "", "", "", now.Add(-time.Hour),
		"m-dm-"+suffix, "owner_direct", "fact", "私密偏好", "我养了一只叫PG_PRIVATE_PET的橘猫", 0.8, 0.9, false, "live", "", stringArray{"ev-dm-" + suffix}, false, uidDM, "私信用户", "", "", "viewer", now.Add(-time.Hour),
		"m-noev-"+suffix, "content", "fact", "无证据条目", "喜欢喝柠檬茶", 0.6, 0.6, false, "live", "live:99", stringArray{}, false, "", "", "", "", "", now.Add(-time.Hour),
	).Error; err != nil {
		t.Fatal(err)
	}
	if err := legacyStore.DB.WithContext(ctx).Exec(`INSERT INTO viewer_profiles(uid,name,hits,replies,profile_summary,profile_summary_stable,profile_summary_recent,profile_summary_source_ids) VALUES
		(?,?,?,?,?,?,?,?::jsonb),
		(?,?,?,?,?,?,?,?::jsonb),
		(?,?,?,?,?,?,?,?::jsonb),
		(?,?,?,?,?,?,?,?::jsonb),
		(?,?,?,?,?,?,?,?::jsonb)`,
		uidExisting, "旧昵称", 5, 2, "旧摘要", "旧稳定事实", "", `[]`,
		uidRecovered, "观众甲", 4, 1, "爱分享攻略", "周末常看直播", "最近在写攻略", fmt.Sprintf(`["ev-pub-%s"]`, suffix),
		uidDM, "私信用户", 2, 1, "私信侧写摘要", "私信稳定事实", "", fmt.Sprintf(`["ev-dm-%s"]`, suffix),
		uidMixed, "混合观众", 3, 1, "混合来源侧写", "混合稳定事实", "", fmt.Sprintf(`["ev-mix-pub-%s","ev-dm-%s"]`, suffix, suffix),
		uidNoSrc, "缺来源观众", 3, 0, "缺来源摘要", "", "", `[]`,
	).Error; err != nil {
		t.Fatal(err)
	}

	// 在目标 V2 库预置已有观众档案，验证增量导入保留现有档案。
	if err := target.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID: uidExisting, Scope: event.ScopeRoom, DisplayName: "现役人工核对昵称",
		Summary: "现役正式档案摘要", StableFacts: []string{"现役已有事实"}, Confidence: 0.95, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// 统计导入前 V2 入站事件表行数，验证历史事件绝不回灌入站。
	var eventsBefore int64
	if err := target.DB.WithContext(ctx).Raw(`SELECT count(*) FROM event_log`).Scan(&eventsBefore).Error; err != nil {
		t.Fatal(err)
	}

	// 脱敏人工人格记忆文件。
	personaPath := filepath.Join(t.TempDir(), "soul-memories.md")
	if err := os.WriteFile(personaPath, []byte(fmt.Sprintf(`schema: soul-memories/v1
entries:
  - title: 核心设定-%s
    summary: 核心规则-%s：不要说禁用词
    importance: 1
    subject: fish
    source: manual
    visibility: public
    manual: true
`, suffix, suffix)), 0600); err != nil {
		t.Fatal(err)
	}

	src := legacy.CompositeSource{
		Base:         NewLegacySource(legacyStore.DB),
		PersonaFiles: []string{personaPath},
	}

	// 验证 LegacySource 按需查询 events（不拉取未引用的 ev-unused）。
	ds, err := src.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := ds.Events["ev-unused-"+suffix]; leaked {
		t.Fatalf("LegacySource 不应全表拉取未引用的历史事件")
	}
	if len(ds.Events) != 4 {
		t.Fatalf("按需加载的历史事件数量应为 4，实际 %d", len(ds.Events))
	}

	importer, err := legacy.NewImporter(src, target.Memory, target.Viewer, target.LegacyImport, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	// 1) 预演
	dryReport, err := importer.Run(ctx, legacy.Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	// 2) 正式导入
	liveReport, err := importer.Run(ctx, legacy.Options{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanCtx := context.Background()
		for _, d := range liveReport.Decisions {
			if d.TargetType == "memory" && d.TargetID != "" {
				_ = target.DB.WithContext(cleanCtx).Exec(`DELETE FROM memory_evidence WHERE memory_id=?`, d.TargetID).Error
				_ = target.DB.WithContext(cleanCtx).Exec(`DELETE FROM memory_item WHERE id=?`, d.TargetID).Error
			}
			if d.SourceKey != "" {
				_ = target.DB.WithContext(cleanCtx).Exec(`DELETE FROM legacy_import_record WHERE id=?`, d.SourceKey).Error
			}
		}
		for _, uid := range []string{uidRecovered, uidHost, uidExisting, uidDM, uidMixed, uidNoSrc} {
			_ = target.DB.WithContext(cleanCtx).Exec(`DELETE FROM viewer_profile WHERE owner_id=?`, uid).Error
		}
	}()
	if !reflect.DeepEqual(dryReport.Decisions, liveReport.Decisions) {
		t.Fatalf("PostgreSQL 预演与正式导入决策不一致：\ndry=%+v\nlive=%+v", dryReport.Decisions, liveReport.Decisions)
	}

	// 验证目标库入站事件表行数零变化（绝不回灌入站）。
	var eventsAfter int64
	if err := target.DB.WithContext(ctx).Raw(`SELECT count(*) FROM event_log`).Scan(&eventsAfter).Error; err != nil {
		t.Fatal(err)
	}
	if eventsAfter != eventsBefore {
		t.Fatalf("历史事件被错误回灌入站表：before=%d after=%d", eventsBefore, eventsAfter)
	}

	// 验证已有档案被保留，公开来源观众可导入，私信/混合/缺来源观众零公开写入。
	gotExisting, err := target.Viewer.GetProfile(ctx, event.ScopeRoom, "", uidExisting)
	if err != nil || gotExisting.DisplayName != "现役人工核对昵称" || gotExisting.Summary != "现役正式档案摘要" {
		t.Fatalf("PostgreSQL 现有观众档案未被保留：%+v %v", gotExisting, err)
	}
	gotPubViewer, err := target.Viewer.GetProfile(ctx, event.ScopeRoom, "", uidRecovered)
	if err != nil || gotPubViewer.Summary != "爱分享攻略" {
		t.Fatalf("PostgreSQL 公开来源观众未导入：%+v %v", gotPubViewer, err)
	}
	for _, blocked := range []string{uidDM, uidMixed, uidNoSrc} {
		if leaked, err := target.Viewer.GetProfile(ctx, event.ScopeRoom, "", blocked); err != viewer.ErrNotFound {
			t.Fatalf("PostgreSQL 私信/混合/缺来源观众 %s 泄漏到公开房间档案：%+v %v", blocked, leaked, err)
		}
	}

	// 验证私密事件升级后的记忆在公开搜索中完全隔离，但在本人私信可见。
	pubSearch, err := target.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:99"},
		ThreadID: "live:99", Text: "PG_PRIVATE_PET", Now: now, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range pubSearch {
		if hit.Item.OwnerID == uidDM || strings.Contains(hit.Item.Content, "PG_PRIVATE_PET") || hit.Item.Scope == event.ScopeUserPrivate {
			t.Fatalf("PostgreSQL 私密来源记忆泄漏到公开检索：%+v", hit)
		}
	}
	dmSearch, err := target.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:self:" + uidDM, ActorID: uidDM, Private: true},
		OwnerID:  uidDM, ThreadID: "dm:self:" + uidDM, Text: "PG_PRIVATE_PET", Now: now, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	foundPrivate := false
	for _, hit := range dmSearch {
		if hit.Item.OwnerID == uidDM && strings.Contains(hit.Item.Content, "PG_PRIVATE_PET") && hit.Item.Scope == event.ScopeUserPrivate {
			foundPrivate = true
		}
	}
	if !foundPrivate {
		t.Fatalf("本人私信未检索到升级后的私密来源记忆：%+v", dmSearch)
	}

	// 模拟人工修改已导入的恢复归属记忆，再重跑导入：必须保留人工更正且零重复。
	var recDecision legacy.Decision
	for _, d := range liveReport.Decisions {
		if d.SourceID == "m-rec-"+suffix {
			recDecision = d
		}
	}
	if recDecision.Action != "import" || recDecision.OwnerID != uidRecovered || recDecision.TargetID == "" {
		t.Fatalf("PostgreSQL 公开来源恢复归属失败：%+v", recDecision)
	}
	edited, err := target.Memory.Get(ctx, recDecision.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	edited.Content = "人工更正后的周末攻略承诺"
	if _, err := target.Memory.Upsert(ctx, edited); err != nil {
		t.Fatal(err)
	}

	rerunReport, err := importer.Run(ctx, legacy.Options{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if rerunReport.MemoriesKept != 0 || rerunReport.PersonaKept != 0 || rerunReport.ViewersKept != 0 {
		t.Fatalf("PostgreSQL 重跑产生了重复导入：%+v", rerunReport)
	}
	gotAfterRerun, err := target.Memory.Get(ctx, recDecision.TargetID)
	if err != nil || gotAfterRerun.Content != "人工更正后的周末攻略承诺" {
		t.Fatalf("PostgreSQL 重跑覆盖了人工更正：%+v %v", gotAfterRerun, err)
	}
}

func TestPostgresLegacyViewerMissingSourceColumnStaysInReview(t *testing.T) {
	ctx := context.Background()
	target := integrationStore(t)
	defer target.Close()

	legacySchema := fmt.Sprintf("legacy_old_viewer_%d", time.Now().UnixNano())
	if err := target.DB.WithContext(ctx).Exec("CREATE SCHEMA " + legacySchema).Error; err != nil {
		t.Fatalf("创建临时旧库 schema 失败：%v", err)
	}
	defer func() {
		_ = target.DB.WithContext(context.Background()).Exec("DROP SCHEMA IF EXISTS " + legacySchema + " CASCADE").Error
	}()

	legacyDSN := os.Getenv("FISH_REFACTOR_DSN")
	sep := "?"
	if strings.Contains(legacyDSN, "?") {
		sep = "&"
	}
	legacyStore, err := Open(ctx, legacyDSN+sep+"search_path="+legacySchema, 10*time.Second, PoolOptions{})
	if err != nil {
		t.Fatalf("连接临时旧库 schema 失败：%v", err)
	}
	defer legacyStore.Close()

	// 故意建不含 profile_summary_source_ids 列的旧 schema。
	if err := legacyStore.DB.WithContext(ctx).Exec(`CREATE TABLE viewer_profiles (
		uid TEXT PRIMARY KEY,
		name TEXT NOT NULL DEFAULT '',
		hits INT NOT NULL DEFAULT 0,
		replies INT NOT NULL DEFAULT 0,
		profile_summary TEXT NOT NULL DEFAULT ''
	)`).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := fmt.Sprintf("%d", now.UnixNano())
	uidOld := "u-old-schema-" + suffix
	uidKeep := "u-old-keep-" + suffix

	if err := legacyStore.DB.WithContext(ctx).Exec(`INSERT INTO viewer_profiles(uid,name,hits,replies,profile_summary) VALUES
		(?,?,?,?,?),
		(?,?,?,?,?)`,
		uidOld, "旧表观众", 4, 1, "无法核实来源的旧侧写",
		uidKeep, "旧昵称", 4, 1, "旧摘要",
	).Error; err != nil {
		t.Fatal(err)
	}
	if err := target.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID: uidKeep, Scope: event.ScopeRoom, DisplayName: "正式保留昵称",
		Summary: "正式保留摘要", Confidence: 0.95, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	importer, err := legacy.NewImporter(NewLegacySource(legacyStore.DB), target.Memory, target.Viewer, target.LegacyImport, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	dryReport, err := importer.Run(ctx, legacy.Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	liveReport, err := importer.Run(ctx, legacy.Options{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanCtx := context.Background()
		for _, d := range liveReport.Decisions {
			if d.SourceKey != "" {
				_ = target.DB.WithContext(cleanCtx).Exec(`DELETE FROM legacy_import_record WHERE id=?`, d.SourceKey).Error
			}
		}
		for _, uid := range []string{uidOld, uidKeep} {
			_ = target.DB.WithContext(cleanCtx).Exec(`DELETE FROM viewer_profile WHERE owner_id=?`, uid).Error
		}
	}()
	if !reflect.DeepEqual(dryReport.Decisions, liveReport.Decisions) {
		t.Fatalf("旧 schema 预演与正式导入决策不一致：\ndry=%+v\nlive=%+v", dryReport.Decisions, liveReport.Decisions)
	}
	if !strings.Contains(strings.Join(liveReport.Schema.Tables["viewer_profiles"].Missing, ","), "profile_summary_source_ids") {
		t.Fatalf("Schema 报告未显式暴露缺失 profile_summary_source_ids：%+v", liveReport.Schema.Tables["viewer_profiles"])
	}
	if liveReport.ViewersKept != 0 || liveReport.ViewersSkipped != 1 || liveReport.PreservedExisting != 1 {
		t.Fatalf("旧 schema 缺来源列统计不符合预期：%+v", liveReport)
	}
	if leaked, err := target.Viewer.GetProfile(ctx, event.ScopeRoom, "", uidOld); err != viewer.ErrNotFound {
		t.Fatalf("旧 schema 缺来源列观众不得写入公开房间：%+v %v", leaked, err)
	}
	if kept, err := target.Viewer.GetProfile(ctx, event.ScopeRoom, "", uidKeep); err != nil || kept.Summary != "正式保留摘要" {
		t.Fatalf("旧 schema 场景下已有正式档案未被保留：%+v %v", kept, err)
	}
}
