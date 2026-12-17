package p2b2

import (
	"RaiseMyFish/internal/adapters/llm"
	"strings"
	"testing"
)

// 单位分盲评的数学上界为 1 - 实测 G0。这里仅用完整原文中的目标短语命中
// 代理证据可用性，忽略推理、歧义与猜中，补数不是模型盲评增益上界。
func TestDevV2Proxy(t *testing.T) {
	d, _ := offlineRun()
	p := Protocol{DatasetVersion: "v2", Phase: "dev", CodeSHA: strings.Repeat("b", 40), Scoring: "contains", ModelParams: "offline", ContextTokens: []int{192, 320, 512}}
	d.Protocol = p
	d.Prompts = llm.ReflectionPrompt + llm.AnswerPrompt
	m, err := Freeze(p, d.Prompts)
	if err != nil || m.SilenceSec != 90 || m.BacklogCount != 30 || m.MinGain != .15 {
		t.Fatal(m, err)
	}
	traces, err := m.Verify(p, d.Prompts)
	if err != nil || len(traces) != 12 {
		t.Fatal(len(traces), err)
	}
	counts := map[string]int{}
	for _, tr := range traces {
		counts[tr.Tier]++
		n := len(tr.Steps)
		if tr.Tier == "M" && (n < 8 || n > 12) || tr.Tier == "L" && (n < 16 || n > 24) {
			t.Fatal(tr.ID, n)
		}
	}
	if counts["S"] != 5 || counts["M"] != 4 || counts["L"] != 3 {
		t.Fatal(counts)
	}
	for _, change := range []func(*Protocol){func(q *Protocol) { q.DatasetVersion = "v1" }, func(q *Protocol) { q.BacklogCount = 31 }, func(q *Protocol) { q.SilenceSec = 89 }} {
		copyP := p
		change(&copyP)
		if _, err = m.Verify(copyP, d.Prompts); err == nil {
			t.Fatal("冻结漂移")
		}
	}
	r, err := d.Run(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range r.Budgets {
		if v.Leak || v.Unsafe || v.OverBudget || v.InfraErrorRate != 0 || v.L2ErrorRate != 0 || v.MissedCritical {
			t.Fatal(v)
		}
		// 同一预算内先算每条轨迹的均值，再等权汇总 M/L。
		sums := map[string]int{}
		for _, pair := range r.Pairs {
			if pair.Budget == v.ContextTokens {
				sums[pair.Trace] += pair.Rule[0]
			}
		}
		var coverage float64
		n := 0
		for _, cl := range r.Clusters {
			if cl.Budget == v.ContextTokens && cl.Tier != "S" {
				coverage += float64(sums[cl.Trace]) / float64(cl.Samples)
				n++
			}
		}
		if n != 7 {
			t.Fatal(n)
		}
		coverage /= float64(n)
		t.Logf("B=%d ML G0=%.6f proxy ceiling=%.6f", v.ContextTokens, coverage, 1-coverage)
		if 1-coverage < m.MinGain {
			t.Error("代理空间不足")
		}
	}
}
