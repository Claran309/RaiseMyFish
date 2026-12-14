package shadowcog

import (
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"context"
	"strings"
	"testing"
)

type evalSource struct{ sample c.EvalSample }

func (s evalSource) EvalSample(context.Context, person.Audience, person.Access, int64) (c.EvalSample, error) {
	return s.sample, nil
}

func TestEvalCausality(t *testing.T) {
	a := person.Access{Scope: event.ScopePublic}
	raw := func(id, body string, seq int64) c.ExperienceEvent {
		return c.ExperienceEvent{ID: id, SourceSeq: seq, SourceEventID: id, Body: body, Access: a, Status: c.Active, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim, EventAuthenticity: c.RecordedInbound}
	}
	view := func(body string, ids ...string) c.CognitionUnit {
		v := c.CognitionUnit{Projection: c.Projection{ID: body, Body: body, Access: a, Status: c.Active}}
		for _, id := range ids {
			v.EvidenceIDs = append(v.EvidenceIDs, c.Evidence{ID: id})
		}
		return v
	}
	s := evalSource{c.EvalSample{Raw: []c.ExperienceEvent{raw("a", "旧的颜色", 1), raw("b", "纸张", 2), raw("c", "墨水", 3)}, Derived: []c.CognitionUnit{view("颜色情景", "a", "b"), view("重叠摘要", "b", "c")}}}
	compilePair := func() (EvalPair, error) { return CompileEval(t.Context(), s, person.Audience{}, a, 3, "颜色", 16) }
	p, err := compilePair()
	if err != nil || !strings.Contains(p.G0, "旧的颜色") || p.G1 != "颜色情景\n墨水" || max(cc.EstimateTokens(p.G0), cc.EstimateTokens(p.G1)) > 16 {
		t.Fatal(p, err)
	}
	for _, body := range []string{"未来更正", "未来偏好"} {
		s.sample.Raw = append(s.sample.Raw, raw("future", body, 4))
		if _, err = compilePair(); err == nil {
			t.Fatal("未来经历进入早期探针")
		}
		s.sample.Raw = s.sample.Raw[:3]
	}
	s.sample.Derived = append(s.sample.Derived, view("未来认知", "a", "future"))
	if _, err = compilePair(); err == nil {
		t.Fatal("跨界派生认知")
	}
}
