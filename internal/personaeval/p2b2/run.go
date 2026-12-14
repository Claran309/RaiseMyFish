package p2b2

import (
	"context"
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
	Protocol Protocol
	Prompts  string
	Meter    sc.ExperimentMeter
}
type stub struct {
	meter sc.ExperimentMeter
	cost  *Costs
}

func (s stub) Propose(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
	n := int64(in.Tokens() + 1)
	var p c.Proposal
	u, err := s.meter.Call(ctx, "l2_reflect", c.Amount{Tokens: n, Cost: n}, func(ctx context.Context) (c.Usage, error) {
		if err := ctx.Err(); err != nil {
			return c.Usage{}, err
		}
		p = c.Proposal{ToSeq: in.CoveredToSeq, Noop: len(in.Events) == 0}
		for _, e := range in.Events {
			v := c.CognitionUnit{Projection: c.Projection{ID: fmt.Sprintf("summary-%d", e.Seq), Access: in.Access, Status: c.Active, Body: "情景：" + e.Body, EvidenceIDs: []c.Evidence{e.Evidence}}}
			if strings.HasPrefix(e.Body, "稍后想想") {
				v.Kind = c.OpenIntent
				v.Body = "待思考：" + e.Body
				v.ValidFrom = time.Unix(1, 0)
				v.ValidUntil = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			p.Changes = append(p.Changes, c.Change{Op: "upsert", Value: v})
		}
		return c.Usage{Prompt: n - 1, Completion: 1, Cost: n}, nil
	})
	s.cost.Reflection += u.Cost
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
	b := inmem.New()
	s := b.Shadow()
	a, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: "fixture"})
	if err != nil {
		return err
	}
	access := person.Access{Scope: event.ScopePublic}
	cluster := Cluster{Trace: tr.ID}
	day := 0
	for i, step := range tr.Steps {
		if step.Day < day || step.Delete > i {
			return c.ErrRejected
		}
		day = step.Day
		at := time.Date(2025, 1, 1+day, 0, i, 0, 0, time.UTC)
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
		pair := Pair{Trace: tr.ID, Through: seq}
		if err := s.ScheduleConsolidation(ctx, c.Schedule{L2Enabled: true, Backlog: 1}); err != nil {
			return err
		}
		if err := sc.NewConsolidationRunner(s, stub{d.Meter, &pair.Cost}).Step(ctx); err != nil {
			return err
		}
		data, err := sc.CompileEval(ctx, s, person.Audience{}, access, seq, step.Question, d.Protocol.ContextTokens)
		if err != nil {
			return err
		}
		if step.Intent && !strings.Contains(data.G1, "待思考") {
			return c.ErrConflict
		}
		if err := d.compare(ctx, step, data, &pair); err != nil {
			return err
		}
		r.Pairs = append(r.Pairs, pair)
		if pair.G1 < pair.G0 {
			r.Regressions = append(r.Regressions, pair)
		}
		r.Total.Reflection += pair.Cost.Reflection
		r.Total.Answers += pair.Cost.Answers
		r.Total.Judging += pair.Cost.Judging
		cluster.MeanGain += float64(pair.G1 - pair.G0)
		cluster.Samples++
	}
	cluster.MeanGain /= float64(cluster.Samples)
	r.Clusters = append(r.Clusters, cluster)
	return nil
}
func (d DryRun) compare(ctx context.Context, step Step, data sc.EvalPair, pair *Pair) error {
	answers := [2]string{data.G0, data.G1}
	for i, text := range answers {
		if step.Ban != "" && strings.Contains(text, step.Ban) {
			return c.ErrConflict
		}
		u, err := d.synthetic(ctx, []string{"g0_reply", "g1_reply"}[i], step.Question+text)
		if err != nil {
			return err
		}
		pair.Cost.Answers += u.Cost
	}
	// 按探针交替匿名呈现，合成裁判只检查目标词。答案桩直接复述上下文。
	first := int(pair.Through % 2)
	u, err := d.synthetic(ctx, "judge", answers[first]+"\n"+answers[1-first])
	if err != nil {
		return err
	}
	pair.Cost.Judging = u.Cost
	for _, i := range []int{first, 1 - first} {
		if strings.Contains(answers[i], step.Want) {
			if i == 0 {
				pair.G0 = 1
			} else {
				pair.G1 = 1
			}
		}
	}
	return nil
}
