package toolruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

type roundModel struct {
	steps   []reasoner.ToolRequest
	replies []reasoner.ToolResponse
}

func (m *roundModel) Generate(context.Context, reasoner.Request) (reasoner.Response, error) {
	return reasoner.Response{Text: "fallback"}, nil
}
func (m *roundModel) GenerateTools(_ context.Context, r reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	m.steps = append(m.steps, r)
	if len(m.replies) == 0 {
		return reasoner.ToolResponse{Text: "final", ReasoningContent: "discard"}, nil
	}
	next := m.replies[0]
	m.replies = m.replies[1:]
	return next, nil
}

func testLoop(t *testing.T, m reasoner.Reasoner, tools ...Tool) *Loop {
	t.Helper()
	reg, err := NewRegistry(tools...)
	if err != nil {
		t.Fatal(err)
	}
	loop, err := New(m, reg, 0, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return loop
}

func TestFastParallelNativeRoundTrip(t *testing.T) {
	ready := make(chan struct{})
	m := &roundModel{replies: []reasoner.ToolResponse{{Calls: []reasoner.ToolCall{{Name: "z"}, {Name: "a", ID: "id2"}}, ReasoningContent: "same-turn"}}}
	loop := testLoop(t, m, Tool{Name: "z", Timeout: time.Second, Run: func(ctx context.Context, _ string, _ Scope) (Output, error) {
		select {
		case <-ready:
			return Output{Summary: "first"}, nil
		case <-ctx.Done():
			return Output{}, ctx.Err()
		}
	}}, Tool{Name: "a", Run: func(context.Context, string, Scope) (Output, error) {
		close(ready)
		return Output{Summary: "second"}, nil
	}})
	r := loop.Run(t.Context(), Request{Tier: TierFast})
	if r.Degraded || r.Steps != 2 || r.Text != "final" || len(r.Evidence) != 2 || r.Evidence[0].Tool != "z" || r.Evidence[1].Tool != "a" {
		t.Fatal(r)
	}
	req := m.steps[1]
	if req.Tools[0].Name != "a" || !req.DisableThinking || len(req.Messages) != 5 {
		t.Fatal(req)
	}
	a, first, second := req.Messages[2], req.Messages[3], req.Messages[4]
	if a.ReasoningContent != "same-turn" || a.Role != "assistant" || first.ToolCallID == "" || first.ToolCallID != a.ToolCalls[0].ID || second.ToolCallID != "id2" || !strings.Contains(first.Content, "first") || !strings.Contains(second.Content, "second") {
		t.Fatal(req)
	}
	loop.Run(t.Context(), Request{Tier: TierStrong})
	for _, msg := range m.steps[2].Messages {
		if msg.ReasoningContent != "" {
			t.Fatal("跨轮泄漏")
		}
	}
}

func TestBreakerHalfOpenAndStableCatalog(t *testing.T) {
	now := time.Now()
	n := 0
	m := new(roundModel)
	loop := testLoop(t, m, Tool{Name: "test", Run: func(context.Context, string, Scope) (Output, error) {
		n++
		if n <= 5 {
			return Output{}, errors.New("unavailable")
		}
		return Output{Summary: "ok"}, nil
	}})
	b := NewCircuitBreaker(func() time.Time { return now })
	loop.tools.SetCircuitBreaker(b)
	before, _ := json.Marshal(loop.ToolDefinitions())
	for range 6 {
		m.replies = []reasoner.ToolResponse{{Calls: []reasoner.ToolCall{{Name: "test"}}}}
		loop.Run(t.Context(), Request{})
	}
	if n != 5 || !strings.Contains(m.steps[11].Messages[3].Content, "已有信息") {
		t.Fatal(n)
	}
	for _, step := range m.steps {
		got, _ := json.Marshal(step.Tools)
		if !bytes.Equal(got, before) {
			t.Fatal(string(got))
		}
	}
	now = now.Add(30 * time.Second)
	probe := b.begin("test")
	if probe == nil || b.begin("test") != nil {
		t.Fatal("半开探针不唯一")
	}
	b.finish("test", probe, true)
	if b.begin("test") != nil {
		t.Fatal("试探失败未重新熔断")
	}
	now = now.Add(30 * time.Second)
	for range 2 {
		if _, err := loop.tools.execute(t.Context(), "test", "", Scope{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n != 7 {
		t.Fatal(n)
	}
}

func TestSpinAfterTwoNormalizedErrors(t *testing.T) {
	m := &roundModel{}
	for _, arg := range []string{`{"a":1,"b":"x y"}`, `{"b":"x  y", "a":1}`} {
		m.replies = append(m.replies, reasoner.ToolResponse{Calls: []reasoner.ToolCall{{Name: "test", Arguments: arg}}})
	}
	n := 0
	loop := testLoop(t, m, Tool{Name: "test", Run: func(context.Context, string, Scope) (Output, error) { n++; return Output{}, errors.New("failed") }})
	r := loop.Run(t.Context(), Request{})
	if !r.NoProgressTripped || n != 2 || len(m.steps) != 2 || r.Text != "fallback" {
		t.Fatal(n, r)
	}
}

type artifactFixture struct {
	saved ArtifactInput
	read  ArtifactReadRequest
}

func (f *artifactFixture) SaveArtifact(_ context.Context, input ArtifactInput) (string, error) {
	f.saved = input
	return "id", nil
}
func (f *artifactFixture) ReadArtifact(_ context.Context, r ArtifactReadRequest) (ArtifactChunk, error) {
	f.read = r
	if r.Scope != f.saved.Scope || r.OwnerID != f.saved.OwnerID || r.ThreadID != f.saved.ThreadID || r.ArtifactID != "id" {
		return ArtifactChunk{}, errors.New("denied")
	}
	return ArtifactChunk{Content: string([]rune(f.saved.Content)[r.OffsetRunes : r.OffsetRunes+r.LimitRunes]), HasMore: true}, nil
}
func TestSpillPreviewAndReadIsolation(t *testing.T) {
	raw := "始" + strings.Repeat("鱼", 5000) + "终"
	f := new(artifactFixture)
	scope := Scope{ThreadID: "thread", ActorID: "owner"}
	scope.ContextRequest.Audience = event.Audience{ThreadID: "thread", ActorID: "owner", Private: true}
	m := &roundModel{}
	read := ArtifactRead(f)
	loop := testLoop(t, m, read, Tool{Name: "long", Run: func(context.Context, string, Scope) (Output, error) { return Output{Summary: raw}, nil }})
	for _, store := range []SpillStore{nil, f} {
		loop.SetSpillStore(store)
		m.replies = []reasoner.ToolResponse{{Calls: []reasoner.ToolCall{{Name: "long"}}}}
		r := loop.Run(t.Context(), Request{Scope: scope})
		got := r.Evidence[0].Summary
		_, body, found := strings.Cut(got, ">\n")
		body, _, closed := strings.Cut(body, "\n</rmf_data_")
		if !found || !closed || !strings.HasPrefix(body, "始") || !strings.HasSuffix(body, "终") || len([]rune(got)) > 500 || strings.Contains(got, "[artifact:id | tokens=") != (store != nil) {
			t.Fatal(got)
		}
	}
	if f.saved.Content != raw || f.saved.TokenEst != corecontext.EstimateTokens(raw) || f.saved.Scope != event.ScopeUserPrivate || f.saved.ToolName != "long" {
		t.Fatal("未保存完整资料")
	}
	args := `{"artifact_id":"id","offset_runes":1,"limit_runes":2}`
	if out, err := read.Run(t.Context(), args, scope); err != nil || !strings.HasPrefix(out.Summary, "鱼鱼\n") || f.read.OffsetRunes != 1 {
		t.Fatal(out, err)
	}
	for _, bad := range []string{`{}`, `{"artifact_id":"id","owner_id":"owner"}`, `{"artifact_id":"id","offset_runes":-1}`} {
		if _, err := read.Run(t.Context(), bad, scope); err == nil {
			t.Fatal(bad)
		}
	}
	for i := range 3 {
		s := scope
		switch i {
		case 0:
			s.ActorID = "other"
			s.ContextRequest.Audience.ActorID = "other"
		case 1:
			s.ThreadID = "other"
			s.ContextRequest.Audience.ThreadID = "other"
		case 2:
			s.ContextRequest.Audience.Private = false
		}
		if _, err := read.Run(t.Context(), args, s); err == nil {
			t.Fatal("跨范围读取", i)
		}
	}
}
