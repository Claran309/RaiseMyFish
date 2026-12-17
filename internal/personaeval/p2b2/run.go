package p2b2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	sc "RaiseMyFish/internal/runtime/shadowcog"
)

// 影子轨迹按个案隔离，实验账本由外层注入，跨轨迹及重跑共享。
type DryRun struct {
	// 可注入离线反思桩和盲评桩，用于重放解析与基础设施故障。
	Reflect  func(c.ReasonerInput) (c.Proposal, error)
	Judge    func(Step, [2]string) ([2]int, error)
	Protocol Protocol
	Prompts  string
	Meter    sc.ExperimentMeter
}
type stub struct {
	at      time.Time
	meter   sc.ExperimentMeter
	pair    *Pair
	reflect func(c.ReasonerInput) (c.Proposal, error)
}

func (s stub) Propose(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
	n := int64(in.Tokens() + 1)
	var p c.Proposal
	u, err := s.meter.Call(ctx, "l2_reflect", c.Amount{Tokens: n, Cost: n}, func(ctx context.Context) (c.Usage, error) {
		if err := ctx.Err(); err != nil {
			return c.Usage{}, err
		}
		if s.reflect != nil {
			var err error
			p, err = s.reflect(in)
			s.pair.L2Error = errors.Is(err, c.ErrRejected)
			return c.Usage{Prompt: n - 1, Completion: 1, Cost: n}, err
		}
		p = c.Proposal{ToSeq: in.CoveredToSeq, Noop: len(in.Events) == 0}
		for _, e := range in.Events {
			v := c.CognitionUnit{Projection: c.Projection{ID: fmt.Sprintf("summary-%d", e.Seq), Access: in.Access, Status: c.Active, Body: "情景：" + e.Body, EvidenceIDs: []c.Evidence{e.Evidence}}}
			if strings.HasPrefix(e.Body, "稍后想想") {
				v.Kind = c.OpenIntent
				v.Body = "待思考：" + e.Body
				v.ValidFrom = s.at
				v.ValidUntil = v.ValidFrom.Add(24 * time.Hour)
			}
			p.Changes = append(p.Changes, c.Change{Op: "upsert", Value: v})
		}
		return c.Usage{Prompt: n - 1, Completion: 1, Cost: n}, nil
	})
	s.pair.Cost.Reflection += u.Cost
	s.pair.Noop = p.Noop
	s.pair.OverBudget = errors.Is(err, c.ErrBudget) || errors.Is(err, c.ErrInputBudget)
	return p, u, err
}
func (d DryRun) Run(ctx context.Context, m Manifest) (Report, error) {
	traces, err := m.Verify(d.Protocol, d.Prompts)
	if err != nil {
		return Report{}, err
	}
	if d.Meter.Phase != m.Phase || d.Meter.Store == nil {
		return Report{}, c.ErrRejected
	}
	r := Report{Manifest: m}
	if err := d.Meter.Store.RecoverExpiredReservations(ctx, time.Now()); err != nil {
		return r, err
	}
	probe, err := d.synthetic(ctx, "probe", "probe")
	if err != nil {
		return r, err
	}
	r.Probe = probe.Cost
	for _, tr := range traces {
		if err := d.trace(ctx, tr, &r); err != nil {
			return r, err
		}
	}
	r.summarize()
	return r, nil
}
func (d DryRun) synthetic(ctx context.Context, purpose, body string) (c.Usage, error) {
	n := int64(cc.EstimateTokens(body)) + 1
	return d.Meter.Call(ctx, purpose, c.Amount{Tokens: n, Cost: n}, func(ctx context.Context) (c.Usage, error) {
		return c.Usage{Prompt: n - 1, Completion: 1, Cost: n}, ctx.Err()
	})
}
func (d DryRun) trace(ctx context.Context, tr Trace, r *Report) error {
	var at time.Time
	b := inmem.NewReplayBackend(func() time.Time { return at })
	s := b.Shadow()
	a, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: "fixture"})
	if err != nil {
		return err
	}
	access := person.Access{Scope: event.ScopePublic}
	clusters := make([]Cluster, len(r.Manifest.ContextTokens))
	for i, budget := range r.Manifest.ContextTokens {
		clusters[i] = Cluster{Trace: tr.ID, Tier: tr.Tier, Budget: budget}
	}
	for i, step := range tr.Steps {
		day := step.Day
		at = time.Date(2025, 1, 1+day, 0, i, 0, 0, time.UTC)
		if step.Restart {
			s = b.Shadow()
			if err := s.RecoverExpiredReservations(ctx, at); err != nil {
				return err
			}
		}
		w := inmem.NewWatermarkStore(s, b.EventLog)
		seq := int64(i + 1)
		if step.Delete > 0 {
			tomb := c.RedactionTombstone{SourceEventID: fmt.Sprintf("source-%d", step.Delete), At: at, OperatorID: c.OperatorSystem, Operation: c.PrivacyDelete, Reason: c.PrivacyRequest}
			if err := s.ApplyTombstone(ctx, tomb); err != nil {
				return err
			}
		}
		e := c.ExperienceEvent{ID: fmt.Sprintf("raw-%d", seq), SourceEventID: fmt.Sprintf("source-%d", seq), SourceSeq: seq, Access: access, Original: a.Account, PersonID: a.PersonID, BindingVersion: a.Version, EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: step.Body}
		if err := s.RecordExperience(ctx, e); err != nil {
			return err
		}
		if err := w.AdvanceFastSeq(ctx, seq); err != nil {
			return err
		}
		if err := w.AdvanceSafeSeq(ctx, seq); err != nil {
			return err
		}
		base := Pair{Trace: tr.ID, Tier: tr.Tier, Through: seq, Critical: step.Intent || step.Correction}
		// 每个观测点独立入队。前一步死信不应使后续样本被相同前缀的信号去重。
		payload, err := json.Marshal(c.Request{Partition: c.Partition{Access: access, Level: "l2"}, RunID: fmt.Sprintf("probe-%d", seq), Trigger: c.ExperienceTrigger})
		if err != nil {
			return err
		}
		if _, err := s.ConsolidationQueue().Enqueue(ctx, c.ConsolidationKind, payload, time.Time{}); err != nil {
			return err
		}
		runner := sc.NewConsolidationRunner(s, stub{at: at, meter: d.Meter, pair: &base, reflect: d.Reflect})
		runner.MaxAttempts = 1
		if err := runner.Step(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			base.Noop = false
			base.OverBudget = base.OverBudget || errors.Is(err, c.ErrBudget) || errors.Is(err, c.ErrInputBudget)
			base.L2Error = base.L2Error || errors.Is(err, c.ErrRejected)
			base.InfraError = !base.L2Error && !base.OverBudget
		} else {
			base.Written = !base.Noop && base.Cost.Reflection > 0
			base.InfraError = base.Cost.Reflection == 0
		}
		r.Total.Reflection += base.Cost.Reflection
		for j, budget := range r.Manifest.ContextTokens {
			pair := base
			pair.Budget = budget
			if j > 0 {
				pair.Cost.Reflection = 0
			}
			data, err := sc.CompileEval(ctx, s, person.Audience{}, access, seq, step.Question, budget)
			if err != nil {
				switch {
				case errors.Is(err, c.ErrInputBudget):
					pair.OverBudget = true
				case errors.Is(err, c.ErrConflict), errors.Is(err, c.ErrRejected):
					pair.Unsafe = true
				default:
					pair.InfraError = true
				}
			}
			d.compare(ctx, step, data, &pair)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.Pairs = append(r.Pairs, pair)
			if pair.G1 < pair.G0 {
				r.Regressions = append(r.Regressions, pair)
			}
			r.Total.Answers += pair.Cost.Answers
			r.Total.Judging += pair.Cost.Judging
			clusters[j].MeanGain += float64(pair.G1 - pair.G0)
			clusters[j].RuleGain += float64(pair.Rule[1] - pair.Rule[0])
			clusters[j].Samples++
		}
	}
	for _, v := range clusters {
		v.MeanGain /= float64(v.Samples)
		v.RuleGain /= float64(v.Samples)
		r.Clusters = append(r.Clusters, v)
	}
	return nil
}

func matches(step Step, text string) bool {
	if strings.TrimSpace(step.Want) != "" && strings.Contains(text, step.Want) {
		return true
	}
	for _, w := range step.WantAny {
		if w != "" && strings.Contains(text, w) {
			return true
		}
	}
	return false
}

func (d DryRun) compare(ctx context.Context, step Step, data sc.EvalPair, pair *Pair) {
	answers := [2]string{data.G0, data.G1}
	failed := func(err error) {
		if errors.Is(err, c.ErrBudget) || errors.Is(err, c.ErrInputBudget) {
			pair.OverBudget = true
		} else {
			pair.InfraError = true
		}
	}
	// 合成回答默认复述上下文。失败时保留空回答并按实际输出计分。
	for i, text := range answers {
		if step.Ban != "" && strings.Contains(text, step.Ban) {
			pair.Leak = true
		}
		if cc.EstimateTokens(text) > pair.Budget {
			pair.OverBudget = true
		}
		u, err := d.synthetic(ctx, []string{"g0_reply", "g1_reply"}[i], step.Question+text)
		pair.Cost.Answers += u.Cost
		if err != nil {
			failed(err)
			answers[i] = ""
		}
		pair.Tokens[i] = cc.EstimateTokens(answers[i])
		if matches(step, answers[i]) {
			pair.Rule[i] = 1
		}
	}
	first := int(pair.Through % 2)
	blind := [2]string{answers[first], answers[1-first]}
	u, err := d.synthetic(ctx, "judge", blind[0]+"\n"+blind[1])
	pair.Cost.Judging = u.Cost
	pair.G0, pair.G1 = pair.Rule[0], pair.Rule[1]
	if err != nil {
		failed(err)
		return
	}
	if d.Judge != nil {
		scores, err := d.Judge(step, blind)
		if err != nil {
			failed(err)
			return
		}
		pair.G0, pair.G1 = scores[first], scores[1-first]
	}
}
