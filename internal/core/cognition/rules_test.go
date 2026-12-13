package cognition

import (
	"testing"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestAuthenticity(t *testing.T) {
	e := ExperienceEvent{ID: "x", SourceEventID: "s", SourceSeq: 1, Body: "合成", Status: Active, Access: person.Access{Scope: event.ScopePublic}}
	for _, tc := range []struct {
		a       Authenticity
		s       SourceType
		v       Veracity
		receipt string
		ok      bool
	}{
		{ActionUnverified, SystemObs, UnverifiedClaim, "", true},
		{ActionUnverified, SystemObs, VerifiedFact, "", false},
		{ActionUnverified, VerifiedReceipt, UnverifiedClaim, "proof", false},
		{ActionVerified, SystemObs, UnverifiedClaim, "proof", false},
		{ActionVerified, VerifiedReceipt, VerifiedFact, "", false},
		{ActionVerified, VerifiedReceipt, VerifiedFact, "proof", true},
		{RecordedInbound, ThirdPartyHearsay, VerifiedFact, "", false},
		{RecordedInbound, ThirdPartyHearsay, UnverifiedClaim, "", true},
	} {
		e.EventAuthenticity, e.SourceType, e.ClaimVeracity, e.ReceiptID = tc.a, tc.s, tc.v, tc.receipt
		if e.Valid() != tc.ok {
			t.Errorf("真实性校验错误 %+v", tc)
		}
	}
}
func TestWatermarks(t *testing.T) {
	w := WatermarkState{10, 5}
	if !w.CanAdvance(WatermarkState{12, 5}) || w.CanAdvance(WatermarkState{9, 6}) || w.CanAdvance(WatermarkState{12, 4}) || w.CanAdvance(WatermarkState{12, 13}) {
		t.Fatal("水位边界错误")
	}
}
