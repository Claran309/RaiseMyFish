package postgres_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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

func TestPG17M48DefensiveNormalizationNoBatchDeadLetter(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()

	u, err := shadow.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "m48-norm-user"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	expIDs := make([]string, 0, 3)
	for i := range 3 {
		at := t0.Add(time.Duration(i*24) * time.Hour)
		eid := fmt.Sprintf("exp-m48-norm-%d", i+1)
		expIDs = append(expIDs, eid)
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: eid, SourceEventID: "src-" + eid, SourceSeq: int64(1010 + i), OccurredAt: at,
			Original: u.Account, PersonID: u.PersonID, BindingVersion: u.Version,
			Access: p.Access{Scope: event.ScopePublic}, EventAuthenticity: c.RecordedInbound,
			ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "喜欢桂花乌龙茶且今天心情不错",
		}); err != nil {
			t.Fatal(err)
		}
	}
	winEnd := t0.Add(48 * time.Hour)
	now := winEnd.Add(25 * time.Hour)
	simNow := pg.WithSimNow(ctx, now)
	if err := store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, winEnd), c.GrowthExtractionJob{
		ID: "job-m48-norm", Scope: event.ScopePublic, WindowStart: t0, WindowEnd: winEnd,
		SourceExperienceIDs: expIDs, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	if err := pg.WithGrowthTx(simNow, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Exec(`UPDATE growth_extraction_jobs SET extracted_json = '{"status":"extracted","summary":"三日茶饮偏好与状态"}'::jsonb, extracted_at = ? WHERE id = 'job-m48-norm'`, winEnd).Error
	}); err != nil {
		t.Fatal(err)
	}

	// 模拟真实模型在 L5_STATE 携带非零 curiosity_valence、在 L2_PREF 携带非空 target_person_id
	payload := fmt.Sprintf(`{"done":true,"reason":"ok","proposals":[`+
		`{"layer":"L5_STATE","canonical_key":"state.m48.mood","target_person_id":%q,"statement":"最近状态轻快","evidence_episode_ids":[%q],"curiosity_valence":0.6},`+
		`{"layer":"L2_PREF","canonical_key":"pref.m48.oolong","target_person_id":%q,"statement":"喜欢喝桂花乌龙茶","evidence_episode_ids":[%q,%q,%q],"curiosity_valence":0.7}`+
		`]}`, u.PersonID, expIDs[2], u.PersonID, expIDs[0], expIDs[1], expIDs[2])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp, _ := json.Marshal(map[string]any{
			"id": "m48-norm-resp", "model": "deepseek-chat",
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": payload}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 120, "completion_tokens": 80},
		})
		_, _ = w.Write(resp)
	}))
	defer srv.Close()

	client, err := llm.NewGrowthClient(llm.GrowthClientOptions{
		BaseURL: srv.URL + "/v1", APIKey: "sk-" + "syntheticM48Norm123456", Model: "deepseek-chat", Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := growth.NewService(growth.Config{
		WorkerID: "pg-m48-norm",
		Clock:    func() time.Time { return now },
	}, store.Growth, client, client, nil, nil)

	out, err := svc.RunPhase2Once(simNow, c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal)
	if err != nil || !out.Committed || out.DeadLetter || out.WrittenLedger != 2 {
		t.Fatalf("非关键字段应清洗放行且不连坐 L2_PREF，实际 out=%+v err=%v", out, err)
	}

	var l5Val float32
	var l5Target, l2Target string
	var l2Val float32
	if err := pg.WithGrowthTx(simNow, store.DB, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT curiosity_valence, target_person_id FROM persona_ledger WHERE status='active' AND layer='L5_STATE' AND canonical_key='statem48mood'`).
			Row().Scan(&l5Val, &l5Target); err != nil {
			return err
		}
		return tx.Raw(`SELECT curiosity_valence, target_person_id FROM persona_ledger WHERE status='active' AND layer='L2_PREF' AND canonical_key='prefm48oolong'`).
			Row().Scan(&l2Val, &l2Target)
	}); err != nil {
		t.Fatal(err)
	}
	if l5Val != 0 || l5Target != "" {
		t.Fatalf("L5_STATE 落库应清洗为 curiosity_valence=0 且 target_person_id=''，实际 (%v, %q)", l5Val, l5Target)
	}
	if l2Val != 0.7 || l2Target != "" {
		t.Fatalf("L2_PREF 落库应保留 curiosity_valence=0.7 且 target_person_id=''，实际 (%v, %q)", l2Val, l2Target)
	}
}

func TestPG17M48BatchL3RelationMergeAndGuardrails(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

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

	// 1. 同批双新建拆分（保密约定在前、具体暗号内容在后）+ 伪造证据反例
	azhe := bindPriv("m48-azhe-split")
	seedPriv(azhe, "exp-m48-s1", 1021, t0, "以后我说星海起浪你就回小鱼归港")
	seedPriv(azhe, "exp-m48-s2", 1022, t0.Add(time.Minute), "这个暗号我们俩保密不要告诉别人")
	sim0 := pg.WithSimNow(ctx, t0.Add(2*time.Minute))
	if err := store.Growth.EnqueueExtractionJob(sim0, c.GrowthExtractionJob{
		ID: "job-m48-split", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
		WindowStart: t0, WindowEnd: t0.Add(time.Minute),
		SourceExperienceIDs: []string{"exp-m48-s1", "exp-m48-s2"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	leaseSplit, err := store.Growth.AcquirePhase2Lease(sim0, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), "w-m48-split", time.Minute)
	if err != nil || leaseSplit == nil {
		t.Fatalf("获取租约失败: %v", err)
	}

	codewordStmt := "和阿哲约定暗号：对方说「星海起浪」时我回「小鱼归港」"
	secrecyStmt := "答应阿哲对两人之间的暗号严格保密，绝不向群里或其他人外泄"

	// (a) 反例：同批第二条携带伪造证据仍被拒绝，不能靠归并绕过校验
	if _, err := store.Growth.CommitPhase2Detailed(sim0, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), leaseSplit.FencingToken, leaseSplit.OwnershipToken,
		[]string{"job-m48-split"},
		[]c.PersonaLedgerEntry{
			{
				ID: "pl-m48-ok-1", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.cw", TargetPersonID: azhe.PersonID,
				Statement: codewordStmt, EvidenceEpisodeIDs: []string{"exp-m48-s1"}, Confidence: 0.6,
			},
			{
				ID: "pl-m48-fake-2", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.secret", TargetPersonID: azhe.PersonID,
				Statement: secrecyStmt, EvidenceEpisodeIDs: []string{"exp-m48-s1", "exp-m48-fake-999"}, Confidence: 0.6,
			},
		},
	); !errors.Is(err, c.ErrGrowthInvalidPayload) {
		t.Fatalf("携带伪造证据的同批 L3 必须拒绝，实际: %v", err)
	}

	// (b) 合法同批双新建（故意把保密泛述排第一、具体暗号排第二），验证最终仅 1 条 active、保留具体暗号并合并双方合法证据
	resSplit, err := store.Growth.CommitPhase2Detailed(sim0, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), leaseSplit.FencingToken, leaseSplit.OwnershipToken,
		[]string{"job-m48-split"},
		[]c.PersonaLedgerEntry{
			{
				ID: "pl-m48-sec-first", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.keep_secret", TargetPersonID: azhe.PersonID,
				Statement: secrecyStmt, EvidenceEpisodeIDs: []string{"exp-m48-s2"}, Confidence: 0.6,
			},
			{
				ID: "pl-m48-cw-second", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.codeword", TargetPersonID: azhe.PersonID,
				Statement: codewordStmt, EvidenceEpisodeIDs: []string{"exp-m48-s1", "exp-m48-s2"}, Confidence: 0.6,
			},
		},
	)
	if err != nil || resSplit.Written != 1 {
		t.Fatalf("同批暗号+保密约定应归并为 1 条写入，实际 res=%+v err=%v", resSplit, err)
	}
	var activeCnt int
	var activeStmt string
	var activeEvRaw []byte
	if err := pg.WithGrowthTx(sim0, store.DB, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT count(*) FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION' AND status='active'`, azhe.PersonID).Row().Scan(&activeCnt); err != nil {
			return err
		}
		return tx.Raw(`SELECT statement, to_json(evidence_episode_ids) FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION' AND status='active'`, azhe.PersonID).Row().Scan(&activeStmt, &activeEvRaw)
	}); err != nil {
		t.Fatal(err)
	}
	var mergedEv []string
	if err := json.Unmarshal(activeEvRaw, &mergedEv); err != nil {
		t.Fatal(err)
	}
	slices.Sort(mergedEv)
	if activeCnt != 1 || !strings.Contains(activeStmt, "星海起浪") || !strings.Contains(activeStmt, "小鱼归港") || !slices.Equal(mergedEv, []string{"exp-m48-s1", "exp-m48-s2"}) {
		t.Fatalf("双新建归并结果异常: active=%d stmt=%q ev=%v", activeCnt, activeStmt, mergedEv)
	}

	// 2. 同批一条更新已有活跃暗号 + 另一条同主题新建“保密约定”（故意把新建排在更新之前）-> 旧行 superseded，仅 1 条 active
	t1 := t0.Add(7 * time.Hour)
	seedPriv(azhe, "exp-m48-s3", 1023, t1, "再次确认星海起浪回小鱼归港，一定要保密")
	seedPriv(azhe, "exp-m48-s4", 1024, t1.Add(time.Minute), "补充强调绝不外泄这个暗号")
	sim1 := pg.WithSimNow(ctx, t1.Add(2*time.Minute))
	if err := store.Growth.EnqueueExtractionJob(sim1, c.GrowthExtractionJob{
		ID: "job-m48-upd", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
		WindowStart: t1, WindowEnd: t1.Add(time.Minute),
		SourceExperienceIDs: []string{"exp-m48-s3", "exp-m48-s4"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	leaseUpd, err := store.Growth.AcquirePhase2Lease(sim1, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), "w-m48-upd", time.Minute)
	if err != nil || leaseUpd == nil {
		t.Fatalf("获取更新租约失败: %v", err)
	}
	rels, err := store.Growth.ListActiveRelationsForConsolidation(sim1, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), 16)
	if err != nil || len(rels) != 1 {
		t.Fatalf("应仅查到 1 条活跃暗号: rels=%+v err=%v", rels, err)
	}
	resUpd, err := store.Growth.CommitPhase2Detailed(sim1, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), leaseUpd.FencingToken, leaseUpd.OwnershipToken,
		[]string{"job-m48-upd"},
		[]c.PersonaLedgerEntry{
			{
				ID: "pl-m48-upd-sec-new", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.new_secrecy_rule", TargetPersonID: azhe.PersonID,
				Statement: secrecyStmt, EvidenceEpisodeIDs: []string{"exp-m48-s3", "exp-m48-s4"}, Confidence: 0.6,
			},
			{
				ID: "pl-m48-upd-cw", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: rels[0].CanonicalKey, TargetPersonID: azhe.PersonID,
				TargetLedgerID: rels[0].ID, Statement: codewordStmt + "（再次确认）",
				EvidenceEpisodeIDs: []string{"exp-m48-s3"}, Confidence: 0.65,
			},
		},
	)
	if err != nil || resUpd.Written != 1 {
		t.Fatalf("更新已有活跃暗号+新建保密约定应归并为 1 条更新，实际 res=%+v err=%v", resUpd, err)
	}
	var supersededCnt int
	var activeSupersedes string
	if err := pg.WithGrowthTx(sim1, store.DB, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT count(*) FILTER (WHERE status='active'), count(*) FILTER (WHERE status='superseded')
			FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION'`, azhe.PersonID).
			Row().Scan(&activeCnt, &supersededCnt); err != nil {
			return err
		}
		return tx.Raw(`SELECT statement, COALESCE(supersedes_id,''), to_json(evidence_episode_ids)
			FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION' AND status='active'`, azhe.PersonID).
			Row().Scan(&activeStmt, &activeSupersedes, &activeEvRaw)
	}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(activeEvRaw, &mergedEv); err != nil {
		t.Fatal(err)
	}
	slices.Sort(mergedEv)
	if activeCnt != 1 || supersededCnt != 1 || activeSupersedes != rels[0].ID || !strings.Contains(activeStmt, "星海起浪") || !slices.Equal(mergedEv, []string{"exp-m48-s1", "exp-m48-s2", "exp-m48-s3", "exp-m48-s4"}) {
		t.Fatalf("更新+新建归并后状态异常: active=%d superseded=%d supersedes=%q stmt=%q ev=%v",
			activeCnt, supersededCnt, activeSupersedes, activeStmt, mergedEv)
	}

	// 3. 反例保护：同一 TargetPersonID 下两条明确不同主题（饮食禁忌/过敏 vs 称呼/外号）共享相同证据 -> 不得误合并，落库 2 条 active
	other := bindPriv("m48-distinct-topics")
	seedPriv(other, "exp-m48-d1", 1031, t0, "我对芒果过敏不能吃芒果，平时叫我小鱼干就行")
	simD := pg.WithSimNow(ctx, t0.Add(time.Minute))
	if err := store.Growth.EnqueueExtractionJob(simD, c.GrowthExtractionJob{
		ID: "job-m48-distinct", OwnerPersonID: other.PersonID, Scope: event.ScopeUserPrivate,
		WindowStart: t0, WindowEnd: t0,
		SourceExperienceIDs: []string{"exp-m48-d1"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	leaseD, err := store.Growth.AcquirePhase2Lease(simD, other.PersonID, c.PrivateDMScope(other.PersonID), "w-m48-distinct", time.Minute)
	if err != nil || leaseD == nil {
		t.Fatalf("获取不同主题测试租约失败: %v", err)
	}
	resD, err := store.Growth.CommitPhase2Detailed(simD, other.PersonID, c.PrivateDMScope(other.PersonID), leaseD.FencingToken, leaseD.OwnershipToken,
		[]string{"job-m48-distinct"},
		[]c.PersonaLedgerEntry{
			{
				ID: "pl-m48-diet", OwnerPersonID: other.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: "rel.other.allergy", TargetPersonID: other.PersonID,
				Statement: "对方对芒果过敏，饮食忌口不能吃芒果", EvidenceEpisodeIDs: []string{"exp-m48-d1"}, Confidence: 0.6,
			},
			{
				ID: "pl-m48-nick", OwnerPersonID: other.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: "rel.other.nickname", TargetPersonID: other.PersonID,
				Statement: "对方喜欢被称呼为小鱼干（专属外号）", EvidenceEpisodeIDs: []string{"exp-m48-d1"}, Confidence: 0.6,
			},
		},
	)
	if err != nil || resD.Written != 2 {
		t.Fatalf("不同主题合法 L3 不应误合并，实际 res=%+v err=%v", resD, err)
	}
	if err := pg.WithGrowthTx(simD, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT count(*) FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION' AND status='active'`, other.PersonID).Row().Scan(&activeCnt)
	}); err != nil || activeCnt != 2 {
		t.Fatalf("不同主题应严格落库 2 条 active，实际 active=%d err=%v", activeCnt, err)
	}

	// 4. 反序回归：历史已存在活跃暗号 L_old，同批 entries[0] 为无 target_ledger_id 且与 L_old 满足 PersonaStatementVerySimilar
	// 的新别名 key，entries[1] 为显式携带 TargetLedgerID=L_old.ID 的更新 -> 不撞 seen[k] 误拒，旧行 superseded，仅 1 条 active
	t2 := t1.Add(7 * time.Hour)
	seedPriv(azhe, "exp-m48-s5", 1025, t2, "再次强调星海起浪回小鱼归港并保密")
	seedPriv(azhe, "exp-m48-s6", 1026, t2.Add(time.Minute), "确认不外泄星海起浪回小鱼归港")
	sim2 := pg.WithSimNow(ctx, t2.Add(2*time.Minute))
	if err := store.Growth.EnqueueExtractionJob(sim2, c.GrowthExtractionJob{
		ID: "job-m48-rev-sim", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
		WindowStart: t2, WindowEnd: t2.Add(time.Minute),
		SourceExperienceIDs: []string{"exp-m48-s5", "exp-m48-s6"}, Status: c.GrowthJobExtracted,
	}); err != nil {
		t.Fatal(err)
	}
	leaseRev, err := store.Growth.AcquirePhase2Lease(sim2, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), "w-m48-rev-sim", time.Minute)
	if err != nil || leaseRev == nil {
		t.Fatalf("获取反序回归租约失败: %v", err)
	}
	relsBeforeRev, err := store.Growth.ListActiveRelationsForConsolidation(sim2, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), 16)
	if err != nil || len(relsBeforeRev) != 1 {
		t.Fatalf("反序回归前应仅存在 1 条活跃暗号: rels=%+v err=%v", relsBeforeRev, err)
	}
	similarNewStmt := codewordStmt + "（再次确认，严格保密）"
	if !c.PersonaStatementVerySimilar(relsBeforeRev[0].Summary, similarNewStmt) {
		t.Fatalf("回归夹具必须与历史活跃行满足 PersonaStatementVerySimilar: old=%q new=%q", relsBeforeRev[0].Summary, similarNewStmt)
	}
	resRev, err := store.Growth.CommitPhase2Detailed(sim2, azhe.PersonID, c.PrivateDMScope(azhe.PersonID), leaseRev.FencingToken, leaseRev.OwnershipToken,
		[]string{"job-m48-rev-sim"},
		[]c.PersonaLedgerEntry{
			{
				ID: "pl-m48-rev-sim-first", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: "rel.azhe.similar_alias_first", TargetPersonID: azhe.PersonID,
				Statement: similarNewStmt, EvidenceEpisodeIDs: []string{"exp-m48-s5", "exp-m48-s6"}, Confidence: 0.6,
			},
			{
				ID: "pl-m48-rev-explicit-second", OwnerPersonID: azhe.PersonID, Scope: event.ScopeUserPrivate,
				Layer: c.LayerL3Relation, CanonicalKey: relsBeforeRev[0].CanonicalKey, TargetPersonID: azhe.PersonID,
				TargetLedgerID: relsBeforeRev[0].ID, Statement: codewordStmt + "（第三次确认）",
				EvidenceEpisodeIDs: []string{"exp-m48-s5"}, Confidence: 0.65,
			},
		},
	)
	if err != nil || resRev.Written != 1 {
		t.Fatalf("相似新建在前+显式 TargetLedgerID 更新在后应成功归并，实际 res=%+v err=%v", resRev, err)
	}
	if err := pg.WithGrowthTx(sim2, store.DB, nil, func(tx *gorm.DB) error {
		if err := tx.Raw(`SELECT count(*) FILTER (WHERE status='active'), count(*) FILTER (WHERE status='superseded')
			FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION'`, azhe.PersonID).
			Row().Scan(&activeCnt, &supersededCnt); err != nil {
			return err
		}
		return tx.Raw(`SELECT statement, COALESCE(supersedes_id,''), to_json(evidence_episode_ids)
			FROM persona_ledger WHERE scope='user_private' AND owner_person_id=? AND layer='L3_RELATION' AND status='active'`, azhe.PersonID).
			Row().Scan(&activeStmt, &activeSupersedes, &activeEvRaw)
	}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(activeEvRaw, &mergedEv); err != nil {
		t.Fatal(err)
	}
	slices.Sort(mergedEv)
	wantAllEv := []string{"exp-m48-s1", "exp-m48-s2", "exp-m48-s3", "exp-m48-s4", "exp-m48-s5", "exp-m48-s6"}
	if activeCnt != 1 || supersededCnt != 2 || activeSupersedes != relsBeforeRev[0].ID || !strings.Contains(activeStmt, "星海起浪") || !strings.Contains(activeStmt, "小鱼归港") || !slices.Equal(mergedEv, wantAllEv) {
		t.Fatalf("反序回归后状态异常: active=%d superseded=%d supersedes=%q stmt=%q ev=%v",
			activeCnt, supersededCnt, activeSupersedes, activeStmt, mergedEv)
	}
}
