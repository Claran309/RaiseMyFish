package cognition

import (
	"testing"
	"time"
)

func TestFelicity(t *testing.T) {
	now := time.Now()
	good := CommitmentInput{Final: true, Debtor: "user", Creditor: "agent", ActionSummary: "一起读书", CapabilityTag: "conversation", IdempotencyKey: "fixture"}
	if _, err := good.NewCommitment(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*CommitmentInput){
		func(v *CommitmentInput) { v.ThirdParty = true },
		func(v *CommitmentInput) { v.Debtor = "third_party" },
		func(v *CommitmentInput) { v.Final = false },
		func(v *CommitmentInput) { v.ActionSummary = "下次一定" },
		func(v *CommitmentInput) { v.ActionSummary = "帮我答应老板明天交稿" },
		func(v *CommitmentInput) { v.ActionSummary = "假如有空再说" },
		func(v *CommitmentInput) { v.ActionSummary = "转账" },
		func(v *CommitmentInput) { v.CapabilityTag = "purchase" },
		func(v *CommitmentInput) { v.CapabilityTag = "reminder"; v.RemindAt = now },
		func(v *CommitmentInput) {
			v.CapabilityTag = "reminder"
			v.DueAt = now
			v.RemindAt = now.Add(time.Hour)
			v.DeliveryThread = "room"
		},
	} {
		v := good
		change(&v)
		if _, err := v.NewCommitment(); err == nil {
			t.Fatalf("误放行 %+v", v)
		}
	}
	for _, from := range []string{"fulfilled", "expired", "superseded", "cancelled"} {
		if CanTransition(from, "active") {
			t.Fatal("终态回退")
		}
	}
}
