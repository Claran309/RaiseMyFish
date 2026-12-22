package contextproviders

import (
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestTemporalZones(t *testing.T) {
	s := inmem.NewShadowStore()
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	a, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelLive, ExternalUserID: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	req := cc.Request{Now: now, ThreadID: "room", Audience: event.Audience{Channel: a.Channel, ThreadID: "room", ActorID: a.ExternalUserID}, Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: "query", Text: "茶"}}}}
	p := temporalProvider{source: s}
	render := func() string {
		d, err := p.Provide(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return (cc.DefaultRenderer{}).Render(cc.Snapshot{}, []cc.SectionData{d, {Section: cc.SectionToolSchemas, Text: "tools"}, {Section: cc.SectionPersona, Text: "persona"}, {Section: cc.SectionConstitution, Text: "constitution"}})
	}
	before := render()
	e := c.ExperienceEvent{ID: "old", SourceEventID: "old", SourceSeq: 1, OccurredAt: now.Add(-24 * time.Hour), Original: a.Account, PersonID: a.PersonID, BindingVersion: a.Version, Access: person.Access{Scope: event.ScopePublic}, EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "以前喝茶"}
	write := func(v c.ExperienceEvent, tier, slot, value string) {
		if err := s.RecordExperience(ctx, v); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutState(ctx, c.StateInput{Origin: c.OriginOf(v), Tier: tier, SlotKey: slot, SummaryText: value, ValueJSON: `"` + value + `"`, CardinalityMode: "exclusive"}); err != nil {
			t.Fatal(err)
		}
	}
	write(e, "stable_profile", "drink", "茶")
	e.ID = "new"
	e.SourceEventID = "new"
	e.SourceSeq++
	e.OccurredAt = now
	e.Body = "现在喝水"
	write(e, "stable_profile", "drink", "白水")
	write(e, "hard_constraint", "diet", "不吃花生")
	e.ID = "disputed"
	e.SourceEventID = e.ID
	e.SourceSeq++
	e.Body = "也许能吃"
	write(e, "hard_constraint", "diet", "也许能吃")
	if _, err := s.PutCommitment(ctx, c.CommitmentInput{Origin: c.OriginOf(e), Debtor: "user", Creditor: "agent", Final: true, CapabilityTag: "conversation", IdempotencyKey: "read", ActionSummary: "读书", DueAt: now}); err != nil {
		t.Fatal(err)
	}
	after := render()
	prefix, _, ok := strings.Cut(before, "[ACTIVE_TRUTH")
	if !ok || !strings.HasPrefix(after, prefix+"[ACTIVE_TRUTH") || !strings.Contains(prefix, "tools") {
		t.Fatal("静态前缀发生变化")
	}
	for _, part := range []string{"[ACTIVE_TRUTH | 权威现行状态]", "[自 2026-12-21 起生效]", "不吃花生", "白水", "存在待核实冲突", "到期 2026-12-21 02:00", "读书", "[HISTORICAL_EPISODES | 历史情景参考]", "[历史背景 · 已被 2026-12-21 新状态覆盖]", "以前喝茶"} {
		_, tail, ok := strings.Cut(after, part)
		if !ok {
			t.Fatalf("缺少或顺序错误 %q: %s", part, after)
		}
		after = tail
	}
}
