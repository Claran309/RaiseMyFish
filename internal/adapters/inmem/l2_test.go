package inmem_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	sc "RaiseMyFish/internal/runtime/shadowcog"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

type stageA interface {
	combined
	c.ExperimentStore
	c.EvalReader
	ScheduleConsolidation(context.Context, c.Schedule) error
}

func TestStageA(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		for name, test := range map[string]func(*testing.T, stageA, c.WatermarkStore, func() stageA){
			"budget": phaseBudget, "trigger": triggers, "dead": dead, "privacy": privateGate, "fair": fair,
			"emptyPrefix": emptyPrefix, "interest": interestScope, "ttl": intentTTL,
		} {
			t.Run(backend+"/"+name, func(t *testing.T) {
				if backend == "postgres" {
					s, db := isolated(t, false)
					test(t, s, s, func() stageA { return pg.NewShadowStore(db) })
				} else {
					b := inmem.New()
					s := b.Shadow()
					test(t, s, inmem.NewWatermarkStore(s, b.EventLog), func() stageA { return b.Shadow() })
				}
			})
		}
	}
}

type countedBudget struct {
	stageA
	reserves, permits int
}

func (s *countedBudget) ReserveBudget(ctx context.Context, q c.BudgetRequest) (c.Reservation, error) {
	s.reserves++
	return s.stageA.ReserveBudget(ctx, q)
}

func (s *countedBudget) MarkInFlight(ctx context.Context, id string) error {
	s.permits++
	return s.stageA.MarkInFlight(ctx, id)
}

func emptyPrefix(t *testing.T, s stageA, w c.WatermarkStore, _ func() stageA) {
	ctx := t.Context()
	a, _ := pair(t, s)
	f := fixture{combined: s, w: w, t: t, ctx: ctx, a: experience(a, "A", 1), b: experience(a, "B", 2)}
	f.add(f.a)
	f.add(f.b)
	f.apply(f.start("seed", "l2"))
	check(t, s.UpsertEpisode(ctx, c.ParentEpisode{Projection: projection(f.a)}))
	intent := proposal("intent", f.b, c.OpenIntent).Value
	intent.ValidFrom = time.Now().UTC()
	intent.ValidUntil = intent.ValidFrom.Add(time.Hour)
	check(t, s.UpsertUnit(ctx, intent))

	for _, trigger := range []c.TriggerKind{c.StateTrigger, c.IntentTrigger} {
		t.Run(string(trigger), func(t *testing.T) {
			ctx := t.Context()
			req := f.request(string(trigger), "l2")
			req.Trigger = trigger
			f.enqueue(req)
			if trigger == c.IntentTrigger {
				// 入队后撤回意图的唯一证据，保留另一条经历支撑的普通情景。
				check(t, s.ApplyTombstone(ctx, c.RedactionTombstone{SourceEventID: f.b.SourceEventID,
					OperatorID: c.OperatorSystem, At: time.Now(), Operation: c.Retract, Reason: c.Correction}))
			}
			store := &countedBudget{stageA: s}
			calls := 0
			runner := sc.NewConsolidationRunner(store, script(func(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
				calls++
				return sc.MockReasoner{}.Propose(ctx, in)
			}))
			snap, err := s.Snapshot(ctx, req, runner.Limits)
			check(t, err)
			in := snap.Input()
			if len(in.Events) != 0 || len(in.History) == 0 || trigger == c.IntentTrigger && (len(in.History) != 1 || in.History[0].Kind != "") {
				t.Fatal("空前缀历史夹具不符合预期")
			}
			before, err := s.ConsolidationStatus(ctx)
			check(t, err)
			check(t, runner.Step(ctx))
			after, err := s.ConsolidationStatus(ctx)
			check(t, err)
			before.Success++
			if calls != 0 || store.reserves != 0 || store.permits != 0 || after != before {
				t.Fatalf("空前缀应直接收敛，预占=%d 许可=%d 推理=%d 消耗=%d", store.reserves, store.permits, calls, after.UsedTokens-before.UsedTokens)
			}
			emptyQueue(t, s)
		})
	}
}

func phaseBudget(t *testing.T, s stageA, _ c.WatermarkStore, reopen func() stageA) {
	ctx := t.Context()
	q := c.Experiment{Phase: "dev", Estimate: c.Amount{Tokens: 10, Cost: 1_000_000}, ExpiresAt: time.Now().Add(time.Minute)}
	for i, purpose := range []string{"probe", "l2_reflect", "g0_reply", "g1_reply", "judge"} {
		q.Purpose = purpose
		q.ID = fmt.Sprintf("call-%d", i)
		q.RunTag = q.ID
		q.AttemptID = q.ID
		check(t, s.ReserveExperiment(ctx, q))
		check(t, s.ReserveExperiment(ctx, q))
		check(t, s.StartExperiment(ctx, q.ID))
		if s.StartExperiment(ctx, q.ID) == nil {
			t.Fatal("重复许可")
		}
		switch i {
		case 0:
			check(t, s.RecoverExpiredReservations(ctx, time.Now().Add(48*time.Hour)))
		case 1:
			check(t, s.SettleExperiment(ctx, q.ID, c.Usage{Failed: true}))
		default:
			check(t, s.SettleExperiment(ctx, q.ID, c.Usage{Prompt: 10, Cost: q.Estimate.Cost}))
		}
		s = reopen()
	}
	q.ID = "retry"
	q.RunTag = "another"
	if !errors.Is(s.ReserveExperiment(ctx, q), c.ErrBudget) {
		t.Fatal("换标签重置预算")
	}
	check(t, s.Reconcile(ctx, "call-0", c.Usage{Prompt: 12, Cost: 1_000_001}))
	l, err := s.ExperimentLedger(ctx, "dev")
	check(t, err)
	if l.Calls != 5 || l.Failed != 1 || l.Unknown != 2 || l.Used.Cost != 5_000_001 || l.Reserved.Cost != 0 {
		t.Fatal(l)
	}
	q.Phase = "holdout"
	check(t, s.ReserveExperiment(ctx, q))
	check(t, s.RecoverExpiredReservations(ctx, time.Now().Add(48*time.Hour)))
	l, err = s.ExperimentLedger(ctx, q.Phase)
	check(t, err)
	if l.Used.Cost+l.Reserved.Cost != 0 {
		t.Fatal(l)
	}
	req := c.BudgetRequest{ReservationID: "one", RunID: "run", AttemptID: "one", Hourly: q.Estimate, Daily: q.Estimate, Estimate: q.Estimate, ExpiresAt: q.ExpiresAt}
	_, err = s.ReserveBudget(ctx, req)
	check(t, err)
	check(t, s.MarkInFlight(ctx, "one"))
	req.ReservationID = "two"
	if _, err = s.ReserveBudget(ctx, req); !errors.Is(err, c.ErrBudget) {
		t.Fatal(err)
	}
	req.AttemptID = "two"
	req.Hourly = c.Amount{Tokens: 20, Cost: 2_000_000}
	req.Daily = req.Hourly
	_, err = s.ReserveBudget(ctx, req)
	check(t, err)
	check(t, s.SettleBudget(ctx, "one", c.Usage{Prompt: 10, Cost: 1_000_000}))
}
func schedule(t *testing.T, s stageA) {
	// Windows 上相邻 time.Now 可能相同，等待跨过上一微秒冷却窗。
	time.Sleep(2 * time.Millisecond)
	check(t, s.ScheduleConsolidation(t.Context(), c.Schedule{L2Enabled: true, Backlog: 1, Cooldown: time.Microsecond, MaxNoops: 2}))
}
func emptyQueue(t *testing.T, s stageA) {
	q, err := s.ConsolidationQueue().Claim(t.Context(), "empty", 1, time.Now().UTC())
	check(t, err)
	if len(q) != 0 {
		t.Fatal("意外排队")
	}
}
func triggers(t *testing.T, s stageA, w c.WatermarkStore, reopen func() stageA) {
	ctx := t.Context()
	a, _ := pair(t, s)
	f := fixture{combined: s, w: w, t: t, ctx: ctx, a: experience(a, "A", 1)}
	f.add(f.a)
	check(t, s.ScheduleConsolidation(ctx, c.Schedule{}))
	emptyQueue(t, s)
	schedule(t, s)
	schedule(t, s)
	r := sc.NewConsolidationRunner(s, script(func(_ context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
		v := proposal("think", f.a, c.OpenIntent)
		v.Value.ValidFrom = time.Now().UTC()
		v.Value.ValidUntil = v.Value.ValidFrom.Add(time.Hour)
		return c.Proposal{ToSeq: in.CoveredToSeq, Changes: []c.Change{v}}, c.Usage{Prompt: 2}, nil
	}))
	check(t, r.Step(ctx))
	emptyQueue(t, s)
	for i := range 4 {

		s = reopen()
		schedule(t, s)
		if i == 3 {
			emptyQueue(t, s)
			break
		}
		next := script(func(_ context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
			if in.Trigger != c.IntentTrigger || len(in.Events) != 0 || len(in.History) == 0 {
				t.Fatal("意图输入错误")
			}
			v := proposal(fmt.Sprintf("intent-%d", i), f.a, c.OpenIntent)
			v.Value.ValidFrom = time.Now().UTC()
			v.Value.ValidUntil = v.Value.ValidFrom.Add(time.Hour)
			return c.Proposal{ToSeq: in.CoveredToSeq, Changes: []c.Change{v}}, c.Usage{Prompt: 2}, nil
		})
		check(t, sc.NewConsolidationRunner(s, next).Step(ctx))
	}
	stats, err := s.ConsolidationStatus(ctx)
	check(t, err)
	if stats.Success != 4 {
		t.Fatal(stats)
	}
	f.add(experience(a, "B", 2))
	schedule(t, s)
	check(t, sc.NewConsolidationRunner(s, sc.MockReasoner{}).Step(ctx))
	schedule(t, s)
	check(t, sc.NewConsolidationRunner(s, sc.MockReasoner{}).Step(ctx))
	stats, err = s.ConsolidationStatus(ctx)
	check(t, err)
	if stats.Success != 6 {
		t.Fatal("真实外部经历未重置", stats)
	}
	sample, err := s.EvalSample(ctx, person.Audience{}, f.a.Access, 2)
	check(t, err)
	if len(sample.Raw) != 2 || len(sample.Derived) < 2 {
		t.Fatal("缺少评测输入")
	}
	if _, err = s.EvalSample(ctx, person.Audience{}, f.a.Access, 1); err == nil {
		t.Fatal("允许回测")
	}
	check(t, s.ApplyTombstone(ctx, c.RedactionTombstone{SourceEventID: f.a.SourceEventID, OperatorID: c.OperatorSystem, At: time.Now(), Operation: c.PrivacyDelete, Reason: c.PrivacyRequest}))
	schedule(t, s)
	check(t, sc.NewConsolidationRunner(s, sc.MockReasoner{}).Step(ctx))
	schedule(t, s)
	emptyQueue(t, s)
	stats, err = s.ConsolidationStatus(ctx)
	check(t, err)
	if stats.Success != 7 {
		t.Fatal("治理信号未入队", stats)
	}
}
func dead(t *testing.T, s stageA, w c.WatermarkStore, _ func() stageA) {
	a, _ := pair(t, s)
	ctx := t.Context()
	f := fixture{combined: s, w: w, t: t, ctx: ctx}
	f.add(experience(a, "A", 1))
	schedule(t, s)
	r := sc.NewConsolidationRunner(s, sc.MockReasoner{})
	r.Limits.Tokens = 1
	if !errors.Is(r.Step(ctx), c.ErrInputBudget) {
		t.Fatal("未拒绝超限")
	}
	schedule(t, s)
	emptyQueue(t, s)
	list, err := s.ConsolidationQueue().ListDead(ctx, 10)
	check(t, err)
	if len(list) != 1 {
		t.Fatal("未死信")
	}
}
func privateGate(t *testing.T, s stageA, w c.WatermarkStore, _ func() stageA) {
	a, _ := pair(t, s)
	e := experience(a, "private", 1)
	e.Scope = event.ScopeUserPrivate
	e.OwnerPersonID = a.PersonID
	f := fixture{combined: s, w: w, t: t, ctx: t.Context()}
	f.add(e)
	schedule(t, s)
	emptyQueue(t, s)
}
func fair(t *testing.T, s stageA, w c.WatermarkStore, _ func() stageA) {
	a, _ := pair(t, s)
	ctx := t.Context()
	f := fixture{combined: s, w: w, t: t, ctx: ctx}
	for i, name := range []string{"old", "middle", "new", "old"} {
		e := experience(a, fmt.Sprintf("e%d", i), int64(i+1))
		e.Scope = event.ScopeRoom
		e.ThreadID = name
		e.Channel = a.Channel
		f.add(e)
	}
	schedule(t, s)
	batch, err := s.ConsolidationQueue().Claim(ctx, "worker", 5, time.Now())
	check(t, err)
	if len(batch) != 2 {
		t.Fatal(len(batch))
	}
	for _, j := range batch {
		var r c.Request
		check(t, json.Unmarshal(j.Payload, &r))
		if r.Level != "l2" || r.ThreadID == "new" {
			t.Fatal("分区饥饿")
		}
	}
}
func TestPGSignalRollback(t *testing.T) {
	s, db := isolated(t, false)
	ctx := t.Context()
	a, _ := pair(t, s)
	f := fixture{combined: s, w: s, t: t, ctx: ctx}
	e := experience(a, "state", 1)
	f.add(e)
	check(t, s.ApplyTombstone(ctx, c.RedactionTombstone{SourceEventID: e.SourceEventID, OperatorID: c.OperatorSystem, At: time.Now(), Operation: c.Retract, Reason: c.Correction}))
	check(t, db.Exec("ALTER TABLE job ADD CONSTRAINT reject_signal CHECK (kind <> 'shadow_cognition_consolidate')").Error)
	if s.ScheduleConsolidation(ctx, c.Schedule{L2Enabled: true}) == nil {
		t.Fatal("故障未触发")
	}
	var count int
	check(t, db.Raw("SELECT count(*) FROM cog_consolidation_trigger_state").Row().Scan(&count))
	if count != 0 {
		t.Fatal("入队失败吞信号")
	}
	check(t, db.Exec("ALTER TABLE job DROP CONSTRAINT reject_signal").Error)
	schedule(t, s)
	schedule(t, s)
	check(t, sc.NewConsolidationRunner(s, sc.MockReasoner{}).Step(ctx))
	schedule(t, s)
	emptyQueue(t, s)
}
