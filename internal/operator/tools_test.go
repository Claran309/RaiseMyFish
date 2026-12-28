package operator_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/operator"
	"context"
	"testing"
)

func TestUnifiedGateway(t *testing.T) {
	db := inmem.New()
	p := policy.DefaultToolPolicy()
	p.Whitelist["external"] = true
	g := operator.NewToolGateway(p, db.Operator, db.Audit, nil)
	runs := 0
	for _, risk := range []policy.Risk{policy.RiskRead, operator.RiskWriteLocal, policy.RiskExternal} {
		if err := g.Register(operator.Tool{Name: string(risk), Risk: risk, Executor: func(context.Context, string) (string, error) { runs++; return "done", nil }}); err != nil {
			t.Fatal(err)
		}
	}
	call := operator.ToolCall{Actor: "fixture", Channel: "qq", ThreadID: "qq:self:private:fixture", Private: true, Authorized: true, IdempotencyKey: "turn"}
	for i, tc := range []struct{ name, want string }{{"read", "ok"}, {"write_local", "ok"}, {"write_local", "denied"}, {"external", "approval_required"}} {
		call.Tool = tc.name
		if i == 2 {
			call.ThreadID = "qq:group:fixture"
		}
		r, err := g.Execute(t.Context(), call)
		if err != nil || r.Status != tc.want || i == 3 && r.ApprovalID == "" {
			t.Fatal(r, err)
		}
	}
	rows, err := db.Audit.ListAudit(t.Context(), 10)
	if err != nil || len(rows) < 3 || runs != 2 {
		t.Fatal(rows, runs, err)
	}
}
