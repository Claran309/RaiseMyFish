package cognition

import (
	"errors"
	"strings"
	"testing"
)

func TestM49GlobalRelationFilter(t *testing.T) {
	for _, prompt := range []string{Phase1SystemInstruction(), Phase2SystemInstruction(ConsolidationGlobalOwner, ConsolidationScopeGlobal)} {
		if !strings.Contains(prompt, "global_self严禁L3_RELATION") || !strings.Contains(prompt, "private_dm:<person_id>") {
			t.Error("缺少全局关系禁令或私聊限定")
		}
	}
	const raw = `{"done":true,"proposals":[
{"layer":"L3_RELATION","canonical_key":"rel.test","statement":"约定","evidence_episode_ids":["ep1"]},
{"layer":"L2_PREF","canonical_key":"pref.test","statement":"喜欢茶","evidence_episode_ids":["ep1","ep2","ep3"]}]}`
	parse := func(input string) (GrowthPhase2Response, error) {
		return ParsePhase2ConsolidationJSON(input, ConsolidationGlobalOwner, ConsolidationScopeGlobal, []string{"ep1", "ep2", "ep3"})
	}
	for _, target := range []string{"", `"target_person_id":"person:test",`} {
		out, err := parse(strings.Replace(raw, `"layer"`, target+`"layer"`, 1))
		if err != nil || len(out.Proposals) != 1 || out.Proposals[0].Layer != LayerL2Pref || out.SkippedGlobalRelations != 1 {
			t.Errorf("全局应仅保留偏好，实际 %+v %v", out, err)
		}
	}
	if _, err := parse(strings.Replace(raw, "ep3", "fake", 1)); !errors.Is(err, ErrGrowthInvalidPayload) {
		t.Errorf("未拒绝伪造证据 %v", err)
	}
	out, err := parse(`{"done":true,"proposals":[{"layer":"L3_RELATION"},{"layer":"L3_RELATION","evidence_episode_ids":["fake"]}]}`)
	if err != nil || !out.Done || len(out.Proposals) != 0 || out.SkippedGlobalRelations != 2 {
		t.Fatalf("全过滤应可正常完成 %+v %v", out, err)
	}
}
