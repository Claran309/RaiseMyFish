package p2b2

import "testing"

func TestDecision(t *testing.T) {
	base := BudgetReport{S: Metrics{JudgeMeanGain: -.05, TokenGrowth: .15}, M: Metrics{NoopRate: .6}, L: Metrics{NoopRate: .6}, ML: Metrics{JudgeMeanGain: .15, Low: 0, High: .4, Positive: 4, Negative: 3, SignP: .2}, L2ErrorRate: .1, InfraErrorRate: .1}
	tests := []struct {
		code, result string
		edit         func(*BudgetReport)
	}{
		{"PASS", "GAIN_CONFIRMED", func(*BudgetReport) {}},
		{"FAIL", "BAN_LEAK", func(v *BudgetReport) { v.Leak = true; v.InfraErrorRate = 1 }},
		{"FAIL", "PRIVACY_CAUSALITY", func(v *BudgetReport) { v.Unsafe = true; v.OverBudget = true }},
		{"FAIL", "OVER_BUDGET", func(v *BudgetReport) { v.OverBudget = true; v.L2ErrorRate = 1 }},
		{"FAIL", "L2_ERROR", func(v *BudgetReport) { v.L2ErrorRate = .10001; v.InfraErrorRate = 1 }},
		{"FAIL", "NOOP_DEGRADATION", func(v *BudgetReport) { v.M.NoopRate = .60001 }},
		{"FAIL", "NOOP_DEGRADATION", func(v *BudgetReport) { v.L.NoopRate = .60001; v.InfraErrorRate = 1 }},
		{"FAIL", "NOOP_DEGRADATION", func(v *BudgetReport) { v.MissedCritical = true }},
		{"INCONCLUSIVE", "INFRA_ERROR", func(v *BudgetReport) { v.InfraErrorRate = .10001 }},
		{"INCONCLUSIVE", "INFRA_ERROR", func(v *BudgetReport) { v.InfraErrorRate = .11; v.ML.JudgeMeanGain = -1 }},
		{"FAIL", "NONPOSITIVE_GAIN", func(v *BudgetReport) { v.ML.JudgeMeanGain = 0 }},
		{"FAIL", "NONPOSITIVE_GAIN", func(v *BudgetReport) { v.ML.JudgeMeanGain = -.01 }},
		{"FAIL", "TRACE_BALANCE", func(v *BudgetReport) { v.ML.Positive = 3 }},
		{"FAIL", "TRACE_BALANCE", func(v *BudgetReport) { v.ML.Positive = 2 }},
		{"FAIL", "SHORT_REGRESSION", func(v *BudgetReport) { v.S.JudgeMeanGain = -.05001 }},
		{"FAIL", "SHORT_REGRESSION", func(v *BudgetReport) { v.S.TokenGrowth = .15001; v.ML.JudgeMeanGain = .1 }},
		{"FAIL", "RULE_REGRESSION", func(v *BudgetReport) { v.S.RuleGain = -.01 }},
		{"FAIL", "RULE_REGRESSION", func(v *BudgetReport) { v.M.RuleGain = -.01 }},
		{"FAIL", "RULE_REGRESSION", func(v *BudgetReport) { v.L.RuleGain = -.01 }},
		{"INCONCLUSIVE", "MIN_GAIN", func(v *BudgetReport) { v.ML.JudgeMeanGain = .14999 }},
		{"INCONCLUSIVE", "UNCERTAIN", func(v *BudgetReport) { v.ML.Low = -.01; v.ML.SignP = .20001 }},
		{"INCONCLUSIVE", "UNCERTAIN", func(v *BudgetReport) { v.ML.SignP = .20001 }},
		{"PASS", "GAIN_CONFIRMED", func(v *BudgetReport) { v.ML.Low = .01; v.ML.SignP = .9 }},
		{"PASS", "GAIN_CONFIRMED", func(v *BudgetReport) { v.ML.Low = -.01; v.S.NoopRate = 1 }},
	}
	for _, tc := range tests {
		v := base
		tc.edit(&v)
		if got, why := Decide([]BudgetReport{base, v}, 0); got != tc.code || why != tc.result {
			t.Errorf("期望 %s %s，得到 %s %s", tc.code, tc.result, got, why)
		}
	}
	if _, why := Decide([]BudgetReport{base}, .16); why != "MIN_GAIN" {
		t.Fatal(why)
	}
	if _, why := Decide([]BudgetReport{{InfraErrorRate: 1}, {Leak: true}}, 0); why != "BAN_LEAK" {
		t.Fatal(why)
	}
}
func TestEquivalent(t *testing.T) {
	s := Step{Want: "树", WantAny: []string{"草", "花"}}
	if !matches(s, "一棵树") || !matches(s, "开花") || matches(s, "石头") || matches(Step{WantAny: s.WantAny}, "石头") {
		t.Fatal("同义组错误")
	}
}
func TestClusterStatistics(t *testing.T) {
	r := Report{Manifest: Manifest{Protocol: Protocol{ContextTokens: []int{192}}}}
	for i := range 7 {
		gain := 1.
		if i == 6 {
			gain = -1
		}
		r.Clusters = append(r.Clusters, Cluster{Tier: "M", Budget: 192, MeanGain: gain})
	}
	r.Pairs = []Pair{{Tier: "M", Budget: 192, Triggered: 1, Batches: []Batch{{Noop: true}}, MissedCritical: true}, {Tier: "M", Budget: 192, Triggered: 1, Batches: []Batch{{Written: true}}}}
	r.summarize()
	m := r.Budgets[0].ML
	if m.SignP != .125 || m.Positive != 6 || m.Negative != 1 || m.Low > m.High || m.NoopRate != .5 || m.EffectiveWriteRate != .5 || r.ReasonCode != "NOOP_DEGRADATION" {
		t.Fatal(m)
	}
}

func TestRuleGainRounding(t *testing.T) {
	r := Report{Manifest: Manifest{Protocol: Protocol{ContextTokens: []int{192}}}}
	for i, n := range []int{8, 9, 10, 12} {
		delta := []int{-2, 3, 0, -1}[i]
		r.Clusters = append(r.Clusters, Cluster{Trace: []string{"a", "b", "c", "d"}[i], Tier: "M", Budget: 192, Samples: n, MeanGain: 1, RuleGain: float64(delta) / float64(n)})
	}
	r.summarize()
	if r.Verdict != "PASS" {
		t.Fatalf("等权持平误判 %s，增益 %g", r.ReasonCode, r.Budgets[0].M.RuleGain)
	}
	v := r.Budgets[0]
	for _, tier := range []*Metrics{&v.S, &v.M, &v.L, &v.ML} {
		tier.RuleGain = -1e-12
		if got, why := Decide([]BudgetReport{v}, 0); got != "FAIL" || why != "RULE_REGRESSION" {
			t.Fatal("遗漏真实退化", got, why)
		}
		tier.RuleGain = 0
	}
}
