package growth

import (
	"errors"
	"math"
	"testing"

	c "RaiseMyFish/internal/core/cognition"
)

func TestM48BuildValidatedEntriesDefensiveNormalizationAndGuardrails(t *testing.T) {
	// 1. L5_STATE 携带非零 curiosity_valence 且同批含携带 target_person_id 的合法 L2_PREF -> 自动归一化不连坐拒收
	entries, err := buildValidatedEntries(c.ConsolidationGlobalOwner, c.ConsolidationScopeGlobal, []c.GrowthCandidate{
		{
			Layer:              c.LayerL5State,
			CanonicalKey:       "state.mood",
			TargetPersonID:     "person:azhe",
			Statement:          "刚聊完心情很好",
			EvidenceEpisodeIDs: []string{"ep-1"},
			CuriosityValence:   0.65,
		},
		{
			Layer:              c.LayerL2Pref,
			CanonicalKey:       "pref.oolong",
			TargetPersonID:     "person:azhe",
			Statement:          "喜欢喝桂花乌龙茶",
			EvidenceEpisodeIDs: []string{"ep-1", "ep-2", "ep-3"},
			CuriosityValence:   0.8,
		},
		{
			Layer:              c.LayerL3Relation,
			CanonicalKey:       "rel.azhe.cw",
			TargetPersonID:     "person:azhe",
			Statement:          "暗号星海起浪回小鱼归港",
			EvidenceEpisodeIDs: []string{"ep-1"},
			CuriosityValence:   -0.3,
		},
	})
	if err != nil {
		t.Fatalf("非关键字段应归一化放行，不应连坐拒绝，实际错误: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("期望 3 条条目，实际 %d", len(entries))
	}
	if entries[0].CuriosityValence != 0 || entries[0].TargetPersonID != "" {
		t.Fatalf("L5_STATE 归一化异常: %+v", entries[0])
	}
	if entries[1].CuriosityValence != 0.8 || entries[1].TargetPersonID != "" {
		t.Fatalf("L2_PREF 归一化异常: %+v", entries[1])
	}
	if entries[2].CuriosityValence != 0 || entries[2].TargetPersonID != "person:azhe" {
		t.Fatalf("L3_RELATION 归一化异常: %+v", entries[2])
	}

	// 2. 反例：L2_PREF 超界、任意层 NaN/Inf、L0_CORE、private_dm 越权、跨主体 L3 仍严格拒收
	badCases := []struct {
		name  string
		owner string
		scope string
		cand  c.GrowthCandidate
		want  error
	}{
		{
			name:  "l2_curiosity_out_of_range",
			owner: c.ConsolidationGlobalOwner,
			scope: c.ConsolidationScopeGlobal,
			cand: c.GrowthCandidate{
				Layer: c.LayerL2Pref, CanonicalKey: "pref.oob", Statement: "超界", CuriosityValence: 1.05,
			},
			want: c.ErrGrowthInvalidPayload,
		},
		{
			name:  "l5_curiosity_nan",
			owner: c.ConsolidationGlobalOwner,
			scope: c.ConsolidationScopeGlobal,
			cand: c.GrowthCandidate{
				Layer: c.LayerL5State, CanonicalKey: "state.nan", Statement: "非有限", CuriosityValence: float32(math.NaN()),
			},
			want: c.ErrGrowthInvalidPayload,
		},
		{
			name:  "l5_curiosity_inf",
			owner: c.ConsolidationGlobalOwner,
			scope: c.ConsolidationScopeGlobal,
			cand: c.GrowthCandidate{
				Layer: c.LayerL5State, CanonicalKey: "state.inf", Statement: "无穷大", CuriosityValence: float32(math.Inf(1)),
			},
			want: c.ErrGrowthInvalidPayload,
		},
		{
			name:  "l0_core_immutable",
			owner: c.ConsolidationGlobalOwner,
			scope: c.ConsolidationScopeGlobal,
			cand: c.GrowthCandidate{
				Layer: c.LayerL0Core, CanonicalKey: "core.hack", Statement: "改核心",
			},
			want: c.ErrGrowthL0Immutable,
		},
		{
			name:  "private_dm_l2_pref_violation",
			owner: "person:azhe",
			scope: c.PrivateDMScope("person:azhe"),
			cand: c.GrowthCandidate{
				Layer: c.LayerL2Pref, CanonicalKey: "pref.dm", Statement: "私聊写全局偏好", CuriosityValence: 0.5,
			},
			want: c.ErrGrowthScopeViolation,
		},
		{
			name:  "private_dm_cross_person_l3_violation",
			owner: "person:azhe",
			scope: c.PrivateDMScope("person:azhe"),
			cand: c.GrowthCandidate{
				Layer: c.LayerL3Relation, CanonicalKey: "rel.other", TargetPersonID: "person:laodan", Statement: "跨主体",
			},
			want: c.ErrGrowthScopeViolation,
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := buildValidatedEntries(tc.owner, tc.scope, []c.GrowthCandidate{tc.cand}); !errors.Is(err, tc.want) {
				t.Fatalf("期望 %v，实际 %v", tc.want, err)
			}
		})
	}
}
