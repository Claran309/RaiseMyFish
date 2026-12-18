package shadowcog

import (
	"context"
	"errors"
	"strings"
	"testing"

	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func segmentPair(ctx context.Context, body, summary, query string, budget int, mode EvalGranularity) (EvalPair, error) {
	a := person.Access{Scope: event.ScopePublic}
	raw := c.ExperienceEvent{ID: "a", SourceEventID: "a", SourceSeq: 1, Body: body, Access: a, Status: c.Active, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim, EventAuthenticity: c.RecordedInbound}
	sample := c.EvalSample{Raw: []c.ExperienceEvent{raw}}
	if summary != "" {
		sample.Derived = []c.CognitionUnit{{Projection: c.Projection{ID: "d", Access: a, Status: c.Active, Body: summary, EvidenceIDs: []c.Evidence{{ID: "a"}}}}}
	}
	return CompileEvalWithGranularity(ctx, evalSource{sample}, person.Audience{}, a, 1, query, budget, mode, nil)
}

func TestSegmentPressure(t *testing.T) {
	target := "青帆队更正集合点为风灯塔"
	noise := strings.Repeat("展厅盘点", 150)
	for i, body := range []string{target + "\n" + noise + "\n" + noise, noise + "\n" + target + "\n" + noise, noise + "\n" + noise + "\n" + target} {
		for _, b := range []int{192, 320, 512} {
			if _, err := segmentPair(t.Context(), body, "", "青帆队更正集合点", b, EvalWhole); !errors.Is(err, c.ErrInputBudget) {
				t.Fatal(err)
			}
			p, err := segmentPair(t.Context(), body, "", "青帆队更正集合点", b, EvalSegment)
			if err != nil || !strings.HasPrefix(p.G0, target) || p.G1 != p.G0 || cc.EstimateTokens(p.G0) > b {
				t.Errorf("position=%d B=%d err=%v", i+1, b, err)
			}
		}
	}
}

func TestSegmentConservative(t *testing.T) {
	for _, tc := range []struct{ summary, want string }{
		{"说明：票价 10", "说明：票价 10\n旧址北站"},
		{"票价 100", "票价 100\n票价  10\n旧址北站"},
		{"票价 10甲", "票价 10甲\n票价  10\n旧址北站"},
		{strings.Repeat("票价 10。", 100), "票价  10\n旧址北站"},
	} {
		p, err := segmentPair(t.Context(), " 旧址北站\r\n \t\n票价  10 ", tc.summary, "票价", cc.EstimateTokens("说明：票价 100甲\n票价  10\n旧址北站"), EvalSegment)
		if err != nil || p.G1 != tc.want || p.G0 != "票价  10\n旧址北站" {
			t.Error(p, err)
		}
	}
}

// 同证据的干扰段含参考词，不能据此认定目标段也可达。
func TestSegmentAudit(t *testing.T) {
	a := person.Access{Scope: event.ScopePublic}
	const distractor = "蓝组路过北堤"
	e := c.ExperienceEvent{ID: "a", SourceSeq: 1, SourceEventID: "a", Access: a, Body: "红队在北堤\n" + distractor, Status: c.Active, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim, EventAuthenticity: c.RecordedInbound}
	var audit []EvalCandidate
	p, err := CompileEvalWithGranularity(t.Context(), evalSource{c.EvalSample{Raw: []c.ExperienceEvent{e}}}, person.Audience{}, a, 1, "蓝组", cc.EstimateTokens(distractor), EvalSegment, &audit)
	if err != nil || p.G0 != distractor || len(audit) != 2 || audit[0].Matched || audit[0].G0 || audit[0].G1 || !audit[1].G0 || !audit[1].G1 {
		t.Fatal(p, audit, err)
	}
}
