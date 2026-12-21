package cognition

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestEvidenceClassesAndRepetition(t *testing.T) {
	a := ExperienceEvent{ID: "A", SourceEventID: "A", SourceSeq: 1, Body: "合成声明", PersonID: "person:a", BindingVersion: 1, Original: person.Account{Channel: event.ChannelQQ, ExternalUserID: "fixture"}, Access: person.Access{Scope: event.ScopePublic}, Status: Active, EventAuthenticity: RecordedInbound, SourceType: UserClaim, ClaimVeracity: UnverifiedClaim}
	if Classify(a) != Claim {
		t.Fatal("声明分级错误")
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := PartitionSnapshot{Request: Request{Partition: Partition{Access: a.Access, Level: "l3"}}}
	for i, thread := range []string{"first", "first", "next"} {
		e := a
		e.ID = []string{"A", "B", "C"}[i]
		e.SourceSeq = int64(i + 1)
		s.Dependencies.Events = append(s.Dependencies.Events, Observation{ExperienceEvent: e, Thread: thread, Occurred: at.AddDate(0, 0, i/2)})
	}
	in := s.Input()
	if in.People != 1 || in.Sessions != 2 || in.Days != 2 {
		t.Fatal("重复计为独立来源")
	}
	u := CognitionUnit{Kind: StableCognition, Projection: Projection{EvidenceIDs: []Evidence{{"A", 1}, {"B", 1}, {"C", 1}}}}
	if s.supports(u) {
		t.Fatal("跨日声明伪装为事实")
	}
	u.Kind = ExplicitFact
	if s.supports(u) {
		t.Fatal("重复绕过核验")
	}
	e := &s.Dependencies.Events[0].ExperienceEvent
	e.SourceType = SystemObs
	e.EventAuthenticity = SystemObserved
	e.ClaimVeracity = VerifiedFact
	if Classify(*e) != Fact || !s.supports(u) {
		t.Fatal("核验丢失")
	}
	e.EventAuthenticity = ActionUnverified
	e.ClaimVeracity = UnverifiedClaim
	if Classify(*e) != Inference || s.supports(u) {
		t.Fatal("推断冒充真实经历")
	}
	e.EventAuthenticity = RecordedInbound
	e.PersonID = person.OwnerID
	e.SourceType = OwnerDirect
	u.Kind = StableCognition
	u.EvidenceIDs = u.EvidenceIDs[:1]
	u.Body = e.Body
	if Classify(*e) != Statement || !s.supports(u) {
		t.Fatal("主人直接陈述被拒")
	}
	e.SourceType = SystemObs
	e.EventAuthenticity = SystemObserved
	e.Scope = event.ScopeSystem
	e.OwnerPersonID = person.OwnerID
	s.Access = e.Access
	u.Kind = SelfNarrative
	if Classify(*e) != SelfThought || !s.supports(u) {
		t.Fatal("自我叙述被拒")
	}
	u.Kind = ExplicitFact
	if s.supports(u) {
		t.Fatal("主观叙述成为事实")
	}
	e.SourceType = UserClaim
	e.EventAuthenticity = RecordedInbound
	e.Scope = event.ScopeUserPrivate
	s.Access = e.Access
	u.Kind = TentativeInterest
	if !s.supports(u) {
		t.Fatal("个人偏好被拒")
	}
	u.Kind = StableCognition
	if s.supports(u) {
		t.Fatal("私域声明升级为稳定事实")
	}
}
func TestBudgetWindowBinding(t *testing.T) {
	end := time.Date(2026, 1, 1, 23, 59, 59, 0, time.UTC)
	limit := Amount{10, 10}
	req := BudgetRequest{ReservationID: "id", RunID: "run", AttemptID: "attempt", Hourly: limit, Daily: limit, Estimate: limit, ExpiresAt: end.Add(time.Hour)}
	r, err := req.New(end)
	if err != nil {
		t.Fatal(err)
	}
	var ls [2]Ledger
	for i := range ls {
		if err := r.Admit(&ls[i], i); err != nil {
			t.Fatal(err)
		}
	}
	r.State = "in_flight"
	if err := r.Finish(&ls, Usage{}, end.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r.HourKey != "2026010123" || r.DayKey != "20260101" || r.State != "unknown_settled" {
		t.Fatal("跨窗核销错误")
	}
	if err := r.Finish(&ls, Usage{Cost: 20, Prompt: 2}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if !r.Reconciled || ls[0].Used != (Amount{10, 20}) || ls[1] != ls[0] {
		t.Fatal("迟到对账错误")
	}
}
