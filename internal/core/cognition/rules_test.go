package cognition

import (
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestTombstoneIDs(t *testing.T) {
	base := RedactionTombstone{SourceEventID: strings.Repeat("x", 128), OperatorID: person.OwnerID, At: time.Unix(1, 0), Operation: PrivacyDelete, Reason: PrivacyRequest}
	if !base.Valid() {
		t.Fatal("合法不透明标识被拒绝")
	}
	system := base
	system.OperatorID = "system:governance"
	if !system.Valid() {
		t.Fatal("系统治理主体被拒绝")
	}
	for _, id := range []string{"private-note-42", "person:owner_A.1-2", "system:other"} {
		operator := base
		operator.OperatorID = id
		if operator.Valid() {
			t.Errorf("接受了非治理主体 %q", id)
		}
	}
	for _, bad := range []string{"", "合成正文", "free text", "a\nb", "a\x00b", "a/b", strings.Repeat("x", 129)} {
		source, operator := base, base
		source.SourceEventID = bad
		operator.OperatorID = bad
		if source.Valid() || operator.Valid() {
			t.Errorf("墓碑接受了非法标识 %q", bad)
		}
	}
}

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
