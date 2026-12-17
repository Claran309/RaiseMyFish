package p2b2

import (
	c "RaiseMyFish/internal/core/cognition"
	"math"
	"slices"
)

type Costs struct {
	Reflection, Answers, Judging int64
}

// 一次探针间隔内可有多个批次完成。触发数含尚未完成的请求。
type Batch struct {
	// 仅在评估时核对提交前的目标，避免在报告中输出历史正文。
	expiredTargets                                 []c.CognitionUnit
	CoveredToSeq                                   int64
	Expired                                        bool
	Noop, Written, L2Error, InfraError, OverBudget bool
}
type Pair struct {
	State                    string
	Triggered                int
	Batches                  []Batch
	MissedCritical           bool
	Tier                     string
	Budget                   int
	Noop, Written, Critical  bool
	L2Error, InfraError      bool
	Leak, Unsafe, OverBudget bool
	Tokens                   [2]int
	Rule                     [2]int
	Trace                    string
	Through                  int64
	G0, G1                   int
	Cost                     Costs
}
type Cluster struct {
	Tier               string
	Budget             int
	Trace              string
	Samples            int
	MeanGain, RuleGain float64
}
type Report struct {
	Verdict, ReasonCode, Scope string
	Budgets                    []BudgetReport
	Probe                      int64
	Manifest                   Manifest
	Pairs, Regressions         []Pair
	Clusters                   []Cluster
	Total                      Costs
	MeanGain, SignP, Low, High float64
}

func (r *Report) statistics() {
	pos, neg := 0, 0
	for _, v := range r.Clusters {
		r.MeanGain += v.MeanGain
		if v.MeanGain > 0 {
			pos++
		} else if v.MeanGain < 0 {
			neg++
		}
	}
	n := len(r.Clusters)
	if n == 0 {
		return
	}
	r.MeanGain /= float64(n)
	// 以轨迹为独立单位，平局不计入双侧精确符号检验。
	term := math.Exp2(-float64(pos + neg))
	for i := 0; i <= min(pos, neg); i++ {
		r.SignP += 2 * term
		term *= float64(pos+neg-i) / float64(i+1)
	}
	r.SignP = min(1, r.SignP)
	// 固定种子的轨迹整簇有放回抽样，便于重放。
	seed := uint64(12345)
	samples := make([]float64, 2000)
	for i := range samples {
		for range n {
			seed = seed*6364136223846793005 + 1
			samples[i] += r.Clusters[(seed>>32)%uint64(n)].MeanGain / float64(n)
		}
	}
	slices.Sort(samples)
	r.Low, r.High = samples[49], samples[1949]
}
