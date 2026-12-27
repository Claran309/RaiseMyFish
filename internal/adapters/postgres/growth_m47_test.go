package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gorm.io/gorm"

	"RaiseMyFish/internal/adapters/llm"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/growth"
)

func TestPG17M47TruncationNotPersisted(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	simCtx := pg.WithSimNow(ctx, t0)

	acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "m47-trunc-user"}
	ident, err := shadow.ResolveOrCreate(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
		ID: "exp-m47-trunc-1", SourceEventID: "src-m47-trunc-1", SourceSeq: 901, OccurredAt: t0,
		Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
		Access: p.Access{Scope: event.ScopePublic}, EventAuthenticity: c.RecordedInbound,
		ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "合成截断回归经历",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Growth.EnqueueExtractionJob(simCtx, c.GrowthExtractionJob{
		ID: "job-m47-trunc-p1", Scope: event.ScopePublic, WindowStart: t0, WindowEnd: t0,
		SourceExperienceIDs: []string{"exp-m47-trunc-1"}, Status: c.GrowthJobPending,
	}); err != nil {
		t.Fatal(err)
	}

	mode := "length"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "length":
			_, _ = w.Write([]byte(`{"id":"tr-1","model":"deepseek-chat","choices":[{"message":{"role":"assistant","content":"{\"status\":\"extracted\",\"summary\":\"截断\",\"candidates\":[{\"layer\":\"L4_HABIT\",\"canonical_key\":\"h.t\",\"statement\":\"不应落库\",\"evidence_episode_ids\":[\"exp-m47-trunc-1\"]}]}"},"finish_reason":"length"}],"usage":{"prompt_tokens":100,"completion_tokens":2048}}`))
		case "full_empty_reason":
			_, _ = w.Write([]byte(`{"id":"tr-2","model":"deepseek-chat","choices":[{"message":{"role":"assistant","content":"{\"done\":true,\"proposals\":[{\"layer\":\"L4_HABIT\",\"canonical_key\":\"h.t\",\"statement\":\"不应落库\",\"evidence_episode_ids\":[\"exp-m47-trunc-1\"]}]}"},"finish_reason":""}],"usage":{"prompt_tokens":120,"completion_tokens":4096}}`))
		case "bad_json":
			_, _ = w.Write([]byte(`{"id":"tr-3","model":"deepseek-chat","choices":[{"message":{"role":"assistant","content":"{\"done\":true,"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":80}}`))
		}
	}))
	defer srv.Close()

	client, err := llm.NewGrowthClient(llm.GrowthClientOptions{
		BaseURL: srv.URL + "/v1", APIKey: "sk-" + "syntheticPGTrunc123456", Model: "deepseek-chat", Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := growth.NewService(growth.Config{
		WorkerID: "pg-m47-trunc",
		Clock:    func() time.Time { return t0 },
	}, store.Growth, client, client, nil, nil)

	// 1. Phase 1 finish_reason=length 拒绝且不落库 extracted_json
	out1, err1 := svc.RunPhase1Once(simCtx)
	if !errors.Is(err1, c.ErrGrowthOutputTruncated) || out1.Reason != "output_truncated" {
		t.Fatalf("Phase 1 截断应返回 ErrGrowthOutputTruncated/output_truncated，实际 out=%+v err=%v", out1, err1)
	}
	var p1Status, p1LastErr, p1ExtJSON string
	if err := pg.WithGrowthTx(simCtx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT status, last_error, extracted_json::text FROM growth_extraction_jobs WHERE id = 'job-m47-trunc-p1'`).
			Row().Scan(&p1Status, &p1LastErr, &p1ExtJSON)
	}); err != nil {
		t.Fatal(err)
	}
	if p1Status != string(c.GrowthJobFailed) || p1LastErr != "output_truncated" || p1ExtJSON != "{}" {
		t.Fatalf("Phase 1 截断后不得落库 extracted_json，实际 status=%s last_error=%s ext=%s", p1Status, p1LastErr, p1ExtJSON)
	}

	// 2. Phase 2 无原因满额与坏 JSON 均拒绝且不写入 persona_ledger
	t2 := t0.Add(25 * time.Hour)
	simCtx2 := pg.WithSimNow(ctx, t2)
	if err := store.Growth.EnqueueExtractionJob(simCtx, c.GrowthExtractionJob{
		ID: "job-m47-trunc-p2", Scope: event.ScopePublic, WindowStart: t0, WindowEnd: t0,
		SourceExperienceIDs: []string{"exp-m47-trunc-1"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	if err := pg.WithGrowthTx(simCtx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Exec(`UPDATE growth_extraction_jobs SET extracted_json = '{"status":"extracted","summary":"ok"}'::jsonb, extracted_at = ? WHERE id = 'job-m47-trunc-p2'`, t0).Error
	}); err != nil {
		t.Fatal(err)
	}

	svc2 := growth.NewService(growth.Config{
		WorkerID: "pg-m47-trunc-p2",
		Clock:    func() time.Time { return t2 },
	}, store.Growth, client, client, nil, nil)
	mode = "full_empty_reason"
	if out2, err2 := svc2.RunPhase2Once(simCtx2, c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal); !errors.Is(err2, c.ErrGrowthOutputTruncated) || out2.Committed {
		t.Fatalf("Phase 2 无原因满额应拒绝，实际 out=%+v err=%v", out2, err2)
	}
	mode = "bad_json"
	t3 := t2.Add(6 * time.Minute)
	svc3 := growth.NewService(growth.Config{
		WorkerID: "pg-m47-trunc-p2-bad",
		Clock:    func() time.Time { return t3 },
	}, store.Growth, client, client, nil, nil)
	if out3, err3 := svc3.RunPhase2Once(pg.WithSimNow(ctx, t3), c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal); !errors.Is(err3, c.ErrGrowthInvalidPayload) || out3.Committed {
		t.Fatalf("Phase 2 坏 JSON 应拒绝，实际 out=%+v err=%v", out3, err3)
	}

	var ledgerCnt int
	if err := pg.WithGrowthTx(simCtx2, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT count(*) FROM persona_ledger WHERE canonical_key = 'ht'`).Row().Scan(&ledgerCnt)
	}); err != nil || ledgerCnt != 0 {
		t.Fatalf("截断或坏 JSON 不得写入 persona_ledger，实际 count=%d err=%v", ledgerCnt, err)
	}
}

func TestPG17M47DeterministicGateNoDeadLetterAndMixedBatch(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(24 * time.Hour)
	now := t1.Add(25 * time.Hour)

	acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "m47-gate-user"}
	ident, err := shadow.ResolveOrCreate(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	for i, at := range []time.Time{t0, t1} {
		eid := fmt.Sprintf("exp-m47-gate-%d", i+1)
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: eid, SourceEventID: "src-" + eid, SourceSeq: int64(920 + i), OccurredAt: at,
			Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
			Access: p.Access{Scope: event.ScopePublic}, EventAuthenticity: c.RecordedInbound,
			ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "合成偏好测试",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 纯不足3天 L2_PREF 批次：正常跳过、作业 consolidated、租约 idle 且 consecutive_failures=0（不退避不死信）
	sim0 := pg.WithSimNow(ctx, now)
	if err := store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, t1), c.GrowthExtractionJob{
		ID: "job-m47-l2-2d", Scope: event.ScopePublic, WindowStart: t0, WindowEnd: t1,
		SourceExperienceIDs: []string{"exp-m47-gate-1", "exp-m47-gate-2"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	if err := pg.WithGrowthTx(sim0, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Exec(`UPDATE growth_extraction_jobs SET extracted_json = '{"status":"extracted","summary":"两天聊到乌龙茶"}'::jsonb, extracted_at = ? WHERE id = 'job-m47-l2-2d'`, t1).Error
	}); err != nil {
		t.Fatal(err)
	}

	lease1, err := store.Growth.AcquirePhase2Lease(sim0, c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, "pg-gate-1", time.Minute)
	if err != nil || lease1 == nil {
		t.Fatalf("获取租约失败: %v", err)
	}
	res1, err := store.Growth.CommitPhase2Detailed(sim0, c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, lease1.FencingToken, lease1.OwnershipToken,
		[]string{"job-m47-l2-2d"},
		[]c.PersonaLedgerEntry{{
			ID: "pl-l2-immature", Scope: c.GrowthScopeSelf, Layer: c.LayerL2Pref,
			CanonicalKey: "pref.oolong", Statement: "喜欢喝乌龙茶",
			EvidenceEpisodeIDs: []string{"exp-m47-gate-1", "exp-m47-gate-2"}, Confidence: 0.6,
		}},
	)
	if err != nil || res1.Written != 0 || len(res1.Skips) != 1 || res1.Skips[0].Reason != "l2_insufficient_days_or_sessions" {
		t.Fatalf("不足3天 L2 应正常跳过返回结构化原因，实际 res=%+v err=%v", res1, err)
	}

	var jobStatus, leaseStatus string
	var failures int
	if err := pg.WithGrowthTx(sim0, store.DB, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT status FROM growth_extraction_jobs WHERE id = 'job-m47-l2-2d'`).Row().Scan(&jobStatus); err != nil {
			return err
		}
		return tx.Raw(`SELECT status, consecutive_failures FROM growth_consolidation_leases WHERE owner_person_id = ? AND consolidation_scope = ?`,
			c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal).Row().Scan(&leaseStatus, &failures)
	}); err != nil {
		t.Fatal(err)
	}
	if jobStatus != string(c.GrowthJobConsolidated) || leaseStatus != string(c.GrowthLeaseIdle) || failures != 0 {
		t.Fatalf("不足3天 L2 应保留累积为 consolidated 且不退避不死信: job=%s lease=%s failures=%d", jobStatus, leaseStatus, failures)
	}

	// 2. 混合批次：不足3天 L2 + 不足30天 L1 + 合法 L3_RELATION -> 合法项照常落账
	t2 := now.Add(7 * time.Hour)
	sim2 := pg.WithSimNow(ctx, t2)
	if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
		ID: "exp-m47-gate-mix", SourceEventID: "src-m47-gate-mix", SourceSeq: 925, OccurredAt: t2,
		Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
		Access: p.Access{Scope: event.ScopePublic}, EventAuthenticity: c.RecordedInbound,
		ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "合成混合批次经历",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Growth.EnqueueExtractionJob(sim2, c.GrowthExtractionJob{
		ID: "job-m47-mix", Scope: event.ScopePublic, WindowStart: t2, WindowEnd: t2,
		SourceExperienceIDs: []string{"exp-m47-gate-mix"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	lease2, err := store.Growth.AcquirePhase2Lease(sim2, c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, "pg-gate-2", time.Minute)
	if err != nil || lease2 == nil {
		t.Fatalf("获取租约失败: %v", err)
	}
	res2, err := store.Growth.CommitPhase2Detailed(sim2, c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, lease2.FencingToken, lease2.OwnershipToken,
		[]string{"job-m47-mix"},
		[]c.PersonaLedgerEntry{
			{
				ID: "pl-mix-l2-skip", Scope: c.GrowthScopeSelf, Layer: c.LayerL2Pref,
				CanonicalKey: "pref.mixskip", Statement: "一天偏好",
				EvidenceEpisodeIDs: []string{"exp-m47-gate-mix"}, Confidence: 0.6,
			},
			{
				ID: "pl-mix-l1-skip", Scope: c.GrowthScopeSelf, Layer: c.LayerL1Trait,
				CanonicalKey: "trait.mixskip", Statement: "一天特质", Status: "pending_approval",
				EvidenceEpisodeIDs: []string{"exp-m47-gate-mix"}, Stance: 0.02, Confidence: 0.52,
			},
			{
				ID: "pl-mix-l3-ok", Scope: c.GrowthScopeSelf, Layer: c.LayerL3Relation,
				CanonicalKey: "rel.mix.ok", TargetPersonID: ident.PersonID, Statement: "合法关系条目",
				EvidenceEpisodeIDs: []string{"exp-m47-gate-mix"}, Confidence: 0.6,
			},
		},
	)
	if err != nil || res2.Written != 1 || len(res2.Skips) != 2 {
		t.Fatalf("混合批次应跳过不足门控的 L2/L1 并落账合法 L3，实际 res=%+v err=%v", res2, err)
	}
}

func TestPG17M47ActiveRelationContextDedupUpdateAndIdempotency(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)

	bindPriv := func(extID string) p.ChannelIdentity {
		t.Helper()
		acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: extID}
		ident, err := shadow.ResolveOrCreate(ctx, acc)
		if err != nil {
			t.Fatal(err)
		}
		ident, err = shadow.Bind(ctx, p.Change{Account: acc, Version: ident.Version, Operator: p.OwnerID, Reason: "授权私聊", At: t0}, ident.PersonID, true)
		if err != nil {
			t.Fatal(err)
		}
		return ident
	}
	azhe := bindPriv("m47-rel-azhe")
	laodan := bindPriv("m47-rel-laodan")

	seedPriv := func(ident p.ChannelIdentity, eid string, seq int64, at time.Time, body string) {
		t.Helper()
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: eid, SourceEventID: "src-" + eid, SourceSeq: seq, OccurredAt: at,
			Original: ident.Account, PersonID: ident.PersonID, BindingVersion: ident.Version,
			Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: ident.PersonID},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim,
			SourceType: c.UserClaim, Status: c.Active, Body: body,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedPriv(azhe, "exp-azhe-cw-1", 951, t0, "以后我说星海起浪你就回小鱼归港")
	seedPriv(laodan, "exp-laodan-cw-1", 952, t0, "烤冷面私聊暗号测试")

	// 1. 分别在 azhe 与 laodan 的私聊分区写入首版活跃 L3_RELATION
	commitPriv := func(ident p.ChannelIdentity, simAt time.Time, jobID, expID string, entry c.PersonaLedgerEntry) (c.Phase2CommitResult, error) {
		t.Helper()
		sim := pg.WithSimNow(ctx, simAt)
		if err := store.Growth.EnqueueExtractionJob(sim, c.GrowthExtractionJob{
			ID: jobID, OwnerPersonID: ident.PersonID, Scope: event.ScopeUserPrivate,
			WindowStart: simAt.Add(-time.Hour), WindowEnd: simAt,
			SourceExperienceIDs: []string{expID}, Status: c.GrowthJobExtracted,
		}); err != nil {
			t.Fatal(err)
		}
		lease, err := store.Growth.AcquirePhase2Lease(sim, ident.PersonID, c.PrivateDMScope(ident.PersonID), "w-"+jobID, time.Minute)
		if err != nil || lease == nil {
			t.Fatalf("获取私聊租约失败: %v", err)
		}
		return store.Growth.CommitPhase2Detailed(sim, ident.PersonID, c.PrivateDMScope(ident.PersonID), lease.FencingToken, lease.OwnershipToken, []string{jobID}, []c.PersonaLedgerEntry{entry})
	}

	if _, err := commitPriv(azhe, t0, "job-azhe-1", "exp-azhe-cw-1", c.PersonaLedgerEntry{
		ID: "pl-azhe-cw-v1", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
		Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.codeword", TargetPersonID: azhe.PersonID,
		Statement: "对方说「星海起浪」时我回「小鱼归港」", EvidenceEpisodeIDs: []string{"exp-azhe-cw-1"}, Confidence: 0.6,
	}); err != nil {
		t.Fatalf("写入阿哲首版暗号失败: %v", err)
	}
	if _, err := commitPriv(laodan, t0, "job-laodan-1", "exp-laodan-cw-1", c.PersonaLedgerEntry{
		ID: "pl-laodan-cw-v1", OwnerPersonID: laodan.PersonID, Scope: event.ScopeUserPrivate,
		Layer: c.LayerL3Relation, CanonicalKey: "rel.laodan.codeword", TargetPersonID: laodan.PersonID,
		Statement: "烤冷面私聊暗号", EvidenceEpisodeIDs: []string{"exp-laodan-cw-1"}, Confidence: 0.6,
	}); err != nil {
		t.Fatalf("写入烤冷面首版暗号失败: %v", err)
	}

	// 2. 验证 ListActiveRelationsForConsolidation 严格同作用域隔离（azhe 绝不见 laodan，global 绝不见私聊）
	sim1 := pg.WithSimNow(ctx, t0.Add(time.Hour))
	azheRels, err := store.Growth.ListActiveRelationsForConsolidation(sim1, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), 32)
	if err != nil || len(azheRels) != 1 || azheRels[0].ID != "pl-azhe-cw-v1" {
		t.Fatalf("azhe 同作用域活跃 L3 查询异常: rels=%+v err=%v", azheRels, err)
	}
	globRels, err := store.Growth.ListActiveRelationsForConsolidation(sim1, c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, 32)
	if err != nil || len(globRels) != 0 {
		t.Fatalf("global_self 不应看到私聊活跃 L3: rels=%+v err=%v", globRels, err)
	}

	// 3. 跨作用域 target_ledger_id（在 azhe 巩固里指向 laodan 的行）必须被拒绝
	t1 := t0.Add(7 * time.Hour)
	seedPriv(azhe, "exp-azhe-cw-2", 953, t1, "再次确认星海起浪回小鱼归港")
	sim2 := pg.WithSimNow(ctx, t1)
	if err := store.Growth.EnqueueExtractionJob(sim2, c.GrowthExtractionJob{
		ID: "job-azhe-2", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
		WindowStart: t1.Add(-time.Minute), WindowEnd: t1,
		SourceExperienceIDs: []string{"exp-azhe-cw-2"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	leaseCross, err := store.Growth.AcquirePhase2Lease(sim2, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), "w-cross", time.Minute)
	if err != nil || leaseCross == nil {
		t.Fatalf("获取租约失败: %v", err)
	}
	if _, err := store.Growth.CommitPhase2Detailed(sim2, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), leaseCross.FencingToken, leaseCross.OwnershipToken,
		[]string{"job-azhe-2"},
		[]c.PersonaLedgerEntry{{
			ID: "pl-cross-attempt", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
			Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.alias", TargetPersonID: azhe.PersonID,
			TargetLedgerID: "pl-laodan-cw-v1", Statement: "跨域篡改他人暗号",
			EvidenceEpisodeIDs: []string{"exp-azhe-cw-2"}, Confidence: 0.6,
		}},
	); !errors.Is(err, c.ErrGrowthScopeViolation) {
		t.Fatalf("跨作用域 target_ledger_id 必须返回 ErrGrowthScopeViolation，实际: %v", err)
	}

	// 4. 合法同暗号 update/reinforce（故意传不同 canonical_key 别名 + 正确 target_ledger_id）-> 旧行 superseded、新行 active、仅 1 条 active 且合并去重证据
	resUpd, err := store.Growth.CommitPhase2Detailed(sim2, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), leaseCross.FencingToken, leaseCross.OwnershipToken,
		[]string{"job-azhe-2"},
		[]c.PersonaLedgerEntry{{
			ID: "pl-azhe-cw-v2", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
			Layer: c.LayerL3Relation, CanonicalKey: "codeword.starlight.v2", TargetPersonID: azhe.PersonID,
			TargetLedgerID: "pl-azhe-cw-v1", Statement: "对方说「星海起浪」时我回「小鱼归港」（二次确认）",
			EvidenceEpisodeIDs: []string{"exp-azhe-cw-2"}, Confidence: 0.65,
		}},
	)
	if err != nil || resUpd.Written != 1 {
		t.Fatalf("同暗号 update/reinforce 提交失败: res=%+v err=%v", resUpd, err)
	}

	var activeCount, supersededCount int
	var activeKey, activeSupersedes string
	var activeEvJSON []byte
	if err := pg.WithGrowthTx(sim2, store.DB, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT count(*) FILTER (WHERE status='active'), count(*) FILTER (WHERE status='superseded')
			FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION'`, azhe.PersonID).
			Row().Scan(&activeCount, &supersededCount); err != nil {
			return err
		}
		return tx.Raw(`SELECT canonical_key, COALESCE(supersedes_id,''), to_json(evidence_episode_ids)
			FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION' AND status='active'`, azhe.PersonID).
			Row().Scan(&activeKey, &activeSupersedes, &activeEvJSON)
	}); err != nil {
		t.Fatal(err)
	}
	var mergedEv []string
	if err := json.Unmarshal(activeEvJSON, &mergedEv); err != nil {
		t.Fatal(err)
	}
	if activeCount != 1 || supersededCount != 1 || activeKey != "relazhecodeword" || activeSupersedes != "pl-azhe-cw-v1" || len(mergedEv) != 2 {
		t.Fatalf("同暗号更新后状态异常: active=%d superseded=%d key=%q supersedes=%q ev=%v",
			activeCount, supersededCount, activeKey, activeSupersedes, mergedEv)
	}

	// 5. 幂等与无 target_ledger_id 同文案兜底去重验证：
	// (a) 旧租约重放同一提交必须被围栏拦截且不产生重复 active；
	if _, err := store.Growth.CommitPhase2Detailed(sim2, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), leaseCross.FencingToken, leaseCross.OwnershipToken,
		[]string{"job-azhe-2"},
		[]c.PersonaLedgerEntry{{
			ID: "pl-azhe-cw-dup-replay", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
			Layer: c.LayerL3Relation, CanonicalKey: "relazhecodeword", TargetPersonID: azhe.PersonID,
			TargetLedgerID: "pl-azhe-cw-v1", Statement: "对方说「星海起浪」时我回「小鱼归港」（二次确认）",
			EvidenceEpisodeIDs: []string{"exp-azhe-cw-2"}, Confidence: 0.65,
		}},
	); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("已提交租约重放应返回 ErrFencingTokenMismatch，实际: %v", err)
	}
	// (b) 新经历再次提及同暗号，即使省略 target_ledger_id 且使用新别名 key，仍统一演化至唯一 active 行
	t2 := t1.Add(7 * time.Hour)
	seedPriv(azhe, "exp-azhe-cw-3", 954, t2, "第三次确认星海起浪回小鱼归港")
	sim3 := pg.WithSimNow(ctx, t2)
	if err := store.Growth.EnqueueExtractionJob(sim3, c.GrowthExtractionJob{
		ID: "job-azhe-3", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
		WindowStart: t2.Add(-time.Minute), WindowEnd: t2,
		SourceExperienceIDs: []string{"exp-azhe-cw-3"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	lease3, err := store.Growth.AcquirePhase2Lease(sim3, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), "w-cw-3", time.Minute)
	if err != nil || lease3 == nil {
		t.Fatalf("获取第 3 轮租约失败: %v", err)
	}
	res3, err := store.Growth.CommitPhase2Detailed(sim3, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), lease3.FencingToken, lease3.OwnershipToken,
		[]string{"job-azhe-3"},
		[]c.PersonaLedgerEntry{{
			ID: "pl-azhe-cw-v3", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
			Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.cw_different_alias", TargetPersonID: azhe.PersonID,
			Statement:          "对方说「星海起浪」时我回「小鱼归港」（二次确认）",
			EvidenceEpisodeIDs: []string{"exp-azhe-cw-3"}, Confidence: 0.65,
		}},
	)
	if err != nil || res3.Written != 1 {
		t.Fatalf("省略 target_ledger_id 的同暗号更新应成功且去重: res=%+v err=%v", res3, err)
	}
	if err := pg.WithGrowthTx(sim3, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT count(*) FILTER (WHERE status='active'), count(*) FILTER (WHERE status='superseded')
			FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION'`, azhe.PersonID).
			Row().Scan(&activeCount, &supersededCount)
	}); err != nil || activeCount != 1 || supersededCount != 2 {
		t.Fatalf("三次同暗号巩固后应严格仅存 1 条 active 与 2 条 superseded，实际 active=%d superseded=%d err=%v", activeCount, supersededCount, err)
	}
}

func TestPG17M47ThreeSeparatePreferenceBatches(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	u, err := shadow.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "synthetic-pref"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		at := time.Date(2026, 12, 10+i, 0, 0, 0, 0, time.UTC)
		sim := pg.WithSimNow(ctx, at)
		id := fmt.Sprintf("pref-day-%d", i)
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{ID: id, SourceEventID: "src-" + id, SourceSeq: int64(980 + i), OccurredAt: at,
			Original: u.Account, PersonID: u.PersonID, BindingVersion: u.Version, Access: p.Access{Scope: event.ScopePublic},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "喜欢茶"}); err != nil {
			t.Fatal(err)
		}
		if err := store.Growth.EnqueueExtractionJob(sim, c.GrowthExtractionJob{ID: "job-" + id, Scope: event.ScopePublic, WindowStart: at, WindowEnd: at, SourceExperienceIDs: []string{id}}); err != nil {
			t.Fatal(err)
		}
		claim, err := store.Growth.ClaimPhase1Job(sim, "pref", time.Minute)
		if err != nil || claim == nil {
			t.Fatalf("提取租约 %v", err)
		}
		cand := c.GrowthCandidate{Layer: c.LayerL2Pref, CanonicalKey: "tea", Statement: "喜欢茶", EvidenceEpisodeIDs: []string{id}}
		if err := store.Growth.CompletePhase1Job(sim, claim.Job.ID, claim.FencingToken, claim.OwnershipToken, c.GrowthExtractionResult{Status: "extracted", Candidates: []c.GrowthCandidate{cand}}); err != nil {
			t.Fatal(err)
		}
		now := at.Add(24 * time.Hour)
		svc := growth.NewService(growth.Config{Clock: func() time.Time { return now }}, store.Growth, nil, simConsolidatorFunc(func(_ context.Context, r c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
			if len(r.Jobs) != 1 || r.Jobs[0].ID != "job-"+id || len(r.History) != i {
				t.Fatalf("第%d批任务或历史不符 %+v", i, r)
			}
			for _, h := range r.History {
				cand.EvidenceEpisodeIDs = append(cand.EvidenceEpisodeIDs, h.EvidenceEpisodeIDs...)
			}
			return c.GrowthStepResult{Done: true, InputTokens: 1, OutputTokens: 1, Proposals: []c.GrowthCandidate{cand}}, nil
		}), nil, nil)
		out, err := svc.RunPhase2Once(pg.WithSimNow(ctx, now), p.OwnerID, c.ConsolidationScopeGlobal)
		wantWritten := 0
		if i == 2 {
			wantWritten = 1
		}
		if err != nil || !out.Committed || out.ConsumedJobs != 1 || out.WrittenLedger != wantWritten || out.SkippedProposals != 1-wantWritten {
			t.Fatalf("第%d批 %+v %v", i, out, err)
		}
	}
}

func TestPG17M47FirstBatchRelationAliases(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	ctx := pg.WithSimNow(t.Context(), at)
	u, err := shadow.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "synthetic-alias"})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"alias-a", "alias-b"}
	var entries []c.PersonaLedgerEntry
	for i, id := range ids {
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{ID: id, SourceEventID: "src-" + id, SourceSeq: int64(990 + i), OccurredAt: at,
			Original: u.Account, PersonID: u.PersonID, BindingVersion: u.Version, Access: p.Access{Scope: event.ScopePublic},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "星海起浪回小鱼归港"}); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, c.PersonaLedgerEntry{ID: "pl-" + id, Scope: c.GrowthScopeSelf, Layer: c.LayerL3Relation, CanonicalKey: id, TargetPersonID: u.PersonID, Statement: "星海起浪回小鱼归港", EvidenceEpisodeIDs: []string{id}, Confidence: .6})
	}
	if err := store.Growth.EnqueueExtractionJob(ctx, c.GrowthExtractionJob{ID: "job-alias", Scope: event.ScopePublic, WindowStart: at, WindowEnd: at, SourceExperienceIDs: ids, Status: c.GrowthJobExtracted}); err != nil {
		t.Fatal(err)
	}
	lease, err := store.Growth.AcquirePhase2Lease(ctx, p.OwnerID, c.ConsolidationScopeGlobal, "alias", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("租约 %v", err)
	}
	commit := func() (c.Phase2CommitResult, error) {
		return store.Growth.CommitPhase2Detailed(ctx, p.OwnerID, c.ConsolidationScopeGlobal, lease.FencingToken, lease.OwnershipToken, []string{"job-alias"}, entries)
	}
	entries[1].EvidenceEpisodeIDs = []string{"fake"}
	if _, err := commit(); !errors.Is(err, c.ErrGrowthInvalidPayload) {
		t.Fatalf("伪造证据未拒绝 %v", err)
	}
	entries[1].EvidenceEpisodeIDs = []string{ids[1]}
	res, err := commit()
	if err != nil || res.Written != 1 {
		t.Fatalf("同批暗号 %+v %v", res, err)
	}
	var ok bool
	if err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT count(*)=1 AND bool_and(evidence_episode_ids=ARRAY['alias-a','alias-b']) FROM persona_ledger WHERE status='active' AND layer='L3_RELATION' AND target_person_id=?`, u.PersonID).Row().Scan(&ok)
	}); err != nil || !ok {
		t.Fatalf("暗号证据未合并 %v", err)
	}
}
