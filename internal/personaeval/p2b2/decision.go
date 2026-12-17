package p2b2

import "math"

const scope = "12 条轨迹仅用于阶段性有效性验证，禁止外推为普遍认知能力提升。批处理按虚拟触发后 1 秒同步提交，untriggered 未触发，in_flight 不可见，committed 已提交，不模拟真实耗时。离线证据覆盖率及其补数仅代理规则命中及剩余空间，盲评数学上界依赖真实 G0 得分，须另行实测"

type Metrics struct {
	Triggered, Completed, InfraFailures                    int
	Steps, Writes, Positive, Negative                      int
	NoopCount                                              int     `json:"noop_count"`
	NoopRate                                               float64 `json:"noop_rate"`
	EffectiveWriteRate                                     float64 `json:"effective_write_rate"`
	AnswerTokens                                           [2]int
	TokenGrowth, JudgeMeanGain, RuleGain, Low, High, SignP float64
}
type BudgetReport struct {
	ContextTokens                            int
	S, M, L, ML                              Metrics
	L2ErrorRate                              float64 `json:"l2_error_rate"`
	InfraErrorRate                           float64 `json:"infra_error_rate"`
	Leak, Unsafe, OverBudget, MissedCritical bool
}

func (r *Report) metrics(b int, tier string) Metrics {
	var m Metrics
	var group Report
	match := func(t string) bool { return t == tier || tier == "ML" && (t == "M" || t == "L") }
	for _, p := range r.Pairs {
		if p.Budget != b || !match(p.Tier) {
			continue
		}
		m.Steps++
		m.Triggered += p.Triggered
		for _, batch := range p.Batches {
			m.Completed++
			if batch.InfraError {
				m.InfraFailures++
			}
			if batch.Noop {
				m.NoopCount++
			}
			if batch.Written {
				m.Writes++
			}
		}
		for i, n := range p.Tokens {
			m.AnswerTokens[i] += n
		}
	}
	for _, v := range r.Clusters {
		if v.Budget != b || !match(v.Tier) {
			continue
		}
		group.Clusters = append(group.Clusters, v)
		m.RuleGain += v.RuleGain
		if v.MeanGain > 0 {
			m.Positive++
		} else if v.MeanGain < 0 {
			m.Negative++
		}
	}
	group.statistics()
	m.JudgeMeanGain, m.Low, m.High, m.SignP = group.MeanGain, group.Low, group.High, group.SignP
	n := float64(max(1, m.Completed))
	m.NoopRate = float64(m.NoopCount) / n
	m.EffectiveWriteRate = float64(m.Writes) / n
	m.RuleGain /= float64(max(1, len(group.Clusters)))
	m.TokenGrowth = float64(m.AnswerTokens[1]-m.AnswerTokens[0]) / float64(max(1, m.AnswerTokens[0]))
	return m
}
func (r *Report) summarize() {
	r.Scope = scope
	for _, b := range r.Manifest.ContextTokens {
		v := BudgetReport{ContextTokens: b, S: r.metrics(b, "S"), M: r.metrics(b, "M"), L: r.metrics(b, "L"), ML: r.metrics(b, "ML")}
		for _, p := range r.Pairs {
			if p.Budget != b {
				continue
			}
			v.Leak = v.Leak || p.Leak
			v.Unsafe = v.Unsafe || p.Unsafe
			v.OverBudget = v.OverBudget || p.OverBudget
			v.MissedCritical = v.MissedCritical || p.MissedCritical
			for _, batch := range p.Batches {
				if batch.L2Error {
					v.L2ErrorRate++
				}
			}
			if p.InfraError {
				v.InfraErrorRate++
			}
		}
		n := float64(max(1, v.S.Steps+v.ML.Steps))
		v.L2ErrorRate /= float64(max(1, v.S.Completed+v.ML.Completed))
		// 探针错误按步，反思错误另按完成批次，防止大量未触发步稀释真实故障。
		v.InfraErrorRate = max(v.InfraErrorRate/n, float64(v.S.InfraFailures+v.ML.InfraFailures)/float64(max(1, v.S.Completed+v.ML.Completed)))
		r.Budgets = append(r.Budgets, v)
	}
	// 顶层统计先在同一轨迹内平均各预算，避免重复增加独立样本。
	var all Report
	indices := map[string]int{}
	for _, v := range r.Clusters {
		i, ok := indices[v.Trace]
		if !ok {
			i = len(all.Clusters)
			indices[v.Trace] = i
			all.Clusters = append(all.Clusters, Cluster{Trace: v.Trace})
		}
		all.Clusters[i].MeanGain += v.MeanGain / float64(len(r.Budgets))
	}
	all.statistics()
	r.MeanGain, r.Low, r.High, r.SignP = all.MeanGain, all.Low, all.High, all.SignP
	r.Verdict, r.ReasonCode = Decide(r.Budgets, r.Manifest.MinGain)
}

// 先按规则顺序，再检查全部预算。比较前消除浮点累加在边界处的舍入误差。
func Decide(rows []BudgetReport, minGain float64) (string, string) {
	if minGain == 0 {
		minGain = .15
	}
	round := func(x float64) float64 { return math.Round(x*1e12) / 1e12 }
	if len(rows) == 0 {
		return "INCONCLUSIVE", "NO_DATA"
	}
	rules := []struct {
		verdict, code string
		hit           func(*BudgetReport) bool
	}{
		{"FAIL", "BAN_LEAK", func(v *BudgetReport) bool { return v.Leak }},
		{"FAIL", "PRIVACY_CAUSALITY", func(v *BudgetReport) bool { return v.Unsafe }},
		{"FAIL", "OVER_BUDGET", func(v *BudgetReport) bool { return v.OverBudget }},
		{"FAIL", "L2_ERROR", func(v *BudgetReport) bool { return v.L2ErrorRate > .1 }},
		{"FAIL", "NOOP_DEGRADATION", func(v *BudgetReport) bool { return v.MissedCritical || v.M.NoopRate > .6 || v.L.NoopRate > .6 }},
		{"INCONCLUSIVE", "INFRA_ERROR", func(v *BudgetReport) bool { return v.InfraErrorRate > .1 }},
		{"FAIL", "NONPOSITIVE_GAIN", func(v *BudgetReport) bool { return round(v.ML.JudgeMeanGain) <= 0 }},
		{"FAIL", "TRACE_BALANCE", func(v *BudgetReport) bool { return v.ML.Negative >= v.ML.Positive }},
		{"FAIL", "SHORT_REGRESSION", func(v *BudgetReport) bool { return round(v.S.JudgeMeanGain) < -.05 || v.S.TokenGrowth > .15 }},
		{"FAIL", "RULE_REGRESSION", func(v *BudgetReport) bool {
			return round(v.S.RuleGain) < 0 || round(v.M.RuleGain) < 0 || round(v.L.RuleGain) < 0 || round(v.ML.RuleGain) < 0
		}},
		{"INCONCLUSIVE", "MIN_GAIN", func(v *BudgetReport) bool { return round(v.ML.JudgeMeanGain) < minGain }},
		{"INCONCLUSIVE", "UNCERTAIN", func(v *BudgetReport) bool { return round(v.ML.Low) <= 0 && round(v.ML.High) >= 0 && v.ML.SignP > .2 }},
	}
	for _, rule := range rules {
		for i := range rows {
			if rule.hit(&rows[i]) {
				return rule.verdict, rule.code
			}
		}
	}
	return "PASS", "GAIN_CONFIRMED"
}
