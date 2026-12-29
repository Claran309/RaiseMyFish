package toolruntime

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/operator"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestH1Write(t *testing.T) {
	w := &testWriter{receipt: "fixture-receipt"}
	db := inmem.New()
	r, err := NewCapabilityRegistry(CapabilityOptions{Writer: w, Gateway: operator.NewToolGateway(policy.DefaultToolPolicy(), nil, db.Audit, nil)})
	if err != nil {
		t.Fatal(err)
	}
	s := Scope{ActorID: "a", ThreadID: "qq:self:private:a"}
	s.ContextRequest = c.Request{ThreadID: s.ThreadID, SnapshotID: "turn", Audience: event.Audience{ActorID: "a", ThreadID: s.ThreadID, Channel: event.ChannelQQ, Private: true}, PrivateMemoryAuthorized: true, Opportunity: &c.Opportunity{ID: "opp", EventIDs: []string{"event"}, AddresseeID: "a"}}
	mem := `{"canonical_key":"tea","content":"茶","origin":"user"}`

	if _, err := r.execute(t.Context(), "memory_upsert", mem, s, nil); err != nil {
		t.Error(err)
	}
	w.receipt = ""
	s.ContextRequest.SnapshotID = "next"
	if _, err := r.execute(t.Context(), "memory_upsert", mem, s, nil); err == nil {
		t.Fatal("缺回执")
	}
	rows, err := db.Audit.ListAudit(t.Context(), 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		if a.Action == "tool_failed" && strings.Contains(a.Detail, "execution_failed") {
			return
		}
	}
	t.Fatal("缺少审计原因")
}

type rejectedWriter struct{ *testWriter }

func (w rejectedWriter) UpsertMemory(_ context.Context, _ WriteSubject, in MemoryInput) (string, error) {
	if in.SharedCrossChannel {
		return "", RejectWrite("shared_cross_channel_not_allowed")
	}
	return "", errors.New("SQL fixture-private")
}
func TestH1WriteReasons(t *testing.T) {

	w := &testWriter{receipt: "fixture-receipt"}
	db := inmem.New()
	r, err := NewCapabilityRegistry(CapabilityOptions{Writer: rejectedWriter{w}, Gateway: operator.NewToolGateway(policy.DefaultToolPolicy(), nil, db.Audit, nil)})
	if err != nil {
		t.Fatal(err)
	}
	s := Scope{ActorID: "a", ThreadID: "qq:self:private:a"}
	s.ContextRequest = c.Request{ThreadID: s.ThreadID, SnapshotID: "turn", Audience: event.Audience{ActorID: "a", ThreadID: s.ThreadID, Channel: event.ChannelQQ, Private: true}, PrivateMemoryAuthorized: true, Opportunity: &c.Opportunity{ID: "opp", EventIDs: []string{"event"}, AddresseeID: "a"}}

	for _, shared := range []string{"true", "false"} {
		_, err := r.execute(t.Context(), "memory_upsert", `{"canonical_key":"tea","content":"茶","origin":"user","shared_cross_channel":`+shared+"}", s, nil)
		if err == nil || strings.Contains(toolFailureText(err), "fixture-private") {
			t.Fatal(err)
		}
		if shared == "true" && !strings.Contains(toolFailureText(err), "shared_cross_channel_not_allowed") {
			t.Fatal(err)
		}
	}
	rows, err := db.Audit.ListAudit(t.Context(), 20)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range rows {
		if a.Action == "tool_failed" {
			seen[a.Detail] = true
		}
	}
	if !seen["shared_cross_channel_not_allowed"] || !seen["execution_failed"] {
		t.Fatal(seen)
	}
}
