package operator_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"context"
	"errors"
	"testing"
)

type failedAudit struct {
	obs.AuditStore
	action string
}

func (f failedAudit) AppendAudit(ctx context.Context, e obs.AuditEntry) error {
	if e.Action == f.action {
		return errors.New("审计不可用")
	}
	return f.AuditStore.AppendAudit(ctx, e)
}
func TestLocalAuditFailure(t *testing.T) {
	for _, action := range []string{"tool_authorized", "tool_executed"} {
		db := inmem.New()
		g := operator.NewToolGateway(policy.DefaultToolPolicy(), nil, failedAudit{db.Audit, action}, nil)
		call := operator.ToolCall{Actor: "fixture", Tool: "memory_upsert", Private: true, Authorized: true, ThreadID: "qq:test:private:fixture", Channel: "qq", IdempotencyKey: "same"}
		runs := 0
		for range 2 {
			result, err := g.ExecuteLocal(t.Context(), call, func(context.Context) (string, error) { runs++; return "receipt", nil })
			if err == nil && result.Status != "failed" || result.Output != "" {
				t.Fatal("审计失败仍返回成功")
			}
		}
		if action == "tool_authorized" && runs != 0 || action == "tool_executed" && runs != 1 {
			t.Fatalf("%s 执行次数 %d", action, runs)
		}
	}
}

func TestUnifiedGateway(t *testing.T) {
	db := inmem.New()
	p := policy.DefaultToolPolicy()
	p.Whitelist["external"] = true
	p.Whitelist["write_local"] = true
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
