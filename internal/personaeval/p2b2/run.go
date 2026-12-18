package p2b2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	expires []c.CognitionUnit
	reflect func(c.ReasonerInput) (c.Proposal, error)
}

func (s *stub) Propose(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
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
		// 离线复述桩最多产生协议允许的八项，不伪造整批写入。
		for _, e := range in.Events[max(0, len(in.Events)-8):] {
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
	for _, change := range p.Changes {
		if change.Op == "expire" {
			s.expires = append(s.expires, change.Value)
		}
	}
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
	return d.traceWithProbe(ctx, tr, r, nil)
}

// 离线诊断复用原回放时钟和删除路径，在同一安全水位上只读探测。
func (d DryRun) traceWithProbe(ctx context.Context, tr Trace, r *Report, probe func(c.EvalReader, int64)) error {
	clock := replayClock{pending: map[int64]time.Time{}, protocol: r.Manifest.Protocol, driver: d, at: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	b := inmem.NewReplayBackend(func() time.Time { return clock.at })
	s := b.Shadow()
	clock.store = s
	a, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: "fixture"})
	if err != nil {
		return err
	}
	access := person.Access{Scope: event.ScopePublic}
	clusters := make([]Cluster, len(r.Manifest.ContextTokens))
	for i, budget := range r.Manifest.ContextTokens {
		clusters[i] = Cluster{Trace: tr.ID, Tier: tr.Tier, Budget: budget}
	}
	day := 0
	for i, step := range tr.Steps {
		seq := int64(i + 1)
		base := Pair{Trace: tr.ID, Tier: tr.Tier, Through: seq, Critical: step.Intent || step.Correction, State: "untriggered"}
		at := time.Date(2025, 1, 1+step.Day, 0, i, 0, 0, time.UTC)
		if clock.protocol.BacklogCount > 0 {
			at = clock.at.AddDate(0, 0, step.Day-day).Add(time.Duration(step.GapSec) * time.Second)
			day = step.Day
		}
		if err := clock.advance(ctx, at, &base); err != nil {
			return err
		}
		if step.Restart {
			s = b.Shadow()
			clock.store = s
			if err := s.RecoverExpiredReservations(ctx, at); err != nil {
				return err
			}
		}
		w := inmem.NewWatermarkStore(s, b.EventLog)
		if step.Delete > 0 {
			delete(clock.pending, int64(step.Delete))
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
		clock.pending[seq] = at
		if err := clock.advance(ctx, at.Add(time.Duration(step.ProbeSec)*time.Second), &base); err != nil {
			return err
		}
		if probe != nil {
			probe(s, seq)
		}
		if base.Critical {
			sample, err := s.EvalSample(ctx, person.Audience{}, access, seq)
			if err != nil {
				return err
			}
			base.MissedCritical = true
			// 只接受实际覆盖本条的批次。失败独立裁决，成功过期操作没有新活跃项。
			for _, batch := range base.Batches {
				if batch.CoveredToSeq == seq && (batch.InfraError || batch.L2Error || batch.OverBudget || batch.corrected(step, e.BindingVersion)) {
					base.MissedCritical = false
				}
			}
			for _, unit := range sample.Derived {
				for _, ref := range unit.EvidenceIDs {
					if ref.ID == e.ID && ref.BindingVersion == e.BindingVersion {
						base.MissedCritical = false
					}
				}
			}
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

// 在触发时固定输入。完成时才同步执行离线推理及仓储提交，仓储照常复核删除等依赖。
// 这是确定性的单工作者模拟，不模拟网络耗时，也不在轨迹结束后排空。
type flight struct {
	*inmem.ShadowStore
	snap       c.PartitionSnapshot
	completeAt time.Time
	overBudget bool
	through    int64
}

func (f *flight) Snapshot(_ context.Context, _ c.Request, _ c.Limits) (c.PartitionSnapshot, error) {
	return f.snap, nil
}

type replayClock struct {
	protocol      Protocol
	driver        DryRun
	store         *inmem.ShadowStore
	at            time.Time
	pending       map[int64]time.Time
	failedThrough int64
	active        *flight
	serial        int
}

func (k *replayClock) advance(ctx context.Context, to time.Time, p *Pair) error {
	for {
		if k.active != nil {
			if k.active.completeAt.After(to) {
				p.State = "in_flight"
				break
			}
			k.at = k.active.completeAt
			if err := k.driver.finish(ctx, k.active, p); err != nil {
				return err
			}
			if p.State == "committed" {
				for seq := range k.pending {
					if seq <= k.active.snap.CoveredToSeq {
						delete(k.pending, seq)
					}
				}
			} else {
				// 失败不推进游标，同一信号不在本次时钟推进中无限重试。
				k.failedThrough = k.active.through
			}
			k.active = nil
		}
		var last time.Time
		var through int64
		for seq, at := range k.pending {
			if seq > through {
				through, last = seq, at
			}
		}
		if through <= k.failedThrough {
			break
		}
		start := k.at
		delay := time.Second
		if k.protocol.BacklogCount == 0 {
			delay = 0 // 旧版逐步同步
		} else if len(k.pending) < k.protocol.BacklogCount {
			quiet := last.Add(time.Duration(k.protocol.SilenceSec) * time.Second)
			if quiet.After(to) {
				break
			}
			if quiet.After(start) {
				start = quiet
			}
		}
		k.at = start
		k.serial++
		req := c.Request{Partition: c.Partition{Access: person.Access{Scope: event.ScopePublic}, Level: "l2"}, RunID: fmt.Sprintf("probe-%d", k.serial), Trigger: c.ExperienceTrigger}
		snap, err := k.store.Snapshot(ctx, req, sc.NewConsolidationRunner(k.store, nil).Limits)
		if err != nil && !errors.Is(err, c.ErrInputBudget) {
			return err
		}
		if err != nil {
			// 输入超限在取快照时已知，无须等待模拟推理延迟。
			delay = 0
		}
		k.active = &flight{ShadowStore: k.store, snap: snap, completeAt: start.Add(delay), overBudget: err != nil, through: through}
		p.Triggered++
	}
	k.at = to
	return ctx.Err()
}
func (d DryRun) finish(ctx context.Context, f *flight, p *Pair) error {
	s := f.ShadowStore
	base := Pair{}
	p.State = "failed"
	if f.overBudget {
		p.OverBudget = true
		p.Batches = append(p.Batches, Batch{OverBudget: true})
		return nil
	}
	payload, err := json.Marshal(f.snap.Request)
	if err != nil {
		return err
	}
	if _, err := s.ConsolidationQueue().Enqueue(ctx, c.ConsolidationKind, payload, time.Time{}); err != nil {
		return err
	}
	reasoner := &stub{at: f.completeAt, meter: d.Meter, pair: &base, reflect: d.Reflect}
	runner := sc.NewConsolidationRunner(f, reasoner)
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
		base.Noop = base.Noop || base.Cost.Reflection == 0
		p.State = "committed"
	}

	p.Cost.Reflection += base.Cost.Reflection
	p.Noop = p.Noop || base.Noop
	p.Written = p.Written || base.Written
	p.InfraError = p.InfraError || base.InfraError
	p.L2Error = p.L2Error || base.L2Error
	p.OverBudget = p.OverBudget || base.OverBudget
	batch := Batch{CoveredToSeq: f.snap.CoveredToSeq, Noop: base.Noop, Written: base.Written, L2Error: base.L2Error, InfraError: base.InfraError, OverBudget: base.OverBudget}
	// 提交成功后只从冻结快照取目标正文和证据，不能信任提案里回填的内容。
	if base.Written {
		for _, unit := range f.snap.Dependencies.History {
			if slices.ContainsFunc(reasoner.expires, func(target c.CognitionUnit) bool {
				return target.ID == unit.ID && target.Kind == unit.Kind && target.Version == unit.Version
			}) {
				batch.expiredTargets = append(batch.expiredTargets, unit)
			}
		}
	}
	batch.Expired = len(batch.expiredTargets) > 0
	p.Batches = append(p.Batches, batch)
	return nil
}

func (b Batch) corrected(step Step, version uint64) bool {
	if !step.Correction || step.CorrectionTarget <= 0 {
		return false
	}
	target := c.Evidence{ID: fmt.Sprintf("raw-%d", step.CorrectionTarget), BindingVersion: version}
	for _, unit := range b.expiredTargets {
		if slices.Contains(unit.EvidenceIDs, target) {
			return true
		}
	}
	return false
}
