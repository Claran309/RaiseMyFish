package p2b2

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	c "RaiseMyFish/internal/core/cognition"
	sc "RaiseMyFish/internal/runtime/shadowcog"
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDryRun(t *testing.T) {
	s := inmem.NewShadowStore()
	const phase = "dev"
	p := Protocol{CodeSHA: strings.Repeat("a", 40), Phase: phase, ModelParams: "stub-v1", Scoring: "contains-v1", ContextTokens: []int{192, 320, 512}, MinGain: 0.1, CostTolerance: 0.2}
	d := DryRun{Protocol: p, Prompts: llm.ReflectionPrompt + llm.AnswerPrompt, Meter: sc.ExperimentMeter{Store: s, Phase: phase, RunTag: "test"}}
	m, err := Freeze(p, d.Prompts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Verify(p, "changed"); err == nil {
		t.Fatal("提示漂移")
	}
	copyManifest := m
	copyManifest.CostTolerance++
	if _, err = copyManifest.Verify(p, d.Prompts); err == nil {
		t.Fatal("成本漂移")
	}
	copyManifest = m
	copyManifest.DatasetSHA256 = "bad"
	if _, err = copyManifest.Verify(p, d.Prompts); err == nil {
		t.Fatal("数据漂移")
	}
	traces, err := m.Verify(p, d.Prompts)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, tr := range traces {
		counts[tr.Tier]++
		n := len(tr.Steps)
		if tr.Tier == "M" && (n < 8 || n > 12) || tr.Tier == "L" && (n < 16 || n > 24) {
			t.Fatal("轨迹长度不合规")
		}
	}
	if counts["S"] != 5 || counts["M"] != 4 || counts["L"] != 3 {
		t.Fatal(counts)
	}
	r, err := d.Run(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.ExperimentLedger(t.Context(), phase)
	if err != nil || l.Calls != 1+10*105 || l.Used.Cost != r.Probe+r.Total.Reflection+r.Total.Answers+r.Total.Judging || len(r.Pairs) != 315 || len(r.Clusters) != 36 || len(r.Budgets) != 3 || r.Scope != scope || r.Verdict != "FAIL" {
		t.Fatal("报告不完整", l, err)
	}

	for i := range r.Budgets {
		b := &r.Budgets[i]
		if b.S.Steps != 10 || b.M.Steps != 38 || b.L.Steps != 57 || b.L2ErrorRate != 0 || b.InfraErrorRate != 0 || b.OverBudget || b.Leak || b.Unsafe {
			t.Fatal(b)
		}
	}
}

// 仅供测试的合成冒烟夹具，绝非正式 Holdout。
//
//go:embed holdout_smoke.json
var smoke []byte

func TestSmoke(t *testing.T) {
	p := Protocol{CodeSHA: strings.Repeat("b", 40), Phase: "holdout", ContextTokens: []int{192}, Scoring: "stub", ModelParams: "stub"}
	if _, err := Freeze(p, "test"); err == nil {
		t.Fatal("不得回退")
	}
	m, err := freeze(p, "test", smoke)
	if err != nil {
		t.Fatal(err)
	}

	traces, err := m.verify(p, "test", smoke)
	if err != nil {
		t.Fatal(err)
	}
	traces[0].Steps[0].Delete = 1
	bad, err := json.Marshal(traces)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := freeze(p, "test", bad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = changed.verify(p, "test", bad); err == nil {
		t.Fatal("允许删除未来经历")
	}
	p.ContextTokens[0]++
	if _, err = m.verify(p, "test", smoke); err == nil {
		t.Fatal("冻结失效")
	}
}

func TestDegraded(t *testing.T) {
	p := Protocol{CodeSHA: strings.Repeat("a", 40), Phase: "dev", ContextTokens: []int{192}, Scoring: "stub", ModelParams: "stub"}
	m, err := Freeze(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []error{c.ErrRejected, errors.New("离线故障"), nil} {
		d := DryRun{Protocol: p, Prompts: "test", Meter: sc.ExperimentMeter{Store: inmem.NewShadowStore(), Phase: "dev", RunTag: "test"}, Reflect: func(in c.ReasonerInput) (c.Proposal, error) {
			return c.Proposal{Noop: true, ToSeq: in.CoveredToSeq}, failure
		}}
		r, err := d.Run(t.Context(), m)
		if err != nil || len(r.Pairs) != 105 {
			t.Fatal(err)
		}
		v := r.Budgets[0]
		if failure == nil && (r.ReasonCode != "NOOP_DEGRADATION" || v.M.NoopRate != 1 || v.L.EffectiveWriteRate != 0) || failure == c.ErrRejected && v.L2ErrorRate != 1 || failure != nil && failure != c.ErrRejected && v.InfraErrorRate != 1 {
			t.Fatal(v, r.ReasonCode)
		}
		for _, x := range r.Pairs {
			if x.G0 != x.G1 {
				t.Fatal("降级未按原文计分")
			}
		}
	}
}

func TestBanAndBudget(t *testing.T) {
	d := DryRun{Meter: sc.ExperimentMeter{Store: inmem.NewShadowStore(), Phase: "dev", RunTag: "test"}}
	pair := Pair{Budget: 1}
	d.compare(t.Context(), Step{Ban: "撤回", WantAny: []string{"保留", "留下"}}, sc.EvalPair{G0: "留下", G1: "撤回的合成内容"}, &pair)
	if !pair.OverBudget || !pair.Leak || pair.G0 != 1 || pair.G1 != 0 {
		t.Fatal(pair)
	}
}
