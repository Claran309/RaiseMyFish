package p2b2

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	sc "RaiseMyFish/internal/runtime/shadowcog"
	"encoding/json"
	"strings"
	"testing"
)

func TestDryRun(t *testing.T) {
	s := inmem.NewShadowStore()
	for _, phase := range []string{"dev", "holdout"} {
		p := Protocol{CodeSHA: strings.Repeat("a", 40), Phase: phase, ModelParams: "stub-v1", Scoring: "contains-v1", ContextTokens: 128, MinGain: 0.1, CostTolerance: 0.2}
		d := DryRun{p, llm.ReflectionPrompt + llm.AnswerPrompt, sc.ExperimentMeter{Store: s, Phase: phase, RunTag: "test"}}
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
		r, err := d.Run(t.Context(), m)
		if err != nil {
			t.Fatal(err)
		}
		l, err := s.ExperimentLedger(t.Context(), phase)
		if err != nil || l.Calls != 41 || l.Used.Cost != r.Probe+r.Total.Reflection+r.Total.Answers+r.Total.Judging || len(r.Pairs) != 10 || len(r.Clusters) != 5 || r.SignP != 1 || len(r.Regressions) != 0 {
			t.Fatal("报告不完整", l, err)
		}
		for _, v := range r.Pairs {
			if v.G0 != 1 || v.G1 != 1 || v.Cost.Reflection == 0 {
				t.Fatal("样本缺失", v)
			}
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(raw))
	}
}
