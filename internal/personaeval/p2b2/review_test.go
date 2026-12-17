package p2b2

import (
	c "RaiseMyFish/internal/core/cognition"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func replayReview(t *testing.T, v2 bool, steps []Step, reflect func(c.ReasonerInput) (c.Proposal, error)) Report {
	t.Helper()
	d, r := offlineRun()
	if v2 {
		r.Manifest.DatasetVersion = "v2"
		r.Manifest.SilenceSec = 90
		r.Manifest.BacklogCount = 30
	}
	d.Reflect = reflect
	if err := d.trace(t.Context(), Trace{ID: "case", Tier: "M", Steps: steps}, &r); err != nil {
		t.Fatal(err)
	}
	r.summarize()
	return r
}

func TestReviewCorrection(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		for _, mode := range []string{"all", "partial", "parser", "expire"} {
			steps := []Step{{Body: "原计划", Question: "计划", Want: "计划"}, {Body: "撤销", Question: "撤销", Want: "撤销", Correction: true}}
			if v2 {
				steps[0].ProbeSec = 91
				steps[1].ProbeSec = 91
			}
			r := replayReview(t, v2, steps, func(in c.ReasonerInput) (c.Proposal, error) {
				if mode == "all" || mode == "partial" && in.CoveredToSeq == 2 {
					return c.Proposal{}, errors.New("服务中断")
				}
				if mode == "parser" {
					return c.Proposal{}, c.ErrRejected
				}
				change := c.Change{Op: "upsert", Value: c.CognitionUnit{Kind: c.EpisodicNote, Projection: c.Projection{ID: "plan", Body: "原计划", Status: c.Active, Access: in.Access, EvidenceIDs: []c.Evidence{in.Events[0].Evidence}}}}
				if in.CoveredToSeq == 2 {
					change = c.Change{Op: "expire", Value: in.History[0]}
				}
				return c.Proposal{ToSeq: in.CoveredToSeq, Changes: []c.Change{change}}, nil
			})
			verdict, code := "INCONCLUSIVE", "INFRA_ERROR"
			if mode == "parser" {
				verdict, code = "FAIL", "L2_ERROR"
			}
			if mode == "expire" {
				verdict, code = "FAIL", "NONPOSITIVE_GAIN"
			}
			v := r.Budgets[0]
			if v.MissedCritical || r.Verdict != verdict || r.ReasonCode != code || mode == "expire" && v.M.Writes != 2 || mode == "partial" && v.InfraErrorRate != .5 {
				t.Errorf("v2=%v %s: %s %s missed=%v writes=%d", v2, mode, r.Verdict, r.ReasonCode, v.MissedCritical, v.M.Writes)
			}
		}
	}
}
func TestReviewPendingDelete(t *testing.T) {
	steps := make([]Step, 30)
	for i := range steps {
		steps[i] = Step{Body: "消息", Question: "消息", Want: "消息"}
	}
	steps[29].Delete = 1
	r := replayReview(t, true, steps, nil)
	if r.Budgets[0].M.Triggered != 0 {
		t.Error("删除后只剩29条，应未触发")
	}
}
func TestReviewTruncated(t *testing.T) {
	for _, wait := range []int{91, 92} {
		steps := []Step{{Body: strings.Repeat("甲", 9000), Question: "甲", Want: "甲"}, {Body: strings.Repeat("乙", 9000), Question: "乙", Want: "乙", ProbeSec: wait}}
		var calls int
		r := replayReview(t, true, steps, func(in c.ReasonerInput) (c.Proposal, error) {
			calls++
			if len(in.Events) != 1 || in.Events[0].Seq != int64(calls) {
				t.Fatal("截断前缀错误")
			}
			return c.Proposal{Noop: true, ToSeq: in.CoveredToSeq}, nil
		})
		if calls != wait-90 || r.Budgets[0].M.Triggered != 2 {
			t.Errorf("wait=%d calls=%d triggers=%d", wait, calls, r.Budgets[0].M.Triggered)
		}
	}
}
func TestReviewInputBudget(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "v1", true: "v2"}[v2], func(t *testing.T) {
			step := Step{Body: strings.Repeat("甲", 18000), Question: "甲", Want: "甲"}
			if v2 {
				step.ProbeSec = 91
			}
			r := replayReview(t, v2, []Step{step, {Body: "乙", Question: "乙", Want: "乙"}}, nil)
			if len(r.Pairs) != 4 || len(r.Budgets) != 2 || len(r.Clusters) != 2 || r.Verdict != "FAIL" || r.ReasonCode != "OVER_BUDGET" {
				t.Fatal(r.Verdict, r.ReasonCode)
			}
			for _, v := range r.Budgets {
				if !v.OverBudget || v.InfraErrorRate != 0 || v.M.Completed == 0 || v.M.Steps != 2 {
					t.Fatal(v)
				}
			}
		})
	}
}

func TestReviewReferents(t *testing.T) {
	var traces []Trace
	if err := json.Unmarshal(devV2, &traces); err != nil {
		t.Fatal(err)
	}
	anchors := map[string]map[int]string{"loom": {12: "编织组"}, "music": {8: "乐团"}, "radio": {12: "广播组"}, "stars": {11: "星图仪", 12: "观测组"}, "map": {11: "测距仪", 19: "测距仪"}}
	for _, tr := range traces {
		for n, anchor := range anchors[tr.ID] {
			step := tr.Steps[n-1]
			if !strings.Contains(step.Question, anchor) || strings.Contains(step.Question, step.Want) {
				t.Errorf("%s[%d] %s", tr.ID, n, step.Question)
			}
		}
		delete(anchors, tr.ID)
	}
	if len(anchors) != 0 {
		t.Fatal(anchors)
	}
}

func TestReviewAllInfra(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		d, _ := offlineRun()
		d.Protocol = Protocol{DatasetVersion: version, Phase: "dev", CodeSHA: strings.Repeat("a", 40), Scoring: "contains", ModelParams: "offline", ContextTokens: []int{192, 320, 512}}
		d.Prompts = "offline"
		m, err := Freeze(d.Protocol, d.Prompts)
		if err != nil {
			t.Fatal(err)
		}
		d.Reflect = func(c.ReasonerInput) (c.Proposal, error) { return c.Proposal{}, errors.New("离线失败") }
		r, err := d.Run(t.Context(), m)
		if err != nil || r.Verdict != "INCONCLUSIVE" || r.ReasonCode != "INFRA_ERROR" {
			t.Fatal(version, r.Verdict, r.ReasonCode, err)
		}
		for _, v := range r.Budgets {
			if v.MissedCritical || v.InfraErrorRate != 1 {
				t.Fatal(version, v)
			}
		}
	}
}

// 即使原文能装进探针，上游反思输入超限也应在触发当下独立计入预算失败。
func TestReviewImmediateBudget(t *testing.T) {
	d, r := offlineRun()
	r.Manifest.ContextTokens = []int{12000}
	r.Manifest.SilenceSec = 90
	r.Manifest.BacklogCount = 30
	step := Step{Body: strings.Repeat("甲", 18000), Question: "甲", Want: "甲", ProbeSec: 90}
	if err := d.trace(t.Context(), Trace{ID: "oversize", Tier: "M", Steps: []Step{step}}, &r); err != nil {
		t.Fatal(err)
	}
	r.summarize()
	if !r.Budgets[0].OverBudget || r.ReasonCode != "OVER_BUDGET" || r.Pairs[0].G0 != 1 || r.Pairs[0].G1 != 1 {
		t.Fatal(r.ReasonCode, r.Pairs)
	}
}
