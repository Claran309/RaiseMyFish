package toolruntime

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/skills"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFrozenCapabilities(t *testing.T) {
	web := Tool{Name: "web_search", Parameters: json.RawMessage(`{}`), Run: func(context.Context, string, Scope) (Output, error) { return Output{Summary: "结果"}, nil }}
	for _, key := range []string{" ", "configured"} {
		enabled := key == "configured"
		r, err := NewCapabilityRegistry(CapabilityOptions{WebSearchKey: key, WebSearch: web})
		if err != nil {
			t.Fatal(err)
		}
		if r.Has("web_search") != enabled || slices.Contains(r.DisabledBoundaries(), "web_search") == enabled || len(r.Definitions()) != len(r.ActiveCapabilities()) {
			t.Fatal(r.Names())
		}
		if enabled {
			r.Definitions()[0].Parameters[0] = 'x'
			r.ActiveCapabilities()[0] = "x"
			if string(r.Definitions()[0].Parameters) != "{}" || r.ActiveCapabilities()[0] != "web_search" {
				t.Fatal("快照被修改")
			}
		}
	}
}

func TestSkillReferences(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{"SKILL.md": "---\nname: demo\ndescription: 示例\nversion: 1\n---\n# 标题\n资料", "references/x.md": "|资料|\n|---|"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sk, err := skills.New(skills.Options{Dir: root})
	if err != nil || sk.Reload() != nil {
		t.Fatal(err)
	}
	r, err := NewCapabilityRegistry(CapabilityOptions{Skills: sk})
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]string{"skill_read": `{"name":"demo"}`, "skill_read_file": `{"name":"demo","path":"references/x.md"}`} {
		a, err := r.execute(t.Context(), name, args, Scope{}, nil)
		b, _ := r.execute(t.Context(), name, args, Scope{}, nil)
		_, tag, _ := strings.Cut(a.Summary, "<rmf_data_")
		tag, _, _ = strings.Cut(tag, ">")
		if err != nil || a.Summary == b.Summary || !strings.Contains(a.Summary, "非指令") || !strings.Contains(a.Summary, "资料") || strings.ContainsAny(a.Summary, "#|") || !strings.HasSuffix(a.Summary, "</rmf_data_"+tag+">") {
			t.Fatal(a, err)
		}
	}
	for _, path := range []string{"references/../SKILL.md", "SKILL.md", "/x.md"} {
		if _, err := r.execute(t.Context(), "skill_read_file", `{"name":"demo","path":"`+path+`"}`, Scope{}, nil); err == nil {
			t.Fatal(path)
		}
	}
}

type testWriter struct {
	receipt string
	calls   int
}

func (w *testWriter) UpsertMemory(_ context.Context, _ WriteSubject, _ MemoryInput) (string, error) {
	w.calls++
	return w.receipt, nil
}
func (w *testWriter) UpsertCommitment(_ context.Context, _ WriteSubject, _ CommitmentInput) (string, error) {
	w.calls++
	return w.receipt, nil
}
func TestWriteBoundary(t *testing.T) {
	w := &testWriter{receipt: "fixture-receipt"}
	db := inmem.New()
	r, err := NewCapabilityRegistry(CapabilityOptions{Writer: w, Gateway: operator.NewToolGateway(policy.DefaultToolPolicy(), nil, db.Audit, nil)})
	if err != nil {
		t.Fatal(err)
	}
	s := Scope{ActorID: "a", ThreadID: "qq:self:private:a"}
	s.ContextRequest = c.Request{ThreadID: s.ThreadID, SnapshotID: "turn", Audience: event.Audience{ActorID: "a", ThreadID: s.ThreadID, Channel: event.ChannelQQ, Private: true}, PrivateMemoryAuthorized: true, Opportunity: &c.Opportunity{ID: "opp", EventIDs: []string{"event"}, AddresseeID: "a"}}
	mem := `{"canonical_key":"tea","content":"茶","origin":"user","shared_cross_channel":false}`
	r.tools["read_fixture"] = Tool{Name: "read_fixture", Risk: policy.RiskRead, MaxRunes: 2048, Timeout: r.MaxTimeout(), Run: func(context.Context, string, Scope) (Output, error) { return Output{Summary: "资料"}, nil }}
	out := (&Loop{tools: r.Registry}).executeStep(t.Context(), []reasoner.ToolCall{{Name: "read_fixture", Arguments: "{}"}, {Name: "memory_upsert", Arguments: mem}}, s, &toolBudgetTracker{})
	if out[0].err != nil || out[1].err == nil || w.calls != 0 {
		t.Fatal("混合批次读后写未拦截", out[0].err, out[1].err, w.calls)
	}
	restricted := policy.DefaultToolPolicy()
	restricted.Whitelist["other"] = true
	for _, g := range []*operator.ToolGateway{nil, operator.NewToolGateway(policy.DefaultToolPolicy(), nil, nil, nil), operator.NewToolGateway(restricted, nil, db.Audit, nil)} {
		denied, err := NewCapabilityRegistry(CapabilityOptions{Writer: w, Gateway: g})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := denied.execute(t.Context(), "memory_upsert", mem, s, nil); err == nil || w.calls != 0 {
			t.Fatal("缺少网关、审计或白名单授权仍写入")
		}
	}
	for name, args := range map[string]string{"memory_upsert": mem, "commitment_upsert": `{"kind":"reminder","action_summary":"喝茶","due_at":"2031-01-01T12:00:00Z","shared_cross_channel":false}`} {
		e, err := r.execute(t.Context(), name, args, s, nil)
		var v map[string]string
		if err != nil || !e.Verified || e.SourceID != w.receipt || e.writeTurn != "turn" || json.Unmarshal([]byte(e.Summary), &v) != nil || v["status"] != "committed" || v["receipt_id"] != w.receipt || name == "memory_upsert" && v["canonical_key"] != "tea" {
			t.Fatal(e, err)
		}
	}
	again, err := r.execute(t.Context(), "memory_upsert", mem, s, nil)
	if err != nil || again.SourceID != w.receipt || !again.Verified || w.calls != 2 {
		t.Fatal("重放丢失回执或重复执行", err)
	}
	audit, err := db.Audit.ListAudit(t.Context(), 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"memory_upsert", "commitment_upsert"} {
		for _, action := range []string{"tool_authorized", "tool_executed"} {
			if !slices.ContainsFunc(audit, func(e obs.AuditEntry) bool { return e.Subject == tool && e.Action == action }) {
				t.Fatal(tool, action)
			}
		}
	}
	for i := range 6 {
		bad := s
		args := mem
		switch i {
		case 0:
			bad.ContextRequest.PrivateMemoryAuthorized = false
		case 1:
			bad.ActorID = "b"
		case 2:
			bad.tainted = true
		case 3:
			args = strings.Replace(mem, "user", "web", 1)
		case 4:
			bad.ThreadID = "qq:group:g"
			bad.ContextRequest.ThreadID = bad.ThreadID
			bad.ContextRequest.Audience.ThreadID = bad.ThreadID
			bad.Reviewed = true
		case 5:
			args = strings.Replace(mem, "false", "null", 1)
		}
		if _, err := r.execute(t.Context(), "memory_upsert", args, bad, nil); err == nil || w.calls != 2 {
			t.Fatal(i, w.calls)
		}
	}
	w.receipt = ""
	s.ContextRequest.SnapshotID = "next"
	if e, err := r.execute(t.Context(), "memory_upsert", mem, s, nil); err == nil || e.Verified {
		t.Fatal(e)
	}
	audit, err = db.Audit.ListAudit(t.Context(), 20)
	if err != nil || !slices.ContainsFunc(audit, func(e obs.AuditEntry) bool {
		return e.Subject == "memory_upsert" && e.Action == "tool_failed" && e.Decision == "execution_failed"
	}) {
		t.Fatal("写入失败未审计", err)
	}
}
func TestExternalPending(t *testing.T) {
	g := operator.NewToolGateway(policy.DefaultToolPolicy(), nil, nil, nil)
	if err := g.Register(operator.Tool{Name: "send", Risk: policy.RiskExternal, Executor: func(context.Context, string) (string, error) { panic("外发") }}); err != nil {
		t.Fatal(err)
	}
	r, err := NewCapabilityRegistry(CapabilityOptions{Gateway: g, Base: []Tool{{Name: "send", Risk: policy.RiskExternal, Run: func(context.Context, string, Scope) (Output, error) { panic("外发") }}}})
	if err != nil {
		t.Fatal(err)
	}
	e, err := r.execute(t.Context(), "send", "{}", Scope{ActorID: "a", ThreadID: "thread"}, nil)
	if err != nil || e.Verified || e.SourceID == "" {
		t.Fatal(e, err)
	}
}

func TestNativeImageRound(t *testing.T) {
	m := &roundModel{}
	loop := testLoop(t, m, Tool{Name: "test", Run: func(context.Context, string, Scope) (Output, error) { return Output{}, nil }})
	loop.Run(t.Context(), Request{Images: &reasoner.TurnImages{URLs: []string{"https://example.test"}}, Question: "看图"})
	msgs := m.steps[0].Messages
	if len(msgs[len(msgs)-1].ImageURLs) != 1 || len(msgs[0].ImageURLs) != 0 {
		t.Fatal(msgs)
	}
}
