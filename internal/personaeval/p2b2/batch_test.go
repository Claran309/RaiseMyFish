package p2b2

import (
	c "RaiseMyFish/internal/core/cognition"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestBatchBoundaries(t *testing.T) {
	for _, x := range []struct {
		n, wait, calls int
		state          string
	}{
		{1, 89, 0, "untriggered"}, {1, 90, 0, "in_flight"}, {1, 91, 1, "committed"},
		{29, 0, 0, "untriggered"}, {30, 0, 0, "in_flight"}, {30, 1, 1, "committed"}, {30, 90, 1, "committed"},
	} {
		d, r := offlineRun()
		r.Manifest.DatasetVersion = "v2"
		r.Manifest.SilenceSec = 90
		r.Manifest.BacklogCount = 30
		tr := Trace{ID: "clock", Tier: "M"}
		for i := 1; i <= x.n; i++ {
			step := Step{Body: "消息", Question: "标志", Want: "标志"}
			if i == x.n {
				step.Intent = true
				step.ProbeSec = x.wait
			}
			tr.Steps = append(tr.Steps, step)
		}
		calls := 0
		d.Reflect = func(in c.ReasonerInput) (c.Proposal, error) {
			calls++
			e := in.Events[len(in.Events)-1]
			u := c.CognitionUnit{Projection: c.Projection{ID: "summary", Body: "标志", Access: in.Access, Status: c.Active, EvidenceIDs: []c.Evidence{e.Evidence}}}
			return c.Proposal{ToSeq: in.CoveredToSeq, Changes: []c.Change{{Op: "upsert", Value: u}}}, nil
		}
		if err := d.trace(t.Context(), tr, &r); err != nil {
			t.Fatal(err)
		}
		r.summarize()
		p := r.Pairs[len(r.Pairs)-1]
		m := r.Budgets[0].M
		if calls != x.calls || p.G0 != 0 || p.G1 != x.calls || p.State != x.state || m.Triggered > 1 || m.Completed != x.calls || m.Steps != x.n || r.Budgets[0].InfraErrorRate != 0 || r.Budgets[0].MissedCritical != (x.calls == 0) {
			t.Errorf("%+v calls=%d G1=%d missed=%v", x, calls, p.G1, r.Budgets[0].MissedCritical)
		}
	}
}

// v1 原始经历配合合成无关摘要，只检验位置和可用性，不能推断历史盲评退化已消除。
func TestDevEvidencePositions(t *testing.T) {
	var traces []Trace
	if err := json.Unmarshal(dev, &traces); err != nil {
		t.Fatal(err)
	}
	for _, tr := range traces {
		if tr.ID != "garden" && tr.ID != "draft" {
			continue
		}
		for _, b := range []int{192, 320, 512} {
			d, r := offlineRun()
			r.Manifest.ContextTokens = []int{b}
			d.Reflect = func(in c.ReasonerInput) (c.Proposal, error) {
				e := in.Events[0]
				if e.Seq == 1 || e.Seq == 10 {
					return c.Proposal{Noop: true, ToSeq: e.Seq}, nil
				}
				u := c.CognitionUnit{Projection: c.Projection{ID: fmt.Sprint("v", e.Seq), Body: strings.Repeat("旁支", 25), Access: in.Access, Status: c.Active, EvidenceIDs: []c.Evidence{e.Evidence}}}
				return c.Proposal{ToSeq: e.Seq, Changes: []c.Change{{Op: "upsert", Value: u}}}, nil
			}
			n := 0
			d.Judge = func(step Step, a [2]string) ([2]int, error) {
				n++
				garden := tr.ID == "garden" && (n == 12 || n == 16 || n == 14 && b == 192 || n == 15 && b <= 320 || n == 17 && b == 512)
				draft := tr.ID == "draft" && n == 11 && b == 512
				if !garden && !draft {
					return [2]int{}, nil
				}
				rank := func(text string) int {
					for i, v := range strings.Split(text, "\n") {
						if strings.Contains(v, step.Want) {
							return i + 1
						}
					}
					return 0
				}
				g0, g1 := rank(a[n%2]), rank(a[1-n%2])
				t.Logf("%s[%d] B%d G0=%d G1=%d", tr.ID, n, b, g0, g1)
				// 无词法交集的 draft[11] 基线就在第 11 位，不能凭空加分。
				if g1 == 0 || g1 > g0 || garden && g1 > 7 {
					t.Error("目标证据沉降")
				}
				return [2]int{}, nil
			}
			if err := d.trace(t.Context(), tr, &r); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestFrozenBatchPrefix(t *testing.T) {
	d, r := offlineRun()
	r.Manifest.SilenceSec = 90
	r.Manifest.BacklogCount = 30
	tr := Trace{ID: "prefix", Tier: "M"}
	for range 29 {
		tr.Steps = append(tr.Steps, Step{Body: "旧消息", Question: "旧", Want: "旧"})
	}
	// 第三十条恰在静默触发瞬间到达。时钟先处理到期信号，只提交此前的前缀。
	tr.Steps = append(tr.Steps, Step{GapSec: 90, Body: "新消息", Question: "新消息", Want: "新消息", Correction: true, ProbeSec: 1})
	d.Reflect = func(in c.ReasonerInput) (c.Proposal, error) {
		if len(in.Events) != 29 || in.CoveredToSeq != 29 {
			t.Fatal("在途反思读取未来经历")
		}
		return c.Proposal{Noop: true, ToSeq: 29}, nil
	}
	if err := d.trace(t.Context(), tr, &r); err != nil {
		t.Fatal(err)
	}
	r.summarize()
	v := r.Budgets[0]
	last := r.Pairs[len(r.Pairs)-1]
	if v.M.Triggered != 1 || v.M.Completed != 1 || v.M.NoopRate != 1 || !v.MissedCritical || last.G0 != 1 || last.G1 != 1 || v.InfraErrorRate != 0 {
		t.Fatal(v, last)
	}
}

func TestCriticalBatchEvidence(t *testing.T) {
	for _, mode := range []string{"noop", "unrelated", "failure"} {
		d, r := offlineRun()
		r.Manifest.SilenceSec = 90
		r.Manifest.BacklogCount = 30
		tr := Trace{ID: "critical", Tier: "M", Steps: []Step{{Body: "甲", Question: "甲", Want: "甲"}, {Body: "乙", Question: "乙", Want: "乙", Correction: true, ProbeSec: 91}}}
		d.Reflect = func(in c.ReasonerInput) (c.Proposal, error) {
			if mode == "failure" {
				return c.Proposal{}, fmt.Errorf("离线不可用")
			}
			if mode == "noop" {
				return c.Proposal{Noop: true, ToSeq: 2}, nil
			}
			u := c.CognitionUnit{Projection: c.Projection{ID: "other", Body: "甲", Access: in.Access, Status: c.Active, EvidenceIDs: []c.Evidence{in.Events[0].Evidence}}}
			return c.Proposal{ToSeq: 2, Changes: []c.Change{{Op: "upsert", Value: u}}}, nil
		}
		if err := d.trace(t.Context(), tr, &r); err != nil {
			t.Fatal(err)
		}
		r.summarize()
		v := r.Budgets[0]
		if v.MissedCritical != (mode != "failure") || (v.InfraErrorRate > 0) != (mode == "failure") || (v.M.NoopRate == 1) != (mode == "noop") {
			t.Fatal(mode, v)
		}
	}
}
