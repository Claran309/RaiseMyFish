package sandboxmock

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"RaiseMyFish/internal/world"
)

func TestReadOnlyWorldCounterproof(t *testing.T) {
	ctx := context.Background()
	items := []FeedItem{
		{
			ID:         "rss_101",
			URI:        "https://example.invalid/articles/101",
			Title:      "Go 1.25 synctest 实践",
			Summary:    "介绍确定性时钟测试",
			FullText:   "正文：如何在纯内存测试中稳定验证并发状态机。",
			StatusCode: 200,
		},
		{
			ID:           "bili_202",
			URI:          "https://example.invalid/meta/202",
			Title:        "某公开视频标题",
			Summary:      "仅含简介与标签，无字幕正文",
			MetadataOnly: true,
			StatusCode:   206,
		},
	}
	roWorld := NewReadOnlyFeedWorld("media_watch_mock", items, false, nil)

	desc := roWorld.Descriptor()
	if desc.Kind != world.KindReadOnlyFeed || !desc.ReadOnly || !desc.SupportsResume {
		t.Fatalf("只读世界 Descriptor 不符合预期: %+v", desc)
	}

	sess, err := roWorld.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_ro",
	})
	if err != nil {
		t.Fatalf("打开只读会话失败: %v", err)
	}

	// 关键反证：只读世界实现 Checkpointable，且严禁实现 SafeParkable。
	cpCap, hasCP := sess.(world.Checkpointable)
	if !hasCP {
		t.Fatalf("只读世界应支持 Checkpointable")
	}
	if _, hasSafePark := sess.(world.SafeParkable); hasSafePark {
		t.Fatalf("只读世界不应实现 SafeParkable（应由抢占引擎直接幂等取消）")
	}

	snap, err := sess.Observe(ctx)
	if err != nil {
		t.Fatalf("只读 Observe 失败: %v", err)
	}
	for _, a := range snap.Affordances {
		if a.SideEffect != world.SideEffectNone || !a.Interruptible {
			t.Fatalf("只读世界可供性必须满足 SideEffect=none 且 Interruptible=true: %+v", a)
		}
	}

	obs1, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_ro", 1),
		AffordanceID:   "inspect_item:rss_101",
		Verb:           world.VerbInspectDetail,
	})
	if err != nil || obs1.OutcomeStatus != world.OutcomeOK || obs1.FidelityLevel != world.FidelityFullText || obs1.Terminated || !obs1.VerifyEvidenceDigest() {
		t.Fatalf("第一条 full_text 观察异常: obs=%+v err=%v", obs1, err)
	}
	if !slices.Equal(obs1.UntrustedFields, []string{"body", "summary", "title"}) {
		t.Fatalf("full_text UntrustedFields 异常: %v", obs1.UntrustedFields)
	}

	cp, err := cpCap.SaveCheckpoint(ctx)
	if err != nil {
		t.Fatalf("只读世界 SaveCheckpoint 失败: %v", err)
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatalf("关闭只读会话失败: %v", err)
	}

	resumed, err := roWorld.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_ro",
		Checkpoint:    cp,
	})
	if err != nil {
		t.Fatalf("恢复只读会话失败: %v", err)
	}
	defer func() { _ = resumed.Close(ctx) }()

	snap2, err := resumed.Observe(ctx)
	if err != nil {
		t.Fatalf("恢复后 Observe 失败: %v", err)
	}
	if hasAffordance(snap2.Affordances, "inspect_item:rss_101") || !hasAffordance(snap2.Affordances, "inspect_item:bili_202") {
		t.Fatalf("恢复后游标未过滤已阅条目: %+v", snap2.Affordances)
	}

	obs2, err := resumed.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_ro", 2),
		AffordanceID:   "inspect_item:bili_202",
		Verb:           world.VerbInspectDetail,
	})
	if err != nil || obs2.OutcomeStatus != world.OutcomePartialDegraded || obs2.FidelityLevel != world.FidelityMetadataOnly || !obs2.Terminated || !obs2.VerifyEvidenceDigest() {
		t.Fatalf("metadata_only 降级观察与自然结束异常: obs=%+v err=%v", obs2, err)
	}
	if !slices.Equal(obs2.UntrustedFields, []string{"summary", "title"}) {
		t.Fatalf("metadata_only UntrustedFields 异常: %v", obs2.UntrustedFields)
	}
}

// TestWorldAgnosticContractLoopBothWorlds 用同一套零 WorldKind 分支的通用驱动函数
// 分别跑通交互沙盒与只读信息流世界，完成双世界正交契约闭环反证。
func TestWorldAgnosticContractLoopBothWorlds(t *testing.T) {
	cases := []struct {
		name             string
		world            world.ExperienceWorld
		expectSafeParked bool
	}{
		{
			name:             "interactive_sandbox_world",
			world:            NewSandboxWorld(SandboxConfig{}),
			expectSafeParked: true,
		},
		{
			name: "readonly_feed_world",
			world: NewReadOnlyFeedWorld("media_watch_mock", []FeedItem{
				{ID: "item_1", URI: "https://example.invalid/1", Title: "标题一", Summary: "摘要一", FullText: "全文一"},
				{ID: "item_2", URI: "https://example.invalid/2", Title: "标题二", Summary: "摘要二", MetadataOnly: true},
			}, false, nil),
			expectSafeParked: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			safeParked := runWorldAgnosticLoop(t, tc.world, "owner_agnostic", "sess_"+tc.name)
			if safeParked != tc.expectSafeParked {
				t.Fatalf("SafePark 执行情况 = %t, 期望 %t", safeParked, tc.expectSafeParked)
			}
		})
	}
}

// runWorldAgnosticLoop 严禁按 WorldKind 或具体实现类型分支，仅依赖 world.ExperienceWorld 与可选能力接口。
func runWorldAgnosticLoop(t *testing.T, w world.ExperienceWorld, ownerID, sessionID string) (didSafePark bool) {
	t.Helper()
	ctx := context.Background()

	probe, err := w.ProbeDelta(ctx, ownerID, []string{"general"})
	if err != nil {
		t.Fatalf("ProbeDelta 失败: %v", err)
	}
	if probe.FreshnessScore <= 0 || probe.Degraded {
		t.Fatalf("期望可行动探针，实际: %+v", probe)
	}

	sess, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: ownerID,
		SessionID:     sessionID,
		GoalHint:      "contract_loop",
	})
	if err != nil {
		t.Fatalf("OpenSession 失败: %v", err)
	}

	snap, err := sess.Observe(ctx)
	if err != nil || len(snap.Affordances) == 0 {
		t.Fatalf("首次 Observe 异常: snap=%+v err=%v", snap, err)
	}
	chosen, ok := pickFirstActiveAffordance(snap.Affordances)
	if !ok {
		t.Fatalf("缺少可执行的非退出可供性: %+v", snap.Affordances)
	}
	obs1, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey(sessionID, 1),
		AffordanceID:   chosen.ID,
		Verb:           chosen.Verb,
	})
	if err != nil || !obs1.VerifyEvidenceDigest() || !world.ValidOutcomeStatus(obs1.OutcomeStatus) || !world.ValidFidelityLevel(obs1.FidelityLevel) {
		t.Fatalf("首步 Act 违背契约: obs=%+v err=%v", obs1, err)
	}

	if parker, ok := sess.(world.SafeParkable); ok {
		parkObs, err := parker.SafePark(ctx, "preempt_during_loop")
		if err != nil || !parkObs.VerifyEvidenceDigest() || parkObs.OutcomeStatus != world.OutcomeOK {
			t.Fatalf("SafePark 违背契约: obs=%+v err=%v", parkObs, err)
		}
		didSafePark = true
	}

	var cp json.RawMessage
	if cpCap, ok := sess.(world.Checkpointable); ok {
		cp, err = cpCap.SaveCheckpoint(ctx)
		if err != nil {
			t.Fatalf("SaveCheckpoint 失败: %v", err)
		}
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	resumed, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: ownerID,
		SessionID:     sessionID,
		Checkpoint:    cp,
	})
	if err != nil {
		t.Fatalf("断点恢复 OpenSession 失败: %v", err)
	}
	defer func() { _ = resumed.Close(ctx) }()

	replay, err := resumed.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey(sessionID, 1),
		AffordanceID:   chosen.ID,
		Verb:           chosen.Verb,
	})
	if err != nil || replay.EvidenceDigest != obs1.EvidenceDigest || replay.ObservationID != obs1.ObservationID {
		t.Fatalf("恢复后幂等重放不一致: orig=%+v replay=%+v err=%v", obs1, replay, err)
	}

	snap2, err := resumed.Observe(ctx)
	if err != nil {
		t.Fatalf("恢复后 Observe 失败: %v", err)
	}
	leave, ok := findAffordanceByVerb(snap2.Affordances, world.VerbLeaveWorld)
	if !ok {
		t.Fatalf("期望存在 leave_world 可供性以便体面退出: %+v", snap2.Affordances)
	}
	exitObs, err := resumed.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey(sessionID, 2),
		AffordanceID:   leave.ID,
		Verb:           leave.Verb,
	})
	if err != nil || !exitObs.Terminated || !exitObs.VerifyEvidenceDigest() {
		t.Fatalf("leave_world 退出契约异常: obs=%+v err=%v", exitObs, err)
	}

	return didSafePark
}

func hasAffordance(affs []world.Affordance, id string) bool {
	for _, a := range affs {
		if a.ID == id {
			return true
		}
	}
	return false
}

func pickFirstActiveAffordance(affs []world.Affordance) (world.Affordance, bool) {
	for _, a := range affs {
		if a.Verb != world.VerbLeaveWorld {
			return a, true
		}
	}
	return world.Affordance{}, false
}

func findAffordanceByVerb(affs []world.Affordance, verb string) (world.Affordance, bool) {
	for _, a := range affs {
		if a.Verb == verb {
			return a, true
		}
	}
	return world.Affordance{}, false
}

func findFactValue(facts []world.ObservedFact, key string) string {
	for _, f := range facts {
		if f.Key == key {
			return f.Value
		}
	}
	return ""
}
