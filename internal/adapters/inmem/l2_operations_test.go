package inmem_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/person"
	sc "RaiseMyFish/internal/runtime/shadowcog"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

type captureL2 struct {
	stageA
	last  c.ConsolidationCommit
	stale bool
}

func (s *captureL2) CommitConsolidation(ctx context.Context, x c.ConsolidationCommit) (c.ConsolidationResult, error) {
	if s.stale {
		last := &x.Proposal.Changes[len(x.Proposal.Changes)-1].Value
		if last.SupersedesID != "" {
			last.SupersedesVersion++
		} else {
			last.Version++
		}
	}
	s.last = x
	return s.stageA.CommitConsolidation(ctx, x)
}
func TestL2Operations(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			var store stageA
			var w c.WatermarkStore
			var inspect func(string, string) (string, string, []c.AppliedOp, int, bool)
			if backend == "memory" {
				b := inmem.New()
				s := b.Shadow()
				store, w, inspect = s, inmem.NewWatermarkStore(s, b.EventLog), s.InspectL2
			} else {
				s, db := isolated(t, false)
				store, w = s, s
				inspect = func(run, id string) (string, string, []c.AppliedOp, int, bool) {
					const query = `SELECT status,error_code,applied_ops::text,
(SELECT count(*) FROM cog_unit)+(SELECT count(*) FROM cog_episode)+(SELECT count(*) FROM cog_evidence_link)+(SELECT count(*) FROM cog_privacy_dependency),
EXISTS(SELECT 1 FROM cog_unit WHERE id=? AND governed AND body='' AND embedding IS NULL)
FROM cog_consolidation_run WHERE run_id=?`
					var status, code string
					var raw []byte
					var count int
					var erased bool
					check(t, db.Raw(query, id, run).Row().Scan(&status, &code, &raw, &count, &erased))
					var ops []c.AppliedOp
					check(t, json.Unmarshal(raw, &ops))
					return status, code, ops, count, erased
				}
			}
			s := &captureL2{stageA: store}
			a, _ := pair(t, s)
			f := fixture{combined: s, w: w, t: t, ctx: ctx, a: experience(a, "A", 1)}
			add := func(id string, n int64) { f.add(experience(a, id, n)) }
			assertEmpty := func(ctx context.Context) {
				t.Helper()
				batch, err := s.ConsolidationQueue().Claim(ctx, "empty", 1, time.Now().UTC())
				check(t, err)
				if len(batch) != 0 {
					t.Fatal("完成后仍有待领取任务")
				}
			}
			run := func(name, changes string, conflict bool) c.ConsolidationCommit {
				t.Helper()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, err := fmt.Fprintf(w, `{"model":"deepseek-flash","choices":[{"finish_reason":"stop","message":{"content":%q}}],"usage":{"prompt_tokens":10,"completion_tokens":3}}`, `{"changes":[`+changes+`]}`)
					if err != nil {
						t.Error(err)
					}
				}))
				defer srv.Close()
				client, err := llm.NewReflection(llm.ReflectionOptions{OpenAIOptions: llm.OpenAIOptions{BaseURL: srv.URL}, InputMicros: 1, OutputMicros: 1})
				check(t, err)
				r := sc.NewConsolidationRunner(s, client)
				r.MaxAttempts = 1
				f.enqueue(f.request(name, "l2"))
				err = r.Step(ctx)
				if conflict {
					if !errors.Is(err, c.ErrConflict) || strings.Contains(err.Error(), "合成正文") {
						t.Fatal("冲突错误不符合契约", err)
					}
				} else {
					check(t, err)
				}
				x := s.last
				if x.RunID != name {
					t.Fatal("未进入事务")
				}
				status, code, ops, count, _ := inspect(name, "")
				if ops == nil {
					t.Fatal("操作必须为空数组或有效摘要")
				}
				switch {
				case conflict:
					if status != "conflict" || code != "conflict" || len(ops) != 0 {
						t.Fatal(status, code, ops)
					}
				case changes == "":
					if status != "noop" || len(ops) != 0 || count != 0 {
						t.Fatal(status, count)
					}
				default:
					want, err := x.Validate(x.Snapshot)
					check(t, err)
					if status != "committed" || !slices.Equal(want, ops) {
						t.Fatal(status, ops)
					}
				}
				assertEmpty(ctx)
				return x
			}
			f.add(f.a)
			run("noop", "", false)
			add("B", 2)
			add("C", 3)
			seed := run("seed", `{"op":"episodic_note","body":"合成正文","evidence_ids":["C"]},{"op":"tentative_interest","body":"兴趣","evidence_ids":["C"]}`, false)
			if seed.Snapshot.CoveredFromSeq != 1 {
				t.Fatal("空操作未推进游标")
			}
			if _, err := s.CommitConsolidation(ctx, seed); err == nil {
				t.Fatal("重复提交")
			}
			f.enqueue(seed.Request)
			check(t, sc.NewConsolidationRunner(s, script(func(context.Context, c.ReasonerInput) (c.Proposal, c.Usage, error) {
				t.Fatal("未收敛")
				return c.Proposal{}, c.Usage{}, nil
			})).Step(ctx))
			assertEmpty(ctx)
			old := seed.Proposal.Changes[0].Value.ID
			other := seed.Proposal.Changes[1].Value.ID
			add("D", 4)
			const first = `{"op":"episode","body":"合成正文","evidence_ids":["C"]},`
			replace := fmt.Sprintf(`{"op":"supersede","target_id":%q,"expected_version":1,"body":"更正","evidence_ids":["D"]}`, old)
			expire := fmt.Sprintf(`{"op":"expire","target_id":%q,"expected_version":1}`, other)
			rollback := func(name, op string) {
				t.Helper()
				x := run(name, strings.Replace(first, `"C"`, `"D"`, 1)+op, true)
				if _, err := s.ProjectionState(ctx, c.Target{ID: x.Proposal.Changes[0].Value.ID}); err == nil {
					t.Fatal("前置操作残留")
				}
				snap, err := s.Snapshot(ctx, x.Request, x.Snapshot.Limits)
				check(t, err)
				if snap.CoveredFromSeq != x.Snapshot.CoveredFromSeq {
					t.Fatal("失败推进了游标")
				}
			}
			s.stale = true
			rollback("badVersion", replace)
			rollback("badExpire", expire)
			s.stale = false
			next := run("replace", first+replace+","+expire, false)
			for id, want := range map[string]c.Status{old: c.Superseded, other: c.Expired} {
				v, err := s.ProjectionState(ctx, c.Target{ID: id, IsUnit: true})
				check(t, err)
				if v.Status != want || v.Version != 2 {
					t.Fatal(v.Status)
				}
			}
			add("E", 5)
			child := run("child", `{"op":"episodic_note","body":"派生","evidence_ids":["D"]}`, false)
			// B 只在首批隐式出现，子项仅见取代后的历史。
			check(t, s.ApplyTombstone(ctx, c.RedactionTombstone{SourceEventID: "src-B", OperatorID: c.OperatorSystem, At: time.Now(), Operation: c.PrivacyDelete, Reason: c.PrivacyRequest}))
			for _, ch := range []c.Change{next.Proposal.Changes[1], child.Proposal.Changes[0]} {
				_, _, _, _, erased := inspect("child", ch.Value.ID)
				if !erased {
					t.Fatal("传递依赖未治理")
				}
			}
			key := c.Target{ID: child.Proposal.Changes[0].Value.ID, IsUnit: true}
			v, err := s.ProjectionState(ctx, key)
			check(t, err)
			check(t, s.Rebuild(ctx, key, v.Version))
			unit, err := s.Unit(ctx, key.ID, person.Audience{})
			check(t, err)
			add("F", 6)
			rollback("protected", fmt.Sprintf(`{"op":"expire","target_id":%q,"expected_version":%d}`, key.ID, unit.Version))
			rollback("protectedReplace", fmt.Sprintf(`{"op":"supersede","target_id":%q,"expected_version":%d,"body":"合成正文","evidence_ids":["F"]}`, key.ID, unit.Version))
		})
	}
}
