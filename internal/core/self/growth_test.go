package self

import (
	"testing"
	"time"
)

func TestGrowthCoreRejectedAndPreferenceNeedsEvidence(t *testing.T) {
	now := time.Now().UTC()
	core := EvaluateGrowth(now, nil, GrowthProposal{Kind: "core", Candidate: "换人格"}, DefaultGrowthGate())
	if core.Status != "rejected" {
		t.Fatal("核心人格不得自动成长")
	}
	thin := EvaluateGrowth(now, nil, GrowthProposal{Kind: "preference", Candidate: "喜欢猫", Evidence: []string{"e1"}}, DefaultGrowthGate())
	if thin.Status != "rejected" {
		t.Fatal("单条证据不得成长")
	}
	ok := EvaluateGrowth(now, nil, GrowthProposal{Kind: "preference", Candidate: "喜欢猫",
		Evidence: []string{"e1", "e2", "e3"}, DistinctDays: 3}, DefaultGrowthGate())
	if ok.Status != "pending" {
		t.Fatalf("足够证据应进入待审批：%+v", ok)
	}
}
