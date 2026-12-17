package p2b2

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	sc "RaiseMyFish/internal/runtime/shadowcog"
	"fmt"
	"math"
	"strings"
	"testing"
)

func offlineRun() (DryRun, Report) {
	return DryRun{Meter: sc.ExperimentMeter{Store: inmem.NewShadowStore(), Phase: "dev", RunTag: "test"}}, Report{Manifest: Manifest{Protocol: Protocol{ContextTokens: []int{192, 320}, MinGain: .15}}}
}
func TestEqualTraceRule(t *testing.T) {
	d, r := offlineRun()
	d.Reflect = func(in c.ReasonerInput) (c.Proposal, error) {
		e := in.Events[0]
		body := "奇偶普通"
		// 用真实预算竞争构造负增益，避免依赖摘要错误吞掉原文。
		if strings.HasPrefix(e.Body, "目标") {
			body += strings.Repeat("甲", 300)
		}
		if e.Body == "新增" {
			body = "奇偶目标"
		}
		u := c.CognitionUnit{Projection: c.Projection{ID: fmt.Sprintf("v%d", e.Seq), Body: body, Status: c.Active, Access: in.Access, EvidenceIDs: []c.Evidence{e.Evidence}}}
		return c.Proposal{ToSeq: e.Seq, Changes: []c.Change{{Op: "upsert", Value: u}}}, nil
	}
	// 裁判固定偏向派生回答，使规则退化成为唯一否决条件。
	d.Judge = func(step Step, _ [2]string) ([2]int, error) {
		scores := [2]int{}
		if step.Question == "奇" {
			scores[0] = 1
		} else {
			scores[1] = 1
		}
		return scores, nil
	}
	for n := 8; n <= 11; n++ {
		tr := Trace{ID: fmt.Sprintf("m%d", n), Tier: "M"}
		for i := 1; i <= n; i++ {
			s := Step{Body: "普通", Question: "偶", Want: "目标"}
			if i%2 == 1 {
				s.Question = "奇"
			}
			if n == 8 && i == n {
				s.Body = "目标" + strings.Repeat("乙", 378)
			}
			if n == 11 && i == n {
				s.Body = "新增"
			}
			tr.Steps = append(tr.Steps, s)
		}
		if err := d.trace(t.Context(), tr, &r); err != nil {
			t.Fatal(err)
		}
	}
	r.summarize()
	for i := range r.Budgets {
		v := &r.Budgets[i]
		want := (1./11 - 1./8) / 4
		if math.Abs(v.M.RuleGain-want) > 1e-12 || v.ML.RuleGain != v.M.RuleGain || r.Verdict != "FAIL" || r.ReasonCode != "RULE_REGRESSION" {
			t.Fatal(v.M.RuleGain, r.Verdict, r.ReasonCode)
		}
	}
}

func TestIntentTraceTime(t *testing.T) {
	d, r := offlineRun()
	d.Judge = func(s Step, answers [2]string) ([2]int, error) {
		visible := strings.Contains(answers[0]+answers[1], "待思考：")
		if s.Day > 0 && (!strings.Contains(answers[0], "稍后想想计划") || !strings.Contains(answers[1], "稍后想想计划")) || visible != (s.Day == 0) {
			t.Errorf("第 %d 天意图可见性错误", s.Day)
		}
		return [2]int{}, nil
	}
	tr := Trace{ID: "expiry", Tier: "M"}
	for i, day := range []int{0, 0, 2, 2} {
		s := Step{Day: day, Body: "普通消息", Question: "计划", Want: "计划", Restart: i == 1 || i == 2}
		if i == 0 {
			s.Body = "稍后想想计划"
			s.Intent = true
		}
		tr.Steps = append(tr.Steps, s)
	}
	if err := d.trace(t.Context(), tr, &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Pairs) != 8 {
		t.Fatal("回放不完整")
	}
}
