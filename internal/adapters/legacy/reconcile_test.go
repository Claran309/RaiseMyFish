package legacy_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/legacy"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/viewer"
)

func TestReconcileSanitizedFixturesDryRunImportRerunAndIsolation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	backend.Now = func() time.Time { return now }

	// 预置目标库已有记录，验证增量导入保留现有档案、人工更正、归档与私密范围。
	if err := backend.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID:     "u-existing",
		Scope:       event.ScopeRoom,
		DisplayName: "新系统已更新昵称",
		Summary:     "人工核对后的观众档案摘要",
		StableFacts: []string{"已有稳定事实"},
		Confidence:  0.95,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}

	// 预置三条已存在于目标库的记忆：人工更正、已归档、已收紧私密。
	manualEditedID := "legacy-manual-target-1"
	if err := backend.LegacyImport.SaveLegacyImport(ctx, legacy.Provenance{
		ID: "legacy-memory:m-manual-edit", SourceTable: "memory_records", SourceID: "m-manual-edit",
		TargetType: "memory", TargetID: manualEditedID, Status: "imported", ImportedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Memory.Upsert(ctx, memory.Item{
		ID: manualEditedID, Kind: memory.KindFact, Scope: event.ScopeRoom, OwnerID: "u-alpha", ThreadID: "live:100",
		Content: "人工更正后的正式事实", Authority: memory.AuthorityFact, Status: memory.StatusActive,
		Importance: 0.9, Confidence: 0.95, Strength: 1, ValidFrom: now.Add(-time.Hour), CreatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	archivedTargetID := "legacy-archived-target-1"
	if err := backend.LegacyImport.SaveLegacyImport(ctx, legacy.Provenance{
		ID: "legacy-memory:m-existing-archived", SourceTable: "memory_records", SourceID: "m-existing-archived",
		TargetType: "memory", TargetID: archivedTargetID, Status: "imported", ImportedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Memory.Upsert(ctx, memory.Item{
		ID: archivedTargetID, Kind: memory.KindPreference, Scope: event.ScopeRoom, OwnerID: "u-alpha", ThreadID: "live:100",
		Content: "我喜欢红茶", Authority: memory.AuthorityFact, Status: memory.StatusArchived,
		Importance: 0.7, Confidence: 0.8, Strength: 0.2, ValidFrom: now.Add(-time.Hour), CreatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	privateTargetID := "legacy-private-target-1"
	if err := backend.LegacyImport.SaveLegacyImport(ctx, legacy.Provenance{
		ID: "legacy-memory:m-existing-private", SourceTable: "memory_records", SourceID: "m-existing-private",
		TargetType: "memory", TargetID: privateTargetID, Status: "imported", ImportedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Memory.Upsert(ctx, memory.Item{
		ID: privateTargetID, Kind: memory.KindFact, Scope: event.ScopeUserPrivate, OwnerID: "u-secret",
		ThreadID: "dm:self:u-secret", Content: "仅私信可见的个人备注", Authority: memory.AuthorityFact,
		Status: memory.StatusActive, Importance: 0.8, Confidence: 0.9, Strength: 1,
		ValidFrom: now.Add(-time.Hour), CreatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// 脱敏人工人格记忆文件（不含任何真实昵称）。
	personaPath := filepath.Join(t.TempDir(), "soul-memories.md")
	personaYAML := `schema: soul-memories/v1
entries:
  - title: 核心边界规则
    summary: 聊天边界：不要说禁用词，保持温和称呼
    importance: 1
    valid_from: 2026-11-20T00:00:00Z
    subject: fish
    source: manual
    visibility: public
    manual: true
  - title: 私密草稿缺线程
    summary: SECRET_PERSONA_TOKEN_NEVER_LEAK
    importance: 0.9
    subject: owner
    source: manual
    visibility: private
    manual: true
  - title: 实时短句问候
    summary: 直播画面是啥
    importance: 0.8
    subject: owner
    source: owner_direct
    visibility: public
    from_id: u-owner
    from_name: 房主甲
`
	if err := os.WriteFile(personaPath, []byte(personaYAML), 0600); err != nil {
		t.Fatal(err)
	}

	baseSource := fakeSource{data: legacy.Dataset{
		Events: map[string]legacy.EventRecord{
			"ev-pub-self": {
				ID: "ev-pub-self", Channel: "live", Direction: "in", Session: "live:100",
				FromID: "u-recovered", FromName: "观众甲", Text: "我答应周五一起看新地图", Private: false,
			},
			"ev-pub-host-about-other": {
				ID: "ev-pub-host-about-other", Channel: "live", Direction: "in", Session: "live:100",
				FromID: "u-host", FromName: "主持人乙", Text: "观众丙是观众丁的妈妈，大家别叫错称呼", Private: false,
			},
			"ev-pub-multi-1": {
				ID: "ev-pub-multi-1", Channel: "live", Direction: "in", Session: "live:100",
				FromID: "u-multi-1", FromName: "观众戊", Text: "我喜欢拼图", Private: false,
			},
			"ev-pub-multi-2": {
				ID: "ev-pub-multi-2", Channel: "live", Direction: "in", Session: "live:100",
				FromID: "u-multi-2", FromName: "观众己", Text: "我也喜欢", Private: false,
			},
			"ev-dm-secret": {
				ID: "ev-dm-secret", Channel: "dm", Direction: "in", Session: "self:u-dm",
				FromID: "u-dm", FromName: "私信用户", Text: "SECRET_DM_PHRASE_991", Private: true,
			},
			"ev-pub-beta": {
				ID: "ev-pub-beta", Channel: "live", Direction: "in", Session: "live:100",
				FromID: "u-beta", FromName: "观众庚", Text: "我常玩单机解谜游戏", Private: false,
			},
		},
		Memories: []legacy.MemoryRecord{
			// 1. 缺 OwnerID，但单一公开入站事件为第一人称承诺 -> 公开来源恢复归属 + 高优先导入。
			{
				ID: "m-recover-promise", Kind: "promise", Content: "我答应周五一起看新地图",
				Source: "owner_direct", Subject: "viewer", Scope: event.ScopeRoom, ThreadID: "live:100",
				Confidence: 0.85, Importance: 0.8, SourceEventIDs: []string{"ev-pub-self"},
			},
			// 2. 缺 OwnerID，单一公开事件是主持人口吻谈论第三方关系 -> 严禁把主持人 UID 当成被谈论对象 UID！
			{
				ID: "m-speaker-not-subject", Kind: "fact", Content: "观众丙是观众丁的妈妈，大家别叫错称呼",
				Source: "content", Subject: "", Scope: event.ScopeRoom, ThreadID: "live:100",
				Confidence: 0.9, Importance: 0.9, SourceEventIDs: []string{"ev-pub-host-about-other"},
			},
			// 3. 非第一人称旧结构化事实（不带「我喜欢」等实时短句前缀），有明确归属与高置信 -> 不再被实时聊天规则误杀。
			{
				ID: "m-structured-non-first-person", Kind: "fact", Content: "常玩单机解谜游戏，偏好轻松节奏",
				Source: "content", Subject: "viewer", OwnerID: "u-beta", FromName: "观众庚",
				Scope: event.ScopeRoom, ThreadID: "live:100", Confidence: 0.85, Importance: 0.75,
			},
			// 4. 缺证据且缺归属 -> 进入 review_missing_evidence 待核对。
			{
				ID: "m-missing-evidence", Kind: "fact", Content: "平时喜欢喝乌龙茶",
				Source: "content", Scope: event.ScopeRoom, Confidence: 0.7, Importance: 0.6,
			},
			// 5. 多作者来源且缺归属 -> 进入 review_owner_attribution 待核对。
			{
				ID: "m-multi-author", Kind: "preference", Content: "喜欢拼图类桌面游戏",
				Source: "content", Scope: event.ScopeRoom, Confidence: 0.8, Importance: 0.6,
				SourceEventIDs: []string{"ev-pub-multi-1", "ev-pub-multi-2"},
			},
			// 6. 旧记忆自身标为公开，但关联历史事件为私密 DM -> 强制升级为 user_private，绝不公开。
			{
				ID: "m-private-via-event", Kind: "fact", Content: "我养了一只叫SECRET_DM_CAT的猫",
				OwnerID: "u-dm", Scope: event.ScopeRoom, Confidence: 0.9, Importance: 0.8,
				SourceEventIDs: []string{"ev-dm-secret"},
			},
			// 7. 已归档旧记录 -> 绝不自动复活，进入 review_archived。
			{
				ID: "m-archived-old", Kind: "fact", Content: "已过时的旧日程",
				OwnerID: "u-beta", Scope: event.ScopeRoom, Archived: true,
			},
			// 8. 对应目标库中已被人工更正、归档、收紧私密的三条记录 -> 全部 preserve_existing，不覆盖。
			{
				ID: "m-manual-edit", Kind: "fact", Content: "旧版未更正的事实描述",
				OwnerID: "u-alpha", Scope: event.ScopeRoom, Confidence: 0.8, Importance: 0.7,
			},
			{
				ID: "m-existing-archived", Kind: "preference", Content: "我喜欢红茶",
				OwnerID: "u-alpha", Scope: event.ScopeRoom, Confidence: 0.8, Importance: 0.7,
			},
			{
				ID: "m-existing-private", Kind: "fact", Content: "仅私信可见的个人备注",
				OwnerID: "u-secret", Scope: event.ScopeRoom, Confidence: 0.8, Importance: 0.7,
			},
		},
		Viewers: []legacy.ViewerRecord{
			// 已存在于目标库的档案 -> 保留现有档案不覆盖。
			{
				OwnerID: "u-existing", DisplayName: "旧昵称", Scope: event.ScopeRoom,
				Summary: "旧库里的过时档案摘要", StableFacts: []string{"旧事实"}, Confidence: 0.6,
			},
			// 新档案（带可核对公开来源）-> 正常导入。
			{
				OwnerID: "u-beta", DisplayName: "观众庚", Scope: event.ScopeRoom,
				Summary: "喜欢单机解谜", Confidence: 0.8, SourceEventIDs: []string{"ev-pub-beta"},
			},
		},
		Relations: []legacy.RelationRecord{
			// 私密来源关系 -> 不得写入公开房间档案。
			{FromUID: "u-dm", ToUID: "u-beta", Predicate: "colleague", Confidence: 0.8, SourceIDs: []string{"ev-dm-secret"}},
		},
	}}

	source := legacy.CompositeSource{Base: baseSource, PersonaFiles: []string{personaPath}}
	importer, err := legacy.NewImporter(source, backend.Memory, backend.Viewer, backend.LegacyImport, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	// 1) 预演 DryRun
	dryReport, err := importer.Run(ctx, legacy.Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !dryReport.DryRun {
		t.Fatalf("dryReport.DryRun 应为 true")
	}
	// 确认脱敏报告不泄露私密正文。
	reportJSON, err := json.Marshal(dryReport)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(reportJSON), "SECRET_PERSONA_TOKEN_NEVER_LEAK") ||
		strings.Contains(string(reportJSON), "SECRET_DM_CAT") ||
		strings.Contains(string(reportJSON), "SECRET_DM_PHRASE_991") {
		t.Fatalf("对账报告泄露了私密原文：%s", string(reportJSON))
	}

	// DryRun 后，新记忆不得落库。
	if items, _ := backend.Memory.ListRecentByOwner(ctx, "u-recovered", now.Add(-time.Hour), 10); len(items) != 0 {
		t.Fatalf("DryRun 不得写入恢复归属的记忆：%+v", items)
	}

	// 2) 正式增量导入
	liveReport, err := importer.Run(ctx, legacy.Options{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if liveReport.DryRun {
		t.Fatalf("liveReport.DryRun 应为 false")
	}

	// 预演与正式导入的逐条决策必须完全一致。
	if !reflect.DeepEqual(dryReport.Decisions, liveReport.Decisions) {
		t.Fatalf("预演与正式导入决策不一致：\ndry=%+v\nlive=%+v", dryReport.Decisions, liveReport.Decisions)
	}

	decisionsByID := map[string]legacy.Decision{}
	for _, d := range liveReport.Decisions {
		decisionsByID[d.SourceID] = d
	}

	// 断言 A：公开来源恢复归属成功。
	if d := decisionsByID["m-recover-promise"]; d.Action != "import" ||
		d.OwnerID != "u-recovered" || d.OwnerBasis != "recovered_public_single_author" || d.Priority != "high" {
		t.Fatalf("公开来源恢复归属不符合预期：%+v", d)
	}

	// 断言 B：主持人口吻谈论第三方，绝不把发言人 UID 当成被谈论对象 UID。
	if d := decisionsByID["m-speaker-not-subject"]; d.Action != "review" ||
		d.OwnerID != "" || d.OwnerBasis != "speaker_not_subject" ||
		d.ReviewQueue != "review_owner_attribution" || d.Priority != "high" {
		t.Fatalf("发言人 != 被谈论对象规则未生效：%+v", d)
	}
	if hostItems, _ := backend.Memory.ListRecentByOwner(ctx, "u-host", now.Add(-time.Hour), 10); len(hostItems) != 0 {
		t.Fatalf("主持人 UID 被错误绑定了他人关系记忆：%+v", hostItems)
	}

	// 断言 C：旧结构化非第一人称事实不再被实时短句规则误杀。
	if d := decisionsByID["m-structured-non-first-person"]; d.Action != "import" || d.OwnerID != "u-beta" {
		t.Fatalf("旧结构化事实被误杀：%+v", d)
	}

	// 断言 D：缺证据待核对、多作者待核对、归档不复活。
	if d := decisionsByID["m-missing-evidence"]; d.Action != "review" || d.ReviewQueue != "review_missing_evidence" {
		t.Fatalf("缺证据条目未进入待核对队列：%+v", d)
	}
	if d := decisionsByID["m-multi-author"]; d.Action != "review" || d.OwnerBasis != "ambiguous_multiple_authors" {
		t.Fatalf("多作者条目未进入归属待核对队列：%+v", d)
	}
	if d := decisionsByID["m-archived-old"]; d.Action != "review" || d.ReviewQueue != "review_archived" {
		t.Fatalf("已归档旧条目不得自动复活：%+v", d)
	}

	// 断言 E：人工人格记忆核心公开条目导入，私密缺线程和短口水进待核对。
	if liveReport.PersonaScanned != 3 || liveReport.PersonaKept != 1 || liveReport.PersonaSkipped != 2 {
		t.Fatalf("人工人格记忆统计错误：scanned=%d kept=%d skipped=%d",
			liveReport.PersonaScanned, liveReport.PersonaKept, liveReport.PersonaSkipped)
	}

	// 断言 F：保留已有人工更正、归档、私密范围与现有观众档案。
	if d := decisionsByID["m-manual-edit"]; d.Action != "preserve_existing" || d.Reason != "existing_manual_edit_preserved" {
		t.Fatalf("已有人工更正未被保留：%+v", d)
	}
	gotManual, err := backend.Memory.Get(ctx, manualEditedID)
	if err != nil || gotManual.Content != "人工更正后的正式事实" {
		t.Fatalf("人工更正内容被覆盖：%+v %v", gotManual, err)
	}
	if d := decisionsByID["m-existing-archived"]; d.Action != "preserve_existing" || d.Reason != "existing_archived_preserved" {
		t.Fatalf("已有归档状态未被保留：%+v", d)
	}
	gotArchived, err := backend.Memory.Get(ctx, archivedTargetID)
	if err != nil || gotArchived.Status != memory.StatusArchived {
		t.Fatalf("已有归档记录被复活：%+v %v", gotArchived, err)
	}
	if d := decisionsByID["m-existing-private"]; d.Action != "preserve_existing" || d.Reason != "existing_private_preserved" {
		t.Fatalf("已有私密范围未被保留：%+v", d)
	}
	gotPrivate, err := backend.Memory.Get(ctx, privateTargetID)
	if err != nil || gotPrivate.Scope != event.ScopeUserPrivate {
		t.Fatalf("已有私密范围被降级：%+v %v", gotPrivate, err)
	}
	gotViewer, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "", "u-existing")
	if err != nil || gotViewer.DisplayName != "新系统已更新昵称" || gotViewer.Summary != "人工核对后的观众档案摘要" {
		t.Fatalf("现有观众档案被覆盖：%+v %v", gotViewer, err)
	}

	// 断言 G：经私密事件升级为 user_private 的记忆绝不泄漏到公开搜索，但在本人私信可见。
	if d := decisionsByID["m-private-via-event"]; d.Action != "import" ||
		d.Scope != event.ScopeUserPrivate || d.ThreadID != "dm:self:u-dm" {
		t.Fatalf("私密事件来源未升级为 user_private：%+v", d)
	}
	pubResults, err := backend.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:100"},
		ThreadID: "live:100", Text: "SECRET_DM_CAT", Now: now, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pubResults) != 0 {
		t.Fatalf("私密来源记忆泄漏到公开搜索：%+v", pubResults)
	}
	dmResults, err := backend.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:self:u-dm", ActorID: "u-dm", Private: true},
		OwnerID:  "u-dm", ThreadID: "dm:self:u-dm", Text: "SECRET_DM_CAT", Now: now, Limit: 10,
	})
	if err != nil || len(dmResults) != 1 {
		t.Fatalf("本人私信应能检索到私密来源记忆：%+v %v", dmResults, err)
	}

	// 3) 重跑不重复：再次正式导入，应零新增、全部识别为 preserve_existing。
	rerunReport, err := importer.Run(ctx, legacy.Options{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if rerunReport.MemoriesKept != 0 || rerunReport.PersonaKept != 0 ||
		rerunReport.ViewersKept != 0 || rerunReport.RelationsKept != 0 {
		t.Fatalf("重跑产生了重复写入：%+v", rerunReport)
	}
	if rerunReport.PreservedExisting < 7 {
		t.Fatalf("重跑未识别已导入记录为 preserve_existing：%+v", rerunReport)
	}
}

func TestReconcileViewerSourceAndPrivacyGate(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)
	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	backend.Now = func() time.Time { return now }

	// 预置已有正式档案，验证保留不被旧库覆盖。
	if err := backend.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID:     "u-keep",
		Scope:       event.ScopeRoom,
		DisplayName: "人工核对昵称",
		Summary:     "正式库已有侧写",
		StableFacts: []string{"正式稳定事实"},
		Confidence:  0.95,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}

	source := fakeSource{data: legacy.Dataset{
		Events: map[string]legacy.EventRecord{
			"ev-pub-ok": {
				ID: "ev-pub-ok", Channel: "live", Direction: "in", Session: "live:200",
				FromID: "u-pub", FromName: "公开观众", Text: "我喜欢策略游戏", Private: false,
			},
			"ev-dm-only": {
				ID: "ev-dm-only", Channel: "dm", Direction: "in", Session: "self:u-dm",
				FromID: "u-dm", FromName: "私信观众", Text: "SECRET_VIEWER_DM_ONLY", Private: true,
			},
			"ev-pub-mix": {
				ID: "ev-pub-mix", Channel: "live", Direction: "in", Session: "live:200",
				FromID: "u-mix", FromName: "混合观众", Text: "晚上来看直播", Private: false,
			},
			"ev-dm-mix": {
				ID: "ev-dm-mix", Channel: "dm", Direction: "in", Session: "self:u-mix",
				FromID: "u-mix", FromName: "混合观众", Text: "SECRET_VIEWER_MIXED", Private: true,
			},
		},
		Viewers: []legacy.ViewerRecord{
			// 1. 纯公开来源（含普通摘要与分层稳定/近期侧写）-> 允许导入公开房间。
			{
				OwnerID: "u-pub", DisplayName: "公开观众", Scope: event.ScopeRoom,
				Summary: "喜欢策略游戏", StableFacts: []string{"长期玩策略游戏"}, RecentTopics: []string{"新赛季"},
				Confidence: 0.85, SourceEventIDs: []string{"ev-pub-ok"},
			},
			// 2. 纯私信来源 -> 拦截进 review_private_scope，零公开写入。
			{
				OwnerID: "u-dm", DisplayName: "私信观众", Scope: event.ScopeRoom,
				Summary: "私信侧写摘要", StableFacts: []string{"私信稳定事实"},
				Confidence: 0.85, SourceEventIDs: []string{"ev-dm-only"},
			},
			// 3. 混合公私来源 -> 整条进入 review_private_scope，零公开写入。
			{
				OwnerID: "u-mix", DisplayName: "混合观众", Scope: event.ScopeRoom,
				Summary: "混合来源侧写摘要", StableFacts: []string{"混合稳定事实"},
				Confidence: 0.85, SourceEventIDs: []string{"ev-pub-mix", "ev-dm-mix"},
			},
			// 4. 来源 ID 缺失 -> 拦截进 review_missing_evidence，零公开写入。
			{
				OwnerID: "u-nosrc", DisplayName: "缺来源观众", Scope: event.ScopeRoom,
				Summary: "无来源侧写", Confidence: 0.7,
			},
			// 5. 来源事件查不到（无法核实）-> 拦截进 review_missing_evidence，零公开写入。
			{
				OwnerID: "u-missing-ev", DisplayName: "未知事件观众", Scope: event.ScopeRoom,
				Summary: "事件已失联的侧写", Confidence: 0.7, SourceEventIDs: []string{"ev-not-found"},
			},
			// 6. 旧 schema 缺 profile_summary_source_ids 字段 -> 保留待核对，零公开写入。
			{
				OwnerID: "u-old-schema", DisplayName: "旧表观众", Scope: event.ScopeRoom,
				Summary: "旧表无来源列侧写", Confidence: 0.7, SourceSchemaMissing: true,
			},
			// 7. 目标库已有正式档案 -> 保留现有正式档案不覆盖。
			{
				OwnerID: "u-keep", DisplayName: "旧昵称", Scope: event.ScopeRoom,
				Summary: "旧摘要", Confidence: 0.6,
			},
		},
	}}

	importer, err := legacy.NewImporter(source, backend.Memory, backend.Viewer, backend.LegacyImport, func() time.Time { return now })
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
	if !reflect.DeepEqual(dryReport.Decisions, liveReport.Decisions) {
		t.Fatalf("预演与正式导入决策不一致：\ndry=%+v\nlive=%+v", dryReport.Decisions, liveReport.Decisions)
	}

	byOwner := map[string]legacy.Decision{}
	for _, d := range liveReport.Decisions {
		byOwner[d.OwnerID] = d
	}

	if d := byOwner["u-pub"]; d.Action != "import" || d.OwnerBasis != "verified_public_viewer_sources" {
		t.Fatalf("纯公开来源观众应可导入：%+v", d)
	}
	if d := byOwner["u-dm"]; d.Action != "review" || d.ReviewQueue != "review_private_scope" || d.Reason != "viewer:private_source" {
		t.Fatalf("私信来源观众应进私密待核对：%+v", d)
	}
	if d := byOwner["u-mix"]; d.Action != "review" || d.ReviewQueue != "review_private_scope" || d.Reason != "viewer:mixed_public_private_source" {
		t.Fatalf("混合公私来源观众应进私密待核对：%+v", d)
	}
	if d := byOwner["u-nosrc"]; d.Action != "review" || d.ReviewQueue != "review_missing_evidence" || d.Reason != "viewer:missing_source_evidence" {
		t.Fatalf("缺来源观众应进缺证据待核对：%+v", d)
	}
	if d := byOwner["u-missing-ev"]; d.Action != "review" || d.ReviewQueue != "review_missing_evidence" || d.Reason != "viewer:unverified_source_evidence" {
		t.Fatalf("事件无法核实的观众应进缺证据待核对：%+v", d)
	}
	if d := byOwner["u-old-schema"]; d.Action != "review" || d.ReviewQueue != "review_missing_evidence" || d.Reason != "viewer:missing_source_column" {
		t.Fatalf("旧 schema 缺来源列应进缺证据待核对：%+v", d)
	}
	if d := byOwner["u-keep"]; d.Action != "preserve_existing" || d.Reason != "existing_viewer_preserved" {
		t.Fatalf("已有正式档案应保留：%+v", d)
	}

	// 验证公开房间落库结果：仅 u-pub 与已有 u-keep 存在，其余零公开写入。
	if p, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "", "u-pub"); err != nil || p.Summary != "喜欢策略游戏" {
		t.Fatalf("纯公开来源观众未正确落库：%+v %v", p, err)
	}
	for _, blocked := range []string{"u-dm", "u-mix", "u-nosrc", "u-missing-ev", "u-old-schema"} {
		if p, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "", blocked); err != viewer.ErrNotFound {
			t.Fatalf("受限观众 %s 不得写入公开房间档案：%+v %v", blocked, p, err)
		}
	}
	if p, err := backend.Viewer.GetProfile(ctx, event.ScopeRoom, "", "u-keep"); err != nil || p.Summary != "正式库已有侧写" || p.DisplayName != "人工核对昵称" {
		t.Fatalf("已有正式档案被覆盖：%+v %v", p, err)
	}

	// 重跑不重复。
	rerunReport, err := importer.Run(ctx, legacy.Options{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if rerunReport.ViewersKept != 0 || rerunReport.PreservedExisting != 2 {
		t.Fatalf("重跑产生了重复写入或未保留已导入档案：%+v", rerunReport)
	}
}
