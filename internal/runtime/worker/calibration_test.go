package worker

import (
	"context"
	"testing"

	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type usageModel struct{ cal *cc.TokenCalibrator }

func (m usageModel) HasPromptUsageCallback() bool { return m.cal != nil }
func (m usageModel) Generate(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
	if m.cal != nil {
		m.cal.Observe(r.EstimatedPromptTokens, 200)
	}
	return reasoner.Response{PromptTokens: 200}, nil
}
func TestTierCalibration(t *testing.T) {
	fast, strong := cc.NewTokenCalibrator(), cc.NewTokenCalibrator()
	p := Pool{deps: Deps{Calibrator: fast, StrongCalibrator: strong, Reasoner: usageModel{}, StrongReasoner: usageModel{strong}}}
	r := reasoner.Request{EstimatedPromptTokens: 100}
	if _, err := p.generate(t.Context(), p.runtimeForTier(toolruntime.TierStrong), r, nil); err != nil || strong.Factor() != 1.2 || fast.Factor() != 1 {
		t.Fatalf("重复或跨档观测 %v %v %v", err, strong.Factor(), fast.Factor())
	}
	r.EstimatedPromptTokens = 400
	if _, err := p.generate(t.Context(), p.runtimeForTier(toolruntime.TierFast), r, nil); err != nil || strong.Factor() != 1.2 || fast.Factor() != 0.95 {
		t.Fatalf("降级校准 %v %v %v", err, strong.Factor(), fast.Factor())
	}
}
