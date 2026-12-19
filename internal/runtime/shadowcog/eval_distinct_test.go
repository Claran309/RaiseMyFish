package shadowcog

import (
	"slices"
	"strings"
	"testing"

	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestProbeP1(t *testing.T) {
	a := person.Access{Scope: event.ScopePublic}
	e := c.ExperienceEvent{
		ID:                "a",
		SourceEventID:     "a",
		SourceSeq:         1,
		Body:              "接待台可以换新票。\n稍后想想防露罩的替换流程，先不拆机。",
		Access:            a,
		Status:            c.Active,
		SourceType:        c.UserClaim,
		ClaimVeracity:     c.UnverifiedClaim,
		EventAuthenticity: c.RecordedInbound,
	}
	unit := func(id, txt string) c.CognitionUnit {
		return c.CognitionUnit{Projection: c.Projection{
			ID:          id,
			Body:        txt,
			Access:      a,
			Status:      c.Active,
			EvidenceIDs: []c.Evidence{{ID: "a"}},
		}}
	}
	const ticket, cover = "换票事项", "防露罩换件暂缓"
	compile := func(s c.EvalSample, budget int, audit *[]EvalCandidate) (EvalPair, error) {
		return CompileEvalWithGranularity(t.Context(), evalSource{s}, person.Audience{}, a, 1, "准备换什么", budget, EvalSegment, audit)
	}
	sample := func(first, second string) c.EvalSample {
		return c.EvalSample{Raw: []c.ExperienceEvent{e}, Derived: []c.CognitionUnit{unit("a1", first), unit("a2", second)}}
	}
	t.Run("两段强锚允许常用字交叉", func(t *testing.T) {
		const first, second = "今天在南门口换车卡", "夜班组在明天更换滤芯"
		for _, pair := range [][2]string{{first, second}, {second, first}} {
			s := sample(pair[0], pair[1])
			s.Raw[0].Body = "今天请在南门口换车卡。\n夜班组要在明天更换滤芯。"
			got, err := compile(s, 320, nil)
			if err != nil || !strings.HasPrefix(got.G1, pair[0]+"\n") || !strings.HasSuffix(got.G1, "\n"+pair[1]) {
				t.Fatal(got, err)
			}
		}
	})
	t.Run("强锚仅定位场所而对象移位", func(t *testing.T) {
		const second = "值班室确认这张票不换"
		for _, first := range []string{"服务台今天换票", "服务台今天换新票"} {
			for _, pair := range [][2]string{{first, second}, {second, first}} {
				t.Run(pair[0], func(t *testing.T) {
					s := sample(pair[0], pair[1])
					s.Raw[0].Body = strings.Replace(first, "今天", "今天可以", 1) + "。\n值班室确认，这张票不换。"
					got, err := compile(s, 320, nil)
					s.Derived = s.Derived[:1]
					want, baseErr := compile(s, 320, nil)
					if err != nil || baseErr != nil || got != want || !strings.HasPrefix(want.G1, pair[0]+"\n") {
						t.Fatal(got, want, err, baseErr)
					}
				})
			}
		}
	})
	for _, tc := range []struct{ name, raw, first, second string }{
		{"同义", e.Body, cover, "暂不更换防露罩"},
		{"否定限定", e.Body, ticket, "今天不换票"},
		{"两段同一对象", "服务台今天换票。\n值班室明天不换票。", "服务台今天换票", "值班室明天不换票"},
		{"只有查询字", e.Body, cover, "换灯事宜"},
		{"短对象跨段", e.Body + "\n备份票据", ticket, cover},
		{"强锚跨段", e.Body + "\n防露罩在库", ticket, cover},
		{"同段", strings.ReplaceAll(e.Body, "\n", ""), ticket, cover},
		{"没有连续强锚", "换新票。\n换新灯。", ticket, "换灯安排"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sample(tc.first, tc.second)
			s.Raw[0].Body = tc.raw
			got, err := compile(s, 320, nil)
			s.Derived = s.Derived[:1]
			want, baseErr := compile(s, 320, nil)
			if err != nil || baseErr != nil || got != want {
				t.Fatal(got, want, err, baseErr)
			}
		})
	}
	t.Run("硬预算与原入选", func(t *testing.T) {
		s := sample(ticket, cover)
		extra := e
		extra.ID, extra.SourceEventID, extra.Body = "b", "b", "其他原文"
		s.Raw = append(s.Raw, extra)
		base := s
		base.Derived = base.Derived[:1]
		var audit []EvalCandidate
		old, err := compile(base, 320, &audit)
		if err != nil || len(audit) != 3 || !strings.Contains(old.G1, extra.Body) {
			t.Fatal(old, audit, err)
		}
		full := old.G1 + "\n" + cover
		cost := cc.EstimateTokens(full)
		for budget, want := range map[int]string{cost: full, cost - 1: old.G1} {
			var records []EvalCandidate
			got, err := compile(s, budget, &records)
			if err != nil || got.G0 != old.G0 || got.G1 != want || !slices.Equal(records, audit) {
				t.Fatal(budget, got, records, err)
			}
		}
	})
	for name, invalidate := range map[string]func(c.EvalSample){
		"版本":   func(s c.EvalSample) { s.Derived[1].EvidenceIDs[0].BindingVersion++ },
		"越权":   func(s c.EvalSample) { s.Derived[1].Scope = event.ScopeSystem },
		"原文删除": func(s c.EvalSample) { s.Raw[0].Status = c.Redacted },
		"摘要撤回": func(s c.EvalSample) { s.Derived[1].Status = c.Retracted },
		"未来原文": func(s c.EvalSample) { s.Raw[0].SourceSeq++ },
	} {
		t.Run(name, func(t *testing.T) {
			s := sample(ticket, cover)
			invalidate(s)
			var audit []EvalCandidate
			if got, err := compile(s, 320, &audit); err != c.ErrConflict || got != (EvalPair{}) || len(audit) != 0 {
				t.Fatal(got, err, audit)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		derived []c.CognitionUnit
		want    [2]int
	}{
		{"不同摘要", []c.CognitionUnit{unit("a1", ticket), unit("a2", cover)}, [2]int{1, 1}},
		{"交换ID", []c.CognitionUnit{unit("a2", ticket), unit("a1", cover)}, [2]int{1, 1}},
		{"完全重复", []c.CognitionUnit{unit("a1", ticket), unit("a1", ticket)}, [2]int{1, 0}},
		{"不同ID同摘要", []c.CognitionUnit{unit("a1", ticket), unit("a2", ticket)}, [2]int{1, 0}},
		{"单条换票", []c.CognitionUnit{unit("a1", ticket)}, [2]int{1, 0}},
		{"单条换罩", []c.CognitionUnit{unit("a2", cover)}, [2]int{0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sample := c.EvalSample{
				Raw:     []c.ExperienceEvent{e},
				Derived: tc.derived,
			}
			pair, err := compile(sample, 320, nil)
			t.Logf("G1=%q", pair.G1)
			if err != nil {
				t.Fatal(err)
			}
			for i, txt := range []string{ticket, cover} {
				if got := strings.Count(pair.G1, txt); got != tc.want[i] {
					t.Errorf("摘要 %q 出现 %d 次，期望 %d 次", txt, got, tc.want[i])
				}
			}
			for _, raw := range strings.Split(e.Body, "\n") {
				if !strings.Contains(pair.G0, raw) || !strings.Contains(pair.G1, raw) {
					t.Errorf("缺失原文 %q", raw)
				}
			}
		})
	}
}
