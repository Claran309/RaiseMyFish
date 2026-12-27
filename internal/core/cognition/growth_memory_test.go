package cognition

import (
	"math"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestGrowthMemoryActivation(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start.Add(180 * 24 * time.Hour)
	days := AccessDays{}
	for i := range 20 {
		days.Add(start.Add(-time.Duration(i) * 6 * time.Minute))
	}
	noise := SpacedActivation(now, event.ScopePublic, days, 0, 0, false)
	mark := SpacedActivation(now, GrowthScopeSelf, AccessDays{GrowthDay(start): {Count: 1, Last: start}}, 1, 1, true)
	if math.Abs(noise.Base+4.458455647778983) > 1e-10 || math.Abs(noise.Recall-.03682377316467413) > 1e-10 || mark.Base != -1.5 || math.Abs(mark.Recall-.8411308951190849) > 1e-10 {
		t.Fatalf("180 天回归 %+v %+v", noise, mark)
	}
	if !noise.Archive(now, start, false) || noise.Archive(now, start, true) || noise.Archive(start.Add(45*24*time.Hour), start, false) || (Activation{Recall: .25}).Archive(now, start, false) {
		t.Fatal("归档阈值")
	}
	days.Add(start.Add(16 * time.Hour))
	if len(days) != 2 || days[GrowthDay(start)].Count != 20 {
		t.Fatal(days)
	}
	score := SpacedActivation(start.Add(16*time.Hour), event.ScopeUserPrivate, days, .2, .4, false)
	want := math.Log(math.Log(21)/4+math.Log(2)) + .92
	if math.Abs(score.Base-want) > 1e-10 {
		t.Fatal(score)
	}
}

func TestGrowthMemoryModalities(t *testing.T) {
	in := ExperienceInput{ExperienceEvent: ExperienceEvent{ID: "e", SourceEventID: "source", SourceSeq: 1, OccurredAt: time.Unix(1, 0), Original: person.Account{Channel: event.ChannelDM, ExternalUserID: "fixture"}, BindingVersion: 1, PersonID: person.OwnerID, Access: person.Access{Scope: GrowthScopeSelf}, Status: Active, Body: "合成观察", SourceType: SystemObs, EventAuthenticity: SystemObserved, ClaimVeracity: VerifiedFact}, TopicKey: "观察"}
	for _, m := range []Modality{ModalityDialogue, ModalityMediaWatch, ModalitySandboxPlay, ModalityLocalCompute, ModalitySelfReflect} {
		in.Modality = m
		if !in.Valid() {
			t.Fatal(m)
		}
	}
	in.Scope = event.ScopePublic
	if in.Valid() {
		t.Fatal("自主经历不可公开")
	}
	in.Scope = GrowthScopeSelf
	in.Modality = "other"
	if in.Valid() {
		t.Fatal("未知模态")
	}
	in.Modality = ModalityDialogue
	in.PersonID = "other"
	if in.Valid() {
		t.Fatal("冒用主人")
	}
}
