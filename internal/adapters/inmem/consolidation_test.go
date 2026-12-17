package inmem_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/jobs"
	"RaiseMyFish/internal/runtime/shadowcog"
)

func TestRegularIsolation(t *testing.T) {
	q := inmem.New().Jobs
	_, err := q.Enqueue(t.Context(), "shadow_cognition_consolidate", nil, time.Time{})
	check(t, err)
	a, err := q.Claim(t.Context(), "regular", 1, time.Time{})
	check(t, err)
	if len(a) != 0 {
		t.Fatal("常规队列误领巩固任务")
	}
}

type combined interface {
	ShadowContract
	shadowcog.ConsolidationBackend
	Queue() jobs.Store
}
type fixture struct {
	combined
	w    c.WatermarkStore
	t    *testing.T
	ctx  context.Context
	a, b c.ExperienceEvent
}

func (f fixture) add(e c.ExperienceEvent) {
	check(f.t, f.RecordExperience(f.ctx, e))
	check(f.t, f.w.AdvanceFastSeq(f.ctx, e.SourceSeq))
	check(f.t, f.w.AdvanceSafeSeq(f.ctx, e.SourceSeq))
}
func (f fixture) request(run, level string) c.Request {
	return c.Request{RunID: run, Partition: c.Partition{Access: f.a.Access, Level: level}, Trigger: c.ExperienceTrigger}
}
func (f fixture) enqueue(r c.Request) {
	raw, err := json.Marshal(r)
	check(f.t, err)
	_, err = f.ConsolidationQueue().Enqueue(f.ctx, c.ConsolidationKind, raw, time.Time{})
	check(f.t, err)
}
func (f fixture) claim(r c.Request) c.ConsolidationCommit {
	batch, err := f.ConsolidationQueue().Claim(f.ctx, "worker", 1, time.Time{})
	check(f.t, err)
	if len(batch) != 1 {
		f.t.Fatal("未领取")
	}
	j := batch[0]
	snap, err := f.Snapshot(f.ctx, r, c.Limits{Count: 10, Page: 10, Tokens: 8192})
	check(f.t, err)
	return c.ConsolidationCommit{Lease: c.Lease{Request: r, JobID: j.ID, Owner: j.LeaseOwner, Generation: j.Generation}, Snapshot: snap, Proposal: c.Proposal{Noop: true, ToSeq: snap.CoveredToSeq}}
}
func (f fixture) start(run, level string) c.ConsolidationCommit {
	r := f.request(run, level)
	f.enqueue(r)
	return f.claim(r)
}
func (f fixture) apply(x c.ConsolidationCommit, changes ...c.Change) {
	x.Proposal.Noop = len(changes) == 0
	x.Proposal.Changes = changes
	_, err := f.CommitConsolidation(f.ctx, x)
	check(f.t, err)
}
func proposal(id string, e c.ExperienceEvent, k c.UnitKind) c.Change {
	v := projection(e)
	v.ID = id
	return c.Change{Op: "upsert", Value: c.CognitionUnit{Projection: v, Kind: k, ValidFrom: time.Unix(1, 0).UTC()}}
}
func TestConsolidation(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			run := func(name string, test func(*testing.T, fixture)) {
				t.Run(name, func(t *testing.T) {
					f := fixture{t: t, ctx: t.Context()}
					if backend == "postgres" {
						s, _ := isolated(t, false)
						f.combined = s
						f.w = s
					} else {
						b := inmem.New()
						s := b.Shadow()
						f.combined = s
						f.w = inmem.NewWatermarkStore(s, b.EventLog)
					}
					a, b := pair(t, f)
					f.a = experience(a, "A", 1)
					f.b = experience(b, "B", 3)
					f.add(f.a)
					f.add(f.b)
					test(t, f)
				})
			}
			run("F1推理期间新增经历", func(t *testing.T, f fixture) {
				f.enqueue(f.request("prefix-first", "l2"))
				r := shadowcog.NewConsolidationRunner(f, script(func(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
					e := f.b
					e.ID, e.SourceEventID, e.SourceSeq = "C", "src-C", 4
					f.add(e)
					return shadowcog.MockReasoner{}.Propose(ctx, in)
				}))
				check(t, r.Step(f.ctx))
				next := f.start("prefix-next", "l2")
				s := next.Snapshot
				if s.CoveredFromSeq != 3 || s.CoveredToSeq != 4 || len(s.Dependencies.Events) != 1 || s.Dependencies.Events[0].ID != "C" {
					t.Fatal("未按原覆盖边界续读")
				}
				f.apply(next, proposal("next", s.Dependencies.Events[0].ExperienceEvent, ""))
			})
			run("F1区间内补入经历", func(t *testing.T, f fixture) {
				x := f.start("gap", "l2")
				e := f.a
				e.ID, e.SourceEventID, e.SourceSeq = "gap", "src-gap", 2
				check(t, f.RecordExperience(f.ctx, e))
				_, err := f.CommitConsolidation(f.ctx, x)
				requirePrefixConflict(t, err)
			})
			run("T1队列互斥", func(t *testing.T, f fixture) {
				ctx := f.ctx
				q := f.Queue()
				f.enqueue(f.request("queued", "l2"))
				_, err := q.Enqueue(ctx, shadowcog.Kind, nil, time.Time{})
				check(t, err)
				_, err = q.Enqueue(ctx, "ordinary", nil, time.Time{})
				check(t, err)
				a, err := q.Claim(ctx, "worker", 5, time.Time{})
				check(t, err)
				if len(a) != 1 || a[0].Kind != shadowcog.Kind {
					t.Fatal("队列串领")
				}
				b, err := f.ConsolidationQueue().Claim(ctx, "worker", 5, time.Time{})
				check(t, err)
				if len(b) != 1 || b[0].Kind != c.ConsolidationKind {
					t.Fatal("巩固串领")
				}
			})
			run("T2_E4前缀", func(t *testing.T, f fixture) {
				x := f.start("prefix", "l2")
				for _, l := range []c.Limits{{Count: 1, Page: 5, Tokens: 8192}, {Count: 5, Page: 1, Tokens: 8192}, {Count: 5, Page: 5, Tokens: x.Snapshot.Input().Tokens() - 1}} {
					s, err := f.Snapshot(f.ctx, x.Request, l)
					check(t, err)
					if !s.Truncated || s.CoveredToSeq != 1 || len(s.Input().Events) != 1 {
						t.Fatal("截断越界")
					}
					x.Snapshot = s
					_, err = f.CommitConsolidation(f.ctx, x)
					rejected(t, err)
				}
				_, err := f.Snapshot(f.ctx, x.Request, c.Limits{Count: 2, Page: 2, Tokens: 1})
				if !errors.Is(err, c.ErrInputBudget) {
					t.Fatal(err)
				}
				x.Proposal.ToSeq = 1
				f.apply(x)
				y := f.start("rest", "l2")
				if y.Snapshot.CoveredFromSeq != 1 || y.Snapshot.Input().Events[0].ID != "B" {
					t.Fatal("越过未处理经历")
				}
			})
			run("T3双重CAS", func(t *testing.T, f fixture) {
				x := f.start("one", "l2")
				y := f.start("two", "l2")
				z := f.start("three", "l3")
				x.Snapshot.Version++
				_, err := f.CommitConsolidation(f.ctx, x)
				rejected(t, err)
				x.Snapshot.Version--
				f.apply(x)
				_, err = f.CommitConsolidation(f.ctx, y)
				rejected(t, err)
				f.apply(z)
			})
			run("T4原子回滚", func(t *testing.T, f fixture) {
				x := f.start("rollback", "l3")
				good := proposal("good", f.a, "")
				bad := proposal("bad", f.a, c.EpisodicNote)
				bad.Value.Body = ""
				x.Proposal.Noop = false
				x.Proposal.Changes = []c.Change{good, bad}
				_, err := f.CommitConsolidation(f.ctx, x)
				rejected(t, err)
				_, err = f.ProjectionState(f.ctx, c.Target{ID: "good"})
				rejected(t, err)
				bad.Value.Body = "新摘要"
				f.apply(x, good, bad)
			})
			run("T5失租与载荷", func(t *testing.T, f fixture) {
				x := f.start("lease", "l2")
				for _, mutate := range []func(*c.ConsolidationCommit){func(y *c.ConsolidationCommit) { y.Generation++ }, func(y *c.ConsolidationCommit) { y.Owner = "other" }, func(y *c.ConsolidationCommit) { y.RunID = "other"; y.Snapshot.RunID = "other" }} {
					y := x
					mutate(&y)
					_, err := f.CommitConsolidation(f.ctx, y)
					rejected(t, err)
				}
				check(t, f.ConsolidationQueue().Renew(f.ctx, x.JobID, x.Generation, time.Now().Add(-time.Hour)))
				_, err := f.CommitConsolidation(f.ctx, x)
				rejected(t, err)
				y := f.claim(x.Request)
				if y.Snapshot.CoveredFromSeq != 0 {
					t.Fatal("失租推进")
				}
				f.apply(y)
			})
			run("T6未声明输入撤回", func(t *testing.T, f fixture) {
				x := f.start("retract", "l2")
				check(t, f.ApplyTombstone(f.ctx, stone(f.b, c.Retract)))
				x.Proposal.Noop = false
				x.Proposal.Changes = []c.Change{proposal("C", f.a, "")}
				_, err := f.CommitConsolidation(f.ctx, x)
				requirePrefixConflict(t, err)
			})
			run("T7_E1隐式与传递", privacyChain)
			run("E1拆分与私域授权", splitPrivacy)
			run("并发提交", parallelCommit)
			run("真实预算阻断", func(t *testing.T, f fixture) {
				req := f.request("blocked", "l2")
				f.enqueue(req)
				runner := shadowcog.NewConsolidationRunner(f, shadowcog.MockReasoner{})
				runner.Daily.Cost = 0
				rejected(t, runner.Step(f.ctx))
				snap, err := f.Snapshot(f.ctx, req, runner.Limits)
				check(t, err)
				stats, err := f.ConsolidationStatus(f.ctx)
				check(t, err)
				if snap.CoveredFromSeq != 0 || stats.Failures != 1 || stats.Pending != 0 {
					t.Fatal(stats)
				}
			})
			run("T8历史版本冲突", func(t *testing.T, f fixture) {
				v := projection(f.a)
				check(t, f.UpsertEpisode(f.ctx, c.ParentEpisode{Projection: v}))
				x := f.start("history", "l3")
				v.Version++
				v.Body = "更新"
				check(t, f.UpsertEpisode(f.ctx, c.ParentEpisode{Projection: v}))
				_, err := f.CommitConsolidation(f.ctx, x)
				requirePrefixConflict(t, err)
			})
			run("T9证据分级", func(t *testing.T, f fixture) {
				x := f.start("fact", "l3")
				x.Proposal.Noop = false
				for _, k := range []c.UnitKind{c.ExplicitFact, c.StableCognition, c.SelfNarrative, c.TentativeInterest} {
					x.Proposal.Changes = []c.Change{proposal("fact", f.a, k)}
					_, err := f.CommitConsolidation(f.ctx, x)
					rejected(t, err)
				}
				f.apply(x, proposal("candidate", f.a, c.EpisodicNote))
			})
			run("T10取代与过期", lifecycle)
			run("T11_E2预算", budgetRace)
			run("T12_E3失败重试", retryRun)
			run("T13_E3成功收敛", convergeRun)
			run("T14解绑", func(t *testing.T, f fixture) {
				x := f.start("before", "l2")
				f.apply(x, proposal("C", f.a, ""))
				y := f.start("after", "l3")
				v, err := f.ResolveOrCreate(f.ctx, f.b.Original)
				check(t, err)
				_, err = f.Unbind(f.ctx, change(v))
				check(t, err)
				_, err = f.CommitConsolidation(f.ctx, y)
				requirePrefixConflict(t, err)
				p, err := f.ProjectionState(f.ctx, c.Target{ID: "C"})
				check(t, err)
				if p.Status != c.NeedsRebuild {
					t.Fatal("未传播解绑")
				}
			})
			run("T15无锁推理", func(t *testing.T, f fixture) {
				f.enqueue(f.request("unlocked", "l2"))
				r := shadowcog.NewConsolidationRunner(f, script(func(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
					check(t, f.ApplyTombstone(ctx, stone(f.b, c.PrivacyDelete)))
					return shadowcog.MockReasoner{}.Propose(ctx, in)
				}))
				rejected(t, r.Step(f.ctx))
				stats, err := f.ConsolidationStatus(f.ctx)
				check(t, err)
				if stats.Success != 0 || stats.Failures != 1 {
					t.Fatal(stats)
				}
			})
		})
	}
}

type script func(context.Context, c.ReasonerInput) (c.Proposal, c.Usage, error)

func (s script) Propose(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
	return s(ctx, in)
}
func privacyChain(t *testing.T, f fixture) {
	x := f.start("derive", "l2")
	f.apply(x, proposal("C", f.a, ""))
	// 先独立推进 L3，再以新经历和历史情景派生 D。
	f.apply(f.start("skip", "l3"))
	e := experience(p.ChannelIdentity{Account: f.a.Original, PersonID: f.a.PersonID, Version: f.a.BindingVersion}, "E", 5)
	f.add(e)
	y := f.start("transitive", "l3")
	f.apply(y, proposal("D", e, c.EpisodicNote))
	u, err := f.Unit(f.ctx, "D", p.Audience{})
	check(t, err)
	if u.IndependentSourceCount != 1 || len(u.EvidenceIDs) != 1 {
		t.Fatal("隐私依赖参与支撑")
	}
	check(t, f.ApplyTombstone(f.ctx, stone(f.b, c.PrivacyDelete)))
	for _, k := range []c.Target{{ID: "C"}, {ID: "D", IsUnit: true}} {
		v, err := f.ProjectionState(f.ctx, k)
		check(t, err)
		if v.Status != c.NeedsRebuild || len(v.EvidenceIDs) != 1 {
			t.Fatal(v.Status)
		}
		check(t, f.Rebuild(f.ctx, k, v.Version))
	}
	u, err = f.Unit(f.ctx, "D", p.Audience{})
	check(t, err)
	if u.Body != e.Body {
		t.Fatal("隐私依赖混入重建")
	}
}
func lifecycle(t *testing.T, f fixture) {
	v := proposal("old", f.a, c.EpisodicNote).Value
	check(t, f.UpsertUnit(f.ctx, v))
	x := f.start("replace", "l3")
	ch := proposal("new", f.a, c.EpisodicNote)
	ch.Op = "supersede"
	ch.Value.SupersedesID = "old"
	x.Proposal.Noop = false
	x.Proposal.Changes = []c.Change{ch}
	_, err := f.CommitConsolidation(f.ctx, x)
	rejected(t, err)
	ch.Value.SupersedesVersion = 1
	f.apply(x, ch)
	e := f.a
	e.ID = "next"
	e.SourceEventID = "next"
	e.SourceSeq = 4
	f.add(e)
	ch.Op = "expire"
	ch.Value.Version = 1
	f.apply(f.start("expire", "l3"), ch)
	_, err = f.Unit(f.ctx, "new", p.Audience{})
	rejected(t, err)
}

func splitPrivacy(t *testing.T, f fixture) {
	ctx := f.ctx
	v, err := f.ResolveOrCreate(ctx, f.b.Original)
	check(t, err)
	v, err = f.Bind(ctx, change(v), f.a.PersonID, true)
	check(t, err)
	x := f.start("merged", "l2")
	f.apply(x, proposal("derived", f.a, ""))
	e := experience(v, "private", 4)
	e.Access = p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: v.PersonID}
	f.add(e)
	f.a = e
	y := f.start("private", "l3")
	_, err = f.SplitMerged(ctx, change(v))
	check(t, err)
	_, err = f.CommitConsolidation(ctx, y)
	rejected(t, err)
	got, err := f.ProjectionState(ctx, c.Target{ID: "derived"})
	check(t, err)
	if got.Status != c.NeedsRebuild {
		t.Fatal("拆分未传播")
	}
	v, err = f.ResolveOrCreate(ctx, v.Account)
	check(t, err)
	req := f.request("untrusted", "l3")
	req.OwnerPersonID = v.PersonID
	_, err = f.Snapshot(ctx, req, y.Snapshot.Limits)
	rejected(t, err)
}
func parallelCommit(t *testing.T, f fixture) {
	a, b := f.start("race-a", "l2"), f.start("race-b", "l2")
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, x := range []c.ConsolidationCommit{a, b} {
		wg.Go(func() { _, err := f.CommitConsolidation(f.ctx, x); results <- err })
	}
	wg.Wait()
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatal("并发 CAS 应只成功一次")
	}
	stats, err := f.ConsolidationStatus(f.ctx)
	check(t, err)
	if stats.Success != 1 {
		t.Fatal(stats)
	}
}

func requirePrefixConflict(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, c.ErrConflict) {
		t.Fatalf("原输入变更应返回 ErrConflict，实际 %v", err)
	}
}
