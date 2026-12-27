package cognition

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"RaiseMyFish/internal/core/event"
)

func TestM48SchemaNormalizationAndPromptRules(t *testing.T) {
	// 1. 提示词须明示字段层级边界与同批 L3 不拆分约束，且不突破字节预算上限
	p1 := Phase1SystemInstruction()
	for _, want := range []string{"curiosity_valence", "target_person_id", "L2_PREF", "L3_RELATION", "保密"} {
		if !strings.Contains(p1, want) {
			t.Errorf("Phase1SystemInstruction 缺少 M4.8 约束 %q:\n%s", want, p1)
		}
	}
	if len(p1) > 1050 {
		t.Fatalf("Phase1SystemInstruction 字节过大(%d > 1050)", len(p1))
	}
	for name, p2 := range map[string]string{
		"global":     Phase2SystemInstruction(ConsolidationGlobalOwner, ConsolidationScopeGlobal),
		"private_dm": Phase2SystemInstruction("person:azhe", PrivateDMScope("person:azhe")),
	} {
		for _, want := range []string{"curiosity_valence", "target_person_id", "L2_PREF", "L3_RELATION", "保密"} {
			if !strings.Contains(p2, want) {
				t.Errorf("Phase2SystemInstruction(%s) 缺少 M4.8 约束 %q:\n%s", name, want, p2)
			}
		}
		if len(p2) > 1100 {
			t.Fatalf("Phase2SystemInstruction(%s) 字节过大(%d > 1100)", name, len(p2))
		}
	}

	// 2. Phase 1 解析防御性归一化：非 L2_PREF 的 curiosity_valence 归零，非 L3_RELATION 的 target_person_id 清空
	rawP1 := `{"status":"extracted","summary":"混合提取","candidates":[` +
		`{"layer":"L5_STATE","canonical_key":"state.mood","target_person_id":"person:azhe","statement":"今天心情不错","evidence_episode_ids":["ep-1"],"curiosity_valence":0.4},` +
		`{"layer":"L2_PREF","canonical_key":"pref.tea","target_person_id":"person:azhe","statement":"喜欢乌龙茶","evidence_episode_ids":["ep-1"],"curiosity_valence":0.6},` +
		`{"layer":"L3_RELATION","canonical_key":"rel.azhe.cw","target_person_id":"person:azhe","statement":"暗号星海起浪回小鱼归港","evidence_episode_ids":["ep-1"],"curiosity_valence":0.3}` +
		`]}`
	resP1, err := ParsePhase1ExtractionJSON(rawP1)
	if err != nil {
		t.Fatalf("Phase 1 合法混合批次不应因非关键字段失败: %v", err)
	}
	if len(resP1.Candidates) != 3 {
		t.Fatalf("期望 3 条候选，实际 %d", len(resP1.Candidates))
	}
	if resP1.Candidates[0].CuriosityValence != 0 || resP1.Candidates[0].TargetPersonID != "" {
		t.Fatalf("L5_STATE 非关键字段未归一化: %+v", resP1.Candidates[0])
	}
	if resP1.Candidates[1].CuriosityValence != 0.6 || resP1.Candidates[1].TargetPersonID != "" {
		t.Fatalf("L2_PREF 应保留 curiosity_valence 并清空 target_person_id: %+v", resP1.Candidates[1])
	}
	if resP1.Candidates[2].CuriosityValence != 0 || resP1.Candidates[2].TargetPersonID != "person:azhe" {
		t.Fatalf("L3_RELATION 应归零 curiosity_valence 并保留 target_person_id: %+v", resP1.Candidates[2])
	}

	// 3. Phase 2 解析防御性归一化：L5_STATE 携带非零 curiosity_valence 不连坐整批 L2_PREF，L2_PREF 携带 target_person_id 自动清空
	allowed := []string{"ep-1", "ep-2", "ep-3"}
	rawP2 := `{"done":true,"reason":"ok","proposals":[` +
		`{"layer":"L5_STATE","canonical_key":"state.today","target_person_id":"person:azhe","statement":"今天精神不错","evidence_episode_ids":["ep-1"],"curiosity_valence":0.5},` +
		`{"layer":"L2_PREF","canonical_key":"pref.oolong","target_person_id":"person:azhe","statement":"喜欢桂花乌龙","evidence_episode_ids":["ep-1","ep-2","ep-3"],"curiosity_valence":0.75}` +
		`]}`
	resP2, err := ParsePhase2ConsolidationJSON(rawP2, ConsolidationGlobalOwner, ConsolidationScopeGlobal, allowed)
	if err != nil {
		t.Fatalf("Phase 2 合法混合批次不应被非关键字段连坐拒绝: %v", err)
	}
	if len(resP2.Proposals) != 2 {
		t.Fatalf("期望 2 条提案，实际 %d", len(resP2.Proposals))
	}
	if resP2.Proposals[0].CuriosityValence != 0 || resP2.Proposals[0].TargetPersonID != "" {
		t.Fatalf("Phase 2 L5_STATE 非关键字段未清洗: %+v", resP2.Proposals[0])
	}
	if resP2.Proposals[1].CuriosityValence != 0.75 || resP2.Proposals[1].TargetPersonID != "" {
		t.Fatalf("Phase 2 L2_PREF 字段清洗异常: %+v", resP2.Proposals[1])
	}

	// 4. 反例保护：L2_PREF 超出 [-1,1]、NaN/Inf、L0_CORE、private_dm 越权、跨主体 L3 仍严格拒收
	if _, err := ParsePhase1ExtractionJSON(`{"status":"extracted","candidates":[{"layer":"L2_PREF","canonical_key":"pref.bad","statement":"超界","curiosity_valence":1.2}]}`); !errors.Is(err, ErrGrowthInvalidPayload) {
		t.Fatalf("Phase 1 L2_PREF 超界 curiosity_valence 必须拒绝，实际: %v", err)
	}
	if _, err := ParsePhase2ConsolidationJSON(`{"done":true,"proposals":[{"layer":"L2_PREF","canonical_key":"pref.bad","statement":"超界","evidence_episode_ids":["ep-1"],"curiosity_valence":-1.5}]}`, ConsolidationGlobalOwner, ConsolidationScopeGlobal, allowed); !errors.Is(err, ErrGrowthInvalidPayload) {
		t.Fatalf("Phase 2 L2_PREF 超界 curiosity_valence 必须拒绝，实际: %v", err)
	}
	if _, err := NormalizeGrowthCandidate(GrowthCandidate{Layer: LayerL5State, CanonicalKey: "state.nan", Statement: "s", CuriosityValence: float32(math.NaN())}); !errors.Is(err, ErrGrowthInvalidPayload) {
		t.Fatalf("非有限 NaN 必须在清洗前拦截，实际: %v", err)
	}
	if _, err := NormalizeGrowthCandidate(GrowthCandidate{Layer: LayerL5State, CanonicalKey: "state.inf", Statement: "s", CuriosityValence: float32(math.Inf(-1))}); !errors.Is(err, ErrGrowthInvalidPayload) {
		t.Fatalf("非有限 Inf 必须在清洗前拦截，实际: %v", err)
	}
	if _, err := ParsePhase2ConsolidationJSON(`{"done":true,"proposals":[{"layer":"L2_PREF","canonical_key":"pref.leak","statement":"越权","evidence_episode_ids":["ep-1"],"curiosity_valence":0.5}]}`, "person:azhe", PrivateDMScope("person:azhe"), allowed); !errors.Is(err, ErrGrowthScopeViolation) {
		t.Fatalf("private_dm 写 L2_PREF 必须返回 ErrGrowthScopeViolation，实际: %v", err)
	}
	if _, err := ParsePhase2ConsolidationJSON(`{"done":true,"proposals":[{"layer":"L3_RELATION","canonical_key":"rel.cross","target_person_id":"person:other","statement":"跨主体","evidence_episode_ids":["ep-1"],"curiosity_valence":0.5}]}`, "person:azhe", PrivateDMScope("person:azhe"), allowed); !errors.Is(err, ErrGrowthScopeViolation) {
		t.Fatalf("private_dm 跨主体 L3_RELATION 必须返回 ErrGrowthScopeViolation，实际: %v", err)
	}

	// 5. 底层纵深防御不变：ValidateCandidateScope / ValidateLedgerEntryForConsolidation / DecidePersona 仍拦截未清洗非法字段
	if _, err := ValidateCandidateScope(ConsolidationScopeGlobal, ConsolidationGlobalOwner, GrowthCandidate{
		Layer: LayerL5State, CanonicalKey: "state.raw", Statement: "s", CuriosityValence: 0.4,
	}); !errors.Is(err, ErrGrowthInvalidPayload) {
		t.Fatalf("底层 ValidateCandidateScope 应继续拦截非 L2_PREF 的非零 curiosity_valence，实际: %v", err)
	}
	if err := ValidateLedgerEntryForConsolidation(ConsolidationGlobalOwner, ConsolidationScopeGlobal, PersonaLedgerEntry{
		Scope: GrowthScopeSelf, Layer: LayerL5State, CanonicalKey: "state.raw", Statement: "s", CuriosityValence: 0.4,
	}); !errors.Is(err, ErrGrowthInvalidPayload) {
		t.Fatalf("底层 ValidateLedgerEntryForConsolidation 应继续拦截非 L2_PREF 的非零 curiosity_valence，实际: %v", err)
	}
	ctx3, entry3 := personaFixture(3)
	entry3.TargetPersonID = "person:azhe"
	if _, err := DecidePersona(ctx3, entry3); !errors.Is(err, ErrGrowthInvalidPayload) {
		t.Fatalf("底层 DecidePersona 应继续拦截非 L3_RELATION 的非空 target_person_id，实际: %v", err)
	}
}

func TestM48BatchL3RelationOverlapThemeAndMerge(t *testing.T) {
	// 1. 证据重叠度判定边界
	if !PersonaEvidenceHighlyOverlapping([]string{"ep-1", "ep-2"}, []string{"ep-2"}) {
		t.Fatal("子集包含应判定为高度重叠")
	}
	if !PersonaEvidenceHighlyOverlapping([]string{"ep-1", "ep-2", "ep-3"}, []string{"ep-1", "ep-2", "ep-4"}) {
		t.Fatal("2/3 重叠且 Jaccard=0.5 应判定为高度重叠")
	}
	if PersonaEvidenceHighlyOverlapping([]string{"ep-1", "ep-2"}, []string{"ep-2", "ep-3"}) {
		t.Fatal("1/2 低重叠不应判定为高度重叠")
	}
	if PersonaEvidenceHighlyOverlapping([]string{"ep-1"}, []string{"ep-2"}) {
		t.Fatal("零交集不应判定为高度重叠")
	}

	// 2. 同主题归并与反例保护
	baseCodeword := PersonaLedgerEntry{
		Scope: event.ScopeUserPrivate, OwnerPersonID: "person:azhe", Layer: LayerL3Relation,
		CanonicalKey: "relazhecodeword", TargetPersonID: "person:azhe",
		Statement: "和阿哲约定暗号：对方说「星海起浪」时我回「小鱼归港」",
	}
	secrecyNote := PersonaLedgerEntry{
		Scope: event.ScopeUserPrivate, OwnerPersonID: "person:azhe", Layer: LayerL3Relation,
		CanonicalKey: "relazhekeepsecret", TargetPersonID: "person:azhe",
		Statement: "答应阿哲对两人之间的暗号严格保密，绝不向第三方或群里外泄",
	}
	if !ShouldMergeBatchL3Relation(baseCodeword, secrecyNote, []string{"ep-1", "ep-2"}, []string{"ep-2"}) {
		t.Fatal("同主体、证据包含的暗号内容与保密约定应判定合并")
	}
	if !ShouldMergeBatchL3Relation(secrecyNote, baseCodeword, []string{"ep-2"}, []string{"ep-1", "ep-2"}) {
		t.Fatal("反序传入同主题暗号与保密约定亦应判定合并")
	}

	// 反例 1：同一 TargetPersonID 下饮食禁忌/过敏 vs 称呼/外号，即使共享完全相同证据也不得误合并
	allergy := PersonaLedgerEntry{
		Scope: event.ScopeUserPrivate, OwnerPersonID: "person:azhe", Layer: LayerL3Relation,
		CanonicalKey: "relazheallergy", TargetPersonID: "person:azhe",
		Statement: "阿哲对芒果过敏，饮食忌口不能吃芒果",
	}
	nickname := PersonaLedgerEntry{
		Scope: event.ScopeUserPrivate, OwnerPersonID: "person:azhe", Layer: LayerL3Relation,
		CanonicalKey: "relazhenickname", TargetPersonID: "person:azhe",
		Statement: "阿哲喜欢被我称呼为小哲（专属外号）",
	}
	if ShouldMergeBatchL3Relation(allergy, nickname, []string{"ep-1", "ep-2"}, []string{"ep-1", "ep-2"}) {
		t.Fatal("饮食过敏与称呼外号属于不同主题，共享证据也不得误合并")
	}
	// 反例 2：带保密要求的过敏 vs 暗号内容，互斥生活主题不得误合并
	allergySecret := allergy
	allergySecret.Statement = "阿哲对花生过敏，希望我替他保密不要在群里提"
	if ShouldMergeBatchL3Relation(allergySecret, baseCodeword, []string{"ep-1"}, []string{"ep-1"}) {
		t.Fatal("饮食过敏保密与暗号约定属于不同主题，不得误合并")
	}
	// 反例 3：不同 TargetPersonID 绝不合并
	otherPerson := secrecyNote
	otherPerson.TargetPersonID = "person:laodan"
	otherPerson.OwnerPersonID = "person:laodan"
	if ShouldMergeBatchL3Relation(baseCodeword, otherPerson, []string{"ep-1"}, []string{"ep-1"}) {
		t.Fatal("不同 TargetPersonID 不得合并")
	}

	// 3. Statement 优选：即使保密泛述字数更长，也必须保留具体暗号原文与应答方向
	if got := SelectPreferredRelationStatement(secrecyNote.Statement, baseCodeword.Statement); got != baseCodeword.Statement {
		t.Fatalf("应优先保留含暗号原文与应答方向的文案，实际: %q", got)
	}
	if got := SelectPreferredRelationStatement(baseCodeword.Statement, secrecyNote.Statement); got != baseCodeword.Statement {
		t.Fatalf("正序应保留具体暗号文案，实际: %q", got)
	}
	// 3b. 精修边界：“阿哲说这个暗号要保密，我答应了”不应误判含应答方向；首对引号为“暗号”时仍能识别后续真正引号“星海起浪”
	secrecyPromise := "阿哲说这个暗号要保密，我答应了"
	multiQuoteCodeword := "约定“暗号”为“星海起浪”，对方说星海起浪我回小鱼归港"
	multiQuoteOnly := "约定“暗号”为“星海起浪”"
	if rxRelationDirectionCue.MatchString(secrecyPromise) {
		t.Fatalf("纯保密承诺不应误判含应答方向: %q", secrecyPromise)
	}
	if !hasPairedCodewordQuotes(multiQuoteOnly) {
		t.Fatalf("首对引号为“暗号”时应继续识别后续具体暗号引号: %q", multiQuoteOnly)
	}
	if got := SelectPreferredRelationStatement(secrecyPromise, multiQuoteOnly); got != multiQuoteOnly {
		t.Fatalf("含具体暗号引号文案应优先于纯保密承诺，实际: %q", got)
	}
	if got := SelectPreferredRelationStatement(secrecyPromise, multiQuoteCodeword); got != multiQuoteCodeword {
		t.Fatalf("含后续暗号引号与应答方向文案应优先于纯保密承诺，实际: %q", got)
	}

	// 4. MergeBatchL3RelationChange：新建在前 + 更新历史行在后 -> 以更新历史行为宿主，保留 Update/SupersedesID/具体暗号与合并证据
	oldRow := PersonaLedgerEntry{ID: "pl-old-1", Status: "superseded", Layer: LayerL3Relation, CanonicalKey: "relazhecodeword", TargetPersonID: "person:azhe"}
	newSecrecy := secrecyNote
	newSecrecy.ID = "pl-new-sec"
	newSecrecy.EvidenceEpisodeIDs = []string{"ep-2", "ep-3"}
	updCodeword := baseCodeword
	updCodeword.ID = "pl-new-cw"
	updCodeword.Version = 2
	updCodeword.SupersedesID = "pl-old-1"
	updCodeword.EvidenceEpisodeIDs = []string{"ep-0", "ep-1", "ep-2"}

	merged, ok := MergeBatchL3RelationChange(
		PersonaChange{Insert: &newSecrecy},
		PersonaChange{Update: &oldRow, Insert: &updCodeword},
	)
	if !ok || merged.Update == nil || merged.Update.ID != "pl-old-1" || merged.Insert == nil {
		t.Fatalf("更新历史行与新建合并应保留更新宿主，实际: %+v ok=%v", merged, ok)
	}
	if merged.Insert.SupersedesID != "pl-old-1" || merged.Insert.CanonicalKey != "relazhecodeword" || merged.Insert.Statement != baseCodeword.Statement {
		t.Fatalf("合并后元数据或优选文案异常: %+v", merged.Insert)
	}
	wantEv := []string{"ep-0", "ep-1", "ep-2", "ep-3"}
	if !slices.Equal(merged.Insert.EvidenceEpisodeIDs, wantEv) {
		t.Fatalf("合并证据不符: got=%v want=%v", merged.Insert.EvidenceEpisodeIDs, wantEv)
	}

	// 不同历史行的两个 Update 不得互相吞并
	oldRow2 := oldRow
	oldRow2.ID = "pl-old-2"
	if _, ok := MergeBatchL3RelationChange(
		PersonaChange{Update: &oldRow, Insert: &updCodeword},
		PersonaChange{Update: &oldRow2, Insert: &newSecrecy},
	); ok {
		t.Fatal("更新不同历史行的两个变更不得合并")
	}
}
