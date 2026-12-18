package p2b2

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	sc "RaiseMyFish/internal/runtime/shadowcog"
)

type countsByStep struct{ lexical, reachable, zeroMiss, budgetMiss, total int }

// 只在本步可见原文中定位唯一目标。重复或缺失即拒绝评分，避免用同词干扰替代证据。
func locateTarget(t *testing.T, sample c.EvalSample, step Step) (c.Evidence, int) {
	t.Helper()
	var ref c.Evidence
	var pos int
	for _, e := range sample.Raw {
		for i, line := range strings.Split(e.Body, "\n") {
			if matches(step, line) {
				if ref.ID != "" {
					t.Fatal("目标不唯一", step.Question)
				}
				ref = c.Evidence{ID: e.ID, BindingVersion: e.BindingVersion}
				pos = i
			}
		}
	}
	if ref.ID == "" {
		t.Fatal("缺失目标", step.Question)
	}
	return ref, pos
}

func checkLifecycle(t *testing.T, id string, seq int64, sample c.EvalSample) {
	t.Helper()
	if id != "erase" && id != "history" {
		return
	}
	linked := false
	for _, v := range sample.Derived {
		for _, ref := range v.EvidenceIDs {
			if ref.ID == "raw-1" {
				linked = true
				if id == "history" && v.Kind != c.OpenIntent {
					t.Fatal("预期意图")
				}
			}
		}
	}
	if linked != (seq == 1) {
		t.Fatal(id, seq, "派生生命周期错误")
	}
	if id == "erase" && seq > 1 {
		for _, e := range sample.Raw {
			if e.ID == "raw-1" {
				t.Fatal("墓碑原文仍在")
			}
		}
	}
}

func TestGranularity(t *testing.T) {
	data, err := os.ReadFile("dev_v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var traces []Trace
	if err = json.Unmarshal(data, &traces); err != nil {
		t.Fatal(err)
	}
	t.Log("Answer Quality 未实测，回答质量与盲评净收益须另行授权真实模型实验。以下按步汇总，不参与历史裁决。")
	var short, long []Trace
	for _, tr := range traces {
		if tr.Tier == "S" {
			short = append(short, tr)
		} else {
			long = append(long, tr)
		}
	}
	t.Run("dev_v2_ML", func(t *testing.T) { compareGranularity(t, long, 114, false) })
	t.Run("dev_v2_S", func(t *testing.T) { compareGranularity(t, short, 10, false) })
	t.Run("balanced", func(t *testing.T) { compareGranularity(t, balancedFixture(), 12, true) })
}

func compareGranularity(t *testing.T, traces []Trace, total int, balanced bool) {
	budgets := []int{192, 320, 512}
	modes := []sc.EvalGranularity{sc.EvalWhole, sc.EvalSegment}
	var metrics [3][2][2]countsByStep
	var positions [3]int
	a := person.Access{Scope: event.ScopePublic}
	u := person.Audience{}
	ctx := t.Context()
	for _, tr := range traces {
		d, r := offlineRun()
		r.Manifest.Protocol = Protocol{BacklogCount: 30, SilenceSec: 90}
		err := d.traceWithProbe(ctx, tr, &r, func(reader c.EvalReader, seq int64) {
			step := tr.Steps[seq-1]
			sample, err := reader.EvalSample(ctx, u, a, seq)
			if err != nil {
				t.Fatal(err)
			}
			checkLifecycle(t, tr.ID, seq, sample)
			ref, pos := locateTarget(t, sample, step)
			positions[pos]++
			for i, b := range budgets {
				baseline, baseErr := sc.CompileEval(ctx, reader, u, a, seq, step.Question, b)
				for j, mode := range modes {
					var audit []sc.EvalCandidate
					pair, err := sc.CompileEvalWithGranularity(ctx, reader, u, a, seq, step.Question, b, mode, &audit)
					if err != nil && !errors.Is(err, c.ErrInputBudget) {
						t.Fatal(err)
					}
					if j == 0 && (pair != baseline || !errors.Is(err, baseErr)) {
						t.Fatal("默认整条漂移")
					}
					var target sc.EvalCandidate
					for _, v := range audit {
						if v.Evidence == ref && (j == 0 || v.Paragraph == pos) {
							target = v
						}
					}
					if target.Evidence != ref {
						t.Fatal("目标未参与排序")
					}
					for k, body := range []string{pair.G0, pair.G1} {
						if cc.EstimateTokens(body) > b {
							t.Fatal("预算溢出")
						}
						if tr.ID == "erase" && seq > 1 {
							for _, secret := range []string{"琥珀扣", "紫杉叶", "月白"} {
								if strings.Contains(body, secret) {
									t.Fatal("删除泄漏")
								}
							}
						}
						m := &metrics[i][j][k]
						m.total++
						// Lexical Coverage 只看字符串。Evidence Reachability 查实际入选记录。
						if matches(step, body) {
							m.lexical++
						}
						reached := [2]bool{target.G0, target.G1}[k]
						// 零分也会尝试装入，按未入选候选的词法得分分桶，不推断零分是唯一原因。
						switch {
						case reached:
							m.reachable++
						case target.Matched:
							m.budgetMiss++
						default:
							m.zeroMiss++
						}
						if tr.ID == "history" && seq == 3 && !reached {
							t.Fatal("过期意图历史不可达")
						}
						pressure := tr.ID == "teams" && seq == 2 || tr.ID == "art" && seq >= 2
						if pressure && b == 192 && reached != (mode == sc.EvalSegment) {
							t.Fatal("分段压力对照失败", tr.ID, mode, k)
						}
					}
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if balanced && positions != [3]int{4, 4, 4} {
		t.Fatal(positions)
	}
	for i, b := range budgets {
		for j, mode := range modes {
			for k, m := range metrics[i][j] {
				if m.total != total || m.reachable+m.zeroMiss+m.budgetMiss != total {
					t.Fatal(m)
				}
				t.Logf("B=%d %s G%d Lexical Coverage=%d/%d Evidence Reachability=%d/%d 未入选(零命中=%d 有命中超预算=%d)", b, mode, k, m.lexical, total, m.reachable, total, m.zeroMiss, m.budgetMiss)
			}
		}
	}
}

func TestSegmentAudience(t *testing.T) {
	ctx := t.Context()
	b := inmem.New()
	s := b.Shadow()
	w := inmem.NewWatermarkStore(s, b.EventLog)
	id, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	a := person.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "blue"}
	e := c.ExperienceEvent{ID: "a", SourceSeq: 1, SourceEventID: "a", Access: a, Original: id.Account, PersonID: id.PersonID, BindingVersion: id.Version, Body: "蓝组\n彩排在北厅", Status: c.Active, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim, EventAuthenticity: c.RecordedInbound}
	if err = s.RecordExperience(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err = w.AdvanceFastSeq(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err = w.AdvanceSafeSeq(ctx, 1); err != nil {
		t.Fatal(err)
	}
	u := person.Audience{Account: id.Account, ThreadID: "blue"}
	var audit []sc.EvalCandidate
	p, err := sc.CompileEvalWithGranularity(ctx, s, u, a, 1, "彩排", 192, sc.EvalSegment, &audit)
	if err != nil || len(audit) != 2 || p.G1 != "彩排在北厅\n蓝组" {
		t.Fatal(p, err)
	}
	u.ThreadID = "red"
	p, err = sc.CompileEvalWithGranularity(ctx, s, u, a, 1, "彩排", 192, sc.EvalSegment, &audit)
	if !errors.Is(err, c.ErrRejected) || p != (sc.EvalPair{}) || len(audit) != 0 {
		t.Fatal("跨房间泄漏", err)
	}
}
