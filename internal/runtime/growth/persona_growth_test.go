package growth

import (
	"encoding/json"
	"testing"

	c "RaiseMyFish/internal/core/cognition"
)

func TestPhase2CuriosityCandidate(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		want   float32
		reject bool
	}{
		{"0.75", .75, false}, {"-1", -1, false}, {"1.1", 0, true},
	} {
		var cand c.GrowthCandidate
		if err := json.Unmarshal([]byte(`{"layer":"L2_PREF","canonical_key":"tea","statement":"想了解茶","curiosity_valence":`+tc.raw+`}`), &cand); err != nil {
			t.Fatal(err)
		}
		rows, err := buildValidatedEntries(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, []c.GrowthCandidate{cand})
		if tc.reject {
			if err == nil {
				t.Errorf("未拒绝 %s", tc.raw)
			}
		} else if err != nil || len(rows) != 1 || rows[0].CuriosityValence != tc.want {
			t.Errorf("输入 %s，输出 %+v，错误 %v", tc.raw, rows, err)
		}
	}
}
