package sandboxmock

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"RaiseMyFish/internal/world"
)

func TestSandboxWorldFullLifecycle(t *testing.T) {
	ctx := context.Background()
	w := NewSandboxWorld(SandboxConfig{})

	desc := w.Descriptor()
	if desc.ID != "sandbox_play" || desc.Kind != world.KindInteractiveSim || desc.ReadOnly || !desc.SupportsResume || desc.DefaultStepTTL != world.DefaultStepTTL {
		t.Fatalf("Descriptor 不符合预期: %+v", desc)
	}

	probe, err := w.ProbeDelta(ctx, "owner_01", []string{"shelter"})
	if err != nil {
		t.Fatalf("ProbeDelta 失败: %v", err)
	}
	if probe.Degraded || probe.FreshnessScore <= 0 || probe.FreshnessScore > 1 || len(probe.CandidateHints) == 0 {
		t.Fatalf("ProbeDelta 返回异常: %+v", probe)
	}

	sess, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_full",
		GoalHint:      "build_shelter",
	})
	if err != nil {
		t.Fatalf("OpenSession 失败: %v", err)
	}

	snap0, err := sess.Observe(ctx)
	if err != nil {
		t.Fatalf("Observe 失败: %v", err)
	}
	if hasAffordance(snap0.Affordances, "chop_wood:oak_log") || hasAffordance(snap0.Affordances, "craft_plank:oak_plank") {
		t.Fatalf("初始状态下不应暴露 chop_wood/craft_plank: %+v", snap0.Affordances)
	}

	obs1, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_full", 1),
		AffordanceID:   "move_to:forest",
		Verb:           world.VerbMoveTo,
		Params:         json.RawMessage(`{"target":"forest"}`),
	})
	if err != nil || obs1.OutcomeStatus != world.OutcomeOK || !obs1.VerifyEvidenceDigest() {
		t.Fatalf("move_to:forest 异常: obs=%+v err=%v", obs1, err)
	}

	obs2, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_full", 2),
		AffordanceID:   "chop_wood:oak_log",
		Verb:           "chop_wood",
		Params:         json.RawMessage(`{"count":2}`),
	})
	if err != nil || obs2.OutcomeStatus != world.OutcomeOK || !obs2.VerifyEvidenceDigest() {
		t.Fatalf("chop_wood 异常: obs=%+v err=%v", obs2, err)
	}
	snap2, err := sess.Observe(ctx)
	if err != nil || !hasAffordance(snap2.Affordances, "craft_plank:oak_plank") {
		t.Fatalf("砍树后应动态出现 craft_plank: snap=%+v err=%v", snap2, err)
	}

	obs3, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_full", 3),
		AffordanceID:   "craft_plank:oak_plank",
		Verb:           "craft_plank",
	})
	if err != nil || obs3.OutcomeStatus != world.OutcomeOK || !obs3.VerifyEvidenceDigest() {
		t.Fatalf("craft_plank 异常: obs=%+v err=%v", obs3, err)
	}

	obs4, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_full", 4),
		AffordanceID:   "complete_goal:shelter",
		Verb:           "complete_goal",
	})
	if err != nil || obs4.OutcomeStatus != world.OutcomeOK || !obs4.Terminated || !obs4.VerifyEvidenceDigest() {
		t.Fatalf("complete_goal 应自然结束会话: obs=%+v err=%v", obs4, err)
	}

	snapEnd, err := sess.Observe(ctx)
	if err != nil || len(snapEnd.Affordances) != 0 {
		t.Fatalf("结束后不应再有可执行可供性: snap=%+v err=%v", snapEnd, err)
	}
	obsAfterEnd, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_full", 5),
		AffordanceID:   "leave_world",
		Verb:           world.VerbLeaveWorld,
	})
	if err != nil || obsAfterEnd.OutcomeStatus != world.OutcomeRejected || !obsAfterEnd.Terminated {
		t.Fatalf("结束后再次 Act 应被拒绝: obs=%+v err=%v", obsAfterEnd, err)
	}

	if err := sess.Close(ctx); err != nil {
		t.Fatalf("首次 Close 失败: %v", err)
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatalf("重复 Close 应幂等成功: %v", err)
	}
	if _, err := sess.Observe(ctx); !errors.Is(err, world.ErrSessionClosed) {
		t.Fatalf("关闭后 Observe 应返回 ErrSessionClosed，实际: %v", err)
	}
	if _, err := sess.Act(ctx, world.WorldAction{IdempotencyKey: "k", AffordanceID: "leave_world", Verb: world.VerbLeaveWorld}); !errors.Is(err, world.ErrSessionClosed) {
		t.Fatalf("关闭后 Act 应返回 ErrSessionClosed，实际: %v", err)
	}
	if _, err := sess.(world.Checkpointable).SaveCheckpoint(ctx); !errors.Is(err, world.ErrSessionClosed) {
		t.Fatalf("关闭后 SaveCheckpoint 应返回 ErrSessionClosed，实际: %v", err)
	}
	if _, err := sess.(world.SafeParkable).SafePark(ctx, "late"); !errors.Is(err, world.ErrSessionClosed) {
		t.Fatalf("关闭后 SafePark 应返回 ErrSessionClosed，实际: %v", err)
	}
}

func TestSandboxWorldNonIdempotentDedupAndCrashVerify(t *testing.T) {
	ctx := context.Background()
	crashKey := world.FormatIdempotencyKey("sess_dedup", 3)
	w := NewSandboxWorld(SandboxConfig{
		FailAfterMutateOnceKey: crashKey,
	})

	sess, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_dedup",
	})
	if err != nil {
		t.Fatalf("OpenSession 失败: %v", err)
	}

	if _, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_dedup", 1),
		AffordanceID:   "move_to:forest",
		Verb:           world.VerbMoveTo,
	}); err != nil {
		t.Fatalf("move_to 失败: %v", err)
	}

	chopAction := world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_dedup", 2),
		AffordanceID:   "chop_wood:oak_log",
		Verb:           "chop_wood",
		Params:         json.RawMessage(`{"count":2}`),
	}
	firstObs, err := sess.Act(ctx, chopAction)
	if err != nil || firstObs.OutcomeStatus != world.OutcomeOK {
		t.Fatalf("首次 chop_wood 失败: obs=%+v err=%v", firstObs, err)
	}

	// 会话内重放同一 IdempotencyKey：返回原不可变观察且背包不翻倍。
	replayObs, err := sess.Act(ctx, chopAction)
	if err != nil {
		t.Fatalf("会话内重放失败: %v", err)
	}
	if replayObs.ObservationID != firstObs.ObservationID || replayObs.EvidenceDigest != firstObs.EvidenceDigest {
		t.Fatalf("重放回执与首次不一致: first=%+v replay=%+v", firstObs, replayObs)
	}
	snap, err := sess.Observe(ctx)
	if err != nil || findFactValue(snap.Entities, "oak_log") != "2" {
		t.Fatalf("非幂等防重失效，期望 oak_log=2: snap=%+v err=%v", snap, err)
	}

	// 跨断点恢复并重放。
	cp, err := sess.(world.Checkpointable).SaveCheckpoint(ctx)
	if err != nil {
		t.Fatalf("SaveCheckpoint 失败: %v", err)
	}
	_ = sess.Close(ctx)

	resumed, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_dedup",
		Checkpoint:    cp,
	})
	if err != nil {
		t.Fatalf("断点恢复失败: %v", err)
	}
	afterResumeReplay, err := resumed.Act(ctx, chopAction)
	if err != nil || afterResumeReplay.ObservationID != firstObs.ObservationID || afterResumeReplay.EvidenceDigest != firstObs.EvidenceDigest {
		t.Fatalf("恢复后重放回执漂移: first=%+v resumed=%+v err=%v", firstObs, afterResumeReplay, err)
	}

	// 模拟 non_idempotent 动作生效后崩溃，带旧断点恢复后应先 Observe 核验真实增量 oak_log=4。
	if _, err := resumed.Act(ctx, world.WorldAction{
		IdempotencyKey: crashKey,
		AffordanceID:   "chop_wood:oak_log",
		Verb:           "chop_wood",
		Params:         json.RawMessage(`{"count":2}`),
	}); err == nil {
		t.Fatalf("预期触发模拟崩溃错误，实际返回 nil")
	}
	_ = resumed.Close(ctx)

	verifiedSess, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_dedup",
		Checkpoint:    cp, // 故意传入崩溃前的旧断点，验证不回滚已发生的非幂等变更
	})
	if err != nil {
		t.Fatalf("崩溃后重连失败: %v", err)
	}
	defer func() { _ = verifiedSess.Close(ctx) }()
	verifiedSnap, err := verifiedSess.Observe(ctx)
	if err != nil {
		t.Fatalf("崩溃后 Observe 核验失败: %v", err)
	}
	if got := findFactValue(verifiedSnap.Entities, "oak_log"); got != "4" {
		t.Fatalf("崩溃后带旧断点 Observe 应观测到已发生的真实增量 oak_log=4，实际 %q", got)
	}
}

// TestSandboxWorldOwnerSessionIsolation 回归：不同 owner 使用相同 sessionID 不得串态。
func TestSandboxWorldOwnerSessionIsolation(t *testing.T) {
	ctx := context.Background()
	w := NewSandboxWorld(SandboxConfig{})
	const sharedSessionID = "same_session_id"

	sessA, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_a",
		SessionID:     sharedSessionID,
	})
	if err != nil {
		t.Fatalf("打开 owner_a 会话失败: %v", err)
	}
	defer func() { _ = sessA.Close(ctx) }()

	if _, err := sessA.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey(sharedSessionID, 1),
		AffordanceID:   "move_to:forest",
		Verb:           world.VerbMoveTo,
	}); err != nil {
		t.Fatalf("owner_a move_to 失败: %v", err)
	}
	if _, err := sessA.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey(sharedSessionID, 2),
		AffordanceID:   "chop_wood:oak_log",
		Verb:           "chop_wood",
	}); err != nil {
		t.Fatalf("owner_a chop_wood 失败: %v", err)
	}

	sessB, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_b",
		SessionID:     sharedSessionID,
	})
	if err != nil {
		t.Fatalf("打开 owner_b 会话失败: %v", err)
	}
	defer func() { _ = sessB.Close(ctx) }()

	snapB, err := sessB.Observe(ctx)
	if err != nil {
		t.Fatalf("owner_b Observe 失败: %v", err)
	}
	if findFactValue(snapB.Entities, "area") != "camp" || findFactValue(snapB.Entities, "oak_log") != "0" {
		t.Fatalf("不同 owner 复用同一 sessionID 发生串态: %+v", snapB.Entities)
	}
}

// TestSandboxWorldStaleCheckpointDoesNotOverwriteExecuted 回归：
// 携带旧断点恢复同一 owner+session 时，严禁覆盖更新的沙盒状态或抹除已执行的非幂等记录。
func TestSandboxWorldStaleCheckpointDoesNotOverwriteExecuted(t *testing.T) {
	ctx := context.Background()
	w := NewSandboxWorld(SandboxConfig{})
	const (
		ownerID   = "owner_stale"
		sessionID = "sess_stale"
	)

	sess, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: ownerID,
		SessionID:     sessionID,
	})
	if err != nil {
		t.Fatalf("OpenSession 失败: %v", err)
	}

	if _, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey(sessionID, 1),
		AffordanceID:   "move_to:forest",
		Verb:           world.VerbMoveTo,
	}); err != nil {
		t.Fatalf("step 1 失败: %v", err)
	}

	// 保存旧断点（step=1, oak_log=0）。
	staleCP, err := sess.(world.Checkpointable).SaveCheckpoint(ctx)
	if err != nil {
		t.Fatalf("保存旧断点失败: %v", err)
	}

	// 继续执行非幂等 step 2（oak_log -> 2）。
	chopAction := world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey(sessionID, 2),
		AffordanceID:   "chop_wood:oak_log",
		Verb:           "chop_wood",
		Params:         json.RawMessage(`{"count":2}`),
	}
	step2Obs, err := sess.Act(ctx, chopAction)
	if err != nil || step2Obs.OutcomeStatus != world.OutcomeOK {
		t.Fatalf("step 2 失败: obs=%+v err=%v", step2Obs, err)
	}
	_ = sess.Close(ctx)

	// 模拟陈旧 Worker 携带 staleCP 恢复同一 owner+session。
	staleResumed, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: ownerID,
		SessionID:     sessionID,
		Checkpoint:    staleCP,
	})
	if err != nil {
		t.Fatalf("旧断点恢复失败: %v", err)
	}
	defer func() { _ = staleResumed.Close(ctx) }()

	snap, err := staleResumed.Observe(ctx)
	if err != nil {
		t.Fatalf("旧断点恢复后 Observe 失败: %v", err)
	}
	if got := findFactValue(snap.Entities, "oak_log"); got != "2" {
		t.Fatalf("旧断点覆盖了已发生状态，期望 oak_log=2，实际 %q", got)
	}

	// 重放 step 2 必须命中已有非幂等执行记录，绝不重复增加原木。
	replayObs, err := staleResumed.Act(ctx, chopAction)
	if err != nil {
		t.Fatalf("旧断点恢复后重放 step 2 失败: %v", err)
	}
	if replayObs.ObservationID != step2Obs.ObservationID || replayObs.EvidenceDigest != step2Obs.EvidenceDigest {
		t.Fatalf("旧断点覆盖了非幂等执行记录: orig=%+v replay=%+v", step2Obs, replayObs)
	}
	snapAfter, err := staleResumed.Observe(ctx)
	if err != nil {
		t.Fatalf("重放后 Observe 失败: %v", err)
	}
	if got := findFactValue(snapAfter.Entities, "oak_log"); got != "2" {
		t.Fatalf("旧断点恢复后重放导致重复变更，期望 oak_log=2，实际 %q", got)
	}
}

func TestSandboxWorldSafeParkAndCheckpointResume(t *testing.T) {
	ctx := context.Background()
	w := NewSandboxWorld(SandboxConfig{})
	sess, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_park",
	})
	if err != nil {
		t.Fatalf("OpenSession 失败: %v", err)
	}

	if _, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_park", 1),
		AffordanceID:   "move_to:forest",
		Verb:           world.VerbMoveTo,
	}); err != nil {
		t.Fatalf("move_to 失败: %v", err)
	}

	parkable, ok := sess.(world.SafeParkable)
	if !ok {
		t.Fatalf("SandboxSession 必须实现 world.SafeParkable")
	}
	parkObs, err := parkable.SafePark(ctx, "user_foreground_message")
	if err != nil {
		t.Fatalf("SafePark 失败: %v", err)
	}
	if parkObs.OutcomeStatus != world.OutcomeOK || parkObs.FidelityLevel != world.FidelityStateDelta || !parkObs.VerifyEvidenceDigest() || len(parkObs.UntrustedFields) != 0 {
		t.Fatalf("SafePark 回执不合法: %+v", parkObs)
	}
	if findFactValue(parkObs.ObjectiveFacts, "parked") != "true" || findFactValue(parkObs.ObjectiveFacts, "park_reason") != "user_foreground_message" {
		t.Fatalf("SafePark 回执缺少避险状态事实: %+v", parkObs.ObjectiveFacts)
	}

	cp, err := sess.(world.Checkpointable).SaveCheckpoint(ctx)
	if err != nil {
		t.Fatalf("避险后 SaveCheckpoint 失败: %v", err)
	}
	_ = sess.Close(ctx)

	resumed, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_park",
		Checkpoint:    cp,
	})
	if err != nil {
		t.Fatalf("从避险断点恢复失败: %v", err)
	}
	defer func() { _ = resumed.Close(ctx) }()

	snap, err := resumed.Observe(ctx)
	if err != nil || findFactValue(snap.Entities, "parked") != "true" || findFactValue(snap.Entities, "area") != "forest" {
		t.Fatalf("恢复后状态与避险前不一致: snap=%+v err=%v", snap, err)
	}

	obs, err := resumed.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_park", 2),
		AffordanceID:   "chop_wood:oak_log",
		Verb:           "chop_wood",
	})
	if err != nil || obs.OutcomeStatus != world.OutcomeOK || !obs.VerifyEvidenceDigest() {
		t.Fatalf("避险恢复后继续 Act 失败: obs=%+v err=%v", obs, err)
	}
	snap2, err := resumed.Observe(ctx)
	if err != nil || findFactValue(snap2.Entities, "parked") != "false" {
		t.Fatalf("恢复执行动作后应解除 parked 状态: snap=%+v err=%v", snap2, err)
	}
}

func TestSandboxWorldTrustTaggingDigestAndErrors(t *testing.T) {
	ctx := context.Background()
	w := NewSandboxWorld(SandboxConfig{
		TruncateOnVerb: world.VerbInspectDetail,
	})
	sess, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_trust",
	})
	if err != nil {
		t.Fatalf("OpenSession 失败: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	obs, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_trust", 1),
		AffordanceID:   "read_sign:village_sign",
		Verb:           world.VerbInspectDetail,
	})
	if err != nil || obs.OutcomeStatus != world.OutcomePartialDegraded || !obs.Truncated || !obs.VerifyEvidenceDigest() {
		t.Fatalf("截断观察状态异常: obs=%+v err=%v", obs, err)
	}
	if !slices.Equal(obs.UntrustedFields, []string{"chat_message", "sign_text"}) {
		t.Fatalf("UntrustedFields = %v", obs.UntrustedFields)
	}
	for _, f := range obs.ObjectiveFacts {
		if (f.Key == "position" || f.Key == "sign_id" || f.Key == "truncation_reason") && f.TrustLevel != world.TrustHarnessVerified {
			t.Fatalf("可信字段 %q 信任等级错误: %q", f.Key, f.TrustLevel)
		}
		if (f.Key == "sign_text" || f.Key == "chat_message") && f.TrustLevel != world.TrustUntrustedExternal {
			t.Fatalf("外部 UGC 字段 %q 信任等级错误: %q", f.Key, f.TrustLevel)
		}
	}

	rej, err := sess.Act(ctx, world.WorldAction{
		IdempotencyKey: world.FormatIdempotencyKey("sess_trust", 2),
		AffordanceID:   "craft_plank:oak_plank",
		Verb:           "craft_plank",
	})
	if err != nil || rej.OutcomeStatus != world.OutcomeRejected || !rej.VerifyEvidenceDigest() {
		t.Fatalf("非法可供性应返回 OutcomeRejected: obs=%+v err=%v", rej, err)
	}
	if _, err := sess.Act(ctx, world.WorldAction{AffordanceID: "leave_world", Verb: world.VerbLeaveWorld}); !errors.Is(err, world.ErrInvalidAction) {
		t.Fatalf("空 IdempotencyKey 应返回 ErrInvalidAction，实际: %v", err)
	}
	if _, err := w.OpenSession(ctx, world.OpenSessionRequest{
		OwnerPersonID: "owner_01",
		SessionID:     "sess_bad_cp",
		Checkpoint:    json.RawMessage(`{invalid`),
	}); !errors.Is(err, world.ErrInvalidCheckpoint) {
		t.Fatalf("损坏断点应返回 ErrInvalidCheckpoint，实际: %v", err)
	}

	degradedWorld := NewSandboxWorld(SandboxConfig{Degraded: true})
	if dp, err := degradedWorld.ProbeDelta(ctx, "owner_01", nil); err != nil || !dp.Degraded || dp.FreshnessScore != 0 {
		t.Fatalf("降级探针行为异常: %+v err=%v", dp, err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.ProbeDelta(canceledCtx, "owner_01", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消上下文应返回 context.Canceled，实际: %v", err)
	}
}
