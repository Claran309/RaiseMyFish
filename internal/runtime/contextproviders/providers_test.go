package contextproviders

import (
	"context"
	"errors"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/toolruntime"
)

func TestRealPersonaLiveBudget(t *testing.T) {
	pack, err := persona.Load(context.Background(), filepath.Join("..", "..", "..", "personas", "dafeiyu"))
	if err != nil {
		t.Skipf("真实人格包不在工作区：%v", err)
	}
	now := time.Now().UTC()
	s := scene.New(scene.Thread{ID: "123", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	data, err := (personaProvider{pack: pack}).Provide(context.Background(), corecontext.Request{Scene: s, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if data.Truncated || !strings.Contains(data.Text, strings.TrimSpace(pack.Samples)) {
		t.Fatalf("人格段必须完整保留样例：tokens=%d truncated=%v", corecontext.EstimateTokens(data.Text), data.Truncated)
	}
}

func TestMemoryProviderUsesEmbeddingAndFallsBackOnFailure(t *testing.T) {
	now := time.Now().UTC()
	sc := scene.New(scene.Thread{ID: "room-embed", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	sc.Recent = append(sc.Recent, scene.RecentEvent{Ref: event.Ref{ID: "e1", Text: "叫我 A"}})
	capture := &captureMemory{}
	embed := &scriptedEmbedder{vector: []float32{1, 0}}
	_, err := (memoryProvider{dep: Deps{
		Memory: capture, Embedder: embed, Now: func() time.Time { return now },
	}}).Provide(context.Background(), corecontext.Request{
		Scene: sc, ThreadID: sc.ThreadID,
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: sc.ThreadID},
		Now:      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(capture.query.Embedding) != 2 || capture.query.Text == "" {
		t.Fatalf("查询未使用 embedding：%+v", capture.query)
	}
	core, logs := observer.New(zap.WarnLevel)
	embed.err = errors.New("向量不可用")
	_, err = (memoryProvider{dep: Deps{Logger: zap.New(core),
		Memory: capture, Embedder: embed, Now: func() time.Time { return now },
	}}).Provide(context.Background(), corecontext.Request{
		Scene: sc, ThreadID: sc.ThreadID,
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: sc.ThreadID},
		Now:      now,
	})
	if err != nil {
		t.Fatalf("向量失败不应让记忆 provider 失败：%v", err)
	}
	if logs.Len() != 1 || logs.All()[0].ContextMap()["component"] != "embedding" || len(logs.All()[0].ContextMap()) != 1 {
		t.Fatal("降级告警缺失或携带额外内容")
	}
	if len(capture.query.Embedding) != 0 || capture.query.Text == "" {
		t.Fatalf("向量失败时应降级文本检索：%+v", capture.query)
	}
}

type captureMemory struct {
	memory.Repository
	query memory.Query
}

func (m *captureMemory) Search(_ context.Context, q memory.Query) ([]memory.Scored, error) {
	m.query = q
	return nil, nil
}

func (m *captureMemory) LatestSummaries(context.Context, string, string, int) ([]memory.Summary, error) {
	return nil, nil
}

type scriptedEmbedder struct {
	vector []float32
	err    error
}

func (e *scriptedEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	if e.err != nil {
		return nil, e.err
	}
	return [][]float32{append([]float32(nil), e.vector...)}, nil
}

func (e *scriptedEmbedder) Model() string { return "test-embedding" }

type traceRepo struct{ captureMemory }

func (traceRepo) Search(context.Context, memory.Query) ([]memory.Scored, error) {
	return []memory.Scored{{Item: memory.Item{ID: "source-a", Kind: memory.KindClaim, OwnerID: "subject-a", CreatedAt: time.Unix(123, 0), Scope: event.ScopeRoom, Authority: memory.AuthorityClaim, Content: "合成线索"}}}, nil
}
func TestBriefProvenance(t *testing.T) {
	data, err := (memoryProvider{dep: Deps{Memory: &traceRepo{}}}).Provide(t.Context(), corecontext.Request{ThreadID: "room", Audience: event.Audience{ThreadID: "room", Channel: event.ChannelLive}})
	if err != nil {
		t.Fatal(err)
	}
	brief := data.Payload.(memory.Brief)
	if len(brief.Items) != 1 || !brief.Items[0].At.Equal(time.Unix(123, 0)) {
		t.Fatalf("渲染不得改动来源时间：%+v", brief)
	}
	for _, want := range []string{"1970-01-01T08:02:03+08:00", "subject-a", "source-a", "claim", "未核实"} {
		if !strings.Contains(data.Text, want) {
			t.Errorf("缺少 %s: %s", want, data.Text)
		}
	}
}

func TestRegistryPrefixAcrossTurns(t *testing.T) {
	registry, err := toolruntime.NewRegistry(toolruntime.Tool{Name: "lookup", Description: "合成工具", Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
		return toolruntime.Output{}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	var prompt string
	model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		prompt = req.User
		return reasoner.Response{Text: `{"action":"final","final":"好"}`}, nil
	})
	loop, err := toolruntime.New(model, registry, 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var providers []corecontext.Provider
	for _, p := range All(Deps{Constitution: "合成约束", Persona: persona.Pack{Soul: "合成人格"}}) {
		switch p.Section() {
		case corecontext.SectionSafety, corecontext.SectionConstitution, corecontext.SectionPersona, corecontext.SectionToolSchemas, corecontext.SectionScene, corecontext.SectionTools, corecontext.SectionPolicy:
			providers = append(providers, p)
		}
	}
	c, err := corecontext.NewCompiler(providers, nil, 3000, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var prefix string
	for _, thread := range []string{"room-one", "room-two"} {
		req := corecontext.Request{ThreadID: thread, Scene: scene.New(scene.Thread{ID: thread, Kind: scene.KindRoom, Channel: event.ChannelLive}), ToolSchemas: loop.SchemaText(), ToolEvidence: []corecontext.ToolEvidence{{Tool: "lookup", Summary: thread}}}
		snap, err := c.Compile(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		prompt = ""
		loop.Run(t.Context(), toolruntime.Request{Context: snap.Rendered, Question: thread, Scope: toolruntime.Scope{ContextRequest: req}})
		head, tail, ok := strings.Cut(prompt, "## 当前场景")
		if !ok || !strings.Contains(head, "合成约束\n\n## 人格核心\n合成人格\n\n## 工具定义\n- lookup：合成工具 参数") || !strings.Contains(head, "properties") || strings.Contains(head, thread) || !strings.Contains(tail, thread) || strings.Contains(tail, "合成工具") || prefix != "" && prefix != head {
			t.Fatalf("静态前缀或动态内容错误 %q", prompt)
		}
		prefix = head
	}
}

func TestPackConstitutionBudget(t *testing.T) {
	pack := persona.Pack{Constitution: "合成核心", Soul: "合成身份", Rules: "合成规则", Samples: strings.Repeat("样", 5000), Contexts: map[string]string{"live": "合成场景"}}
	var ps []corecontext.Provider
	for _, p := range All(Deps{Persona: pack, Constitution: "旧输入"}) {
		switch p.Section() {
		case corecontext.SectionSafety, corecontext.SectionConstitution, corecontext.SectionPersona, corecontext.SectionChannelRules:
			ps = append(ps, p)
		}
	}
	req := corecontext.Request{ThreadID: "room", Scene: scene.New(scene.Thread{ID: "room", Kind: scene.KindRoom, Channel: event.ChannelLive})}
	for _, limit := range []int{5000, 1} {
		c, err := corecontext.NewCompiler(ps, nil, limit, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := c.Compile(t.Context(), req)
		if limit == 1 {
			if err == nil || !strings.Contains(err.Error(), "宪法") {
				t.Fatalf("预算不足未失败 %v", err)
			}
			continue
		}
		if err != nil || !strings.HasPrefix(snap.Rendered, "## 硬约束") || strings.Count(snap.Rendered, "合成核心") != 1 ||
			!strings.Contains(snap.Rendered, "合成核心\n\n## 人格核心\n合成身份\n\n合成规则") ||
			!strings.Contains(snap.Rendered, "## 渠道与房间固定规则") || !strings.Contains(snap.Rendered, "合成场景") || !strings.Contains(snap.Rendered, pack.Samples) ||
			strings.Contains(snap.Rendered, "旧输入") {
			t.Fatalf("静态段顺序或去重错误 %v %q", err, snap.Rendered)
		}
	}
}

func TestRecentComplete(t *testing.T) {
	req := corecontext.Request{}
	text := strings.Repeat("字", 180)
	for _, kind := range []event.Kind{event.KindMessage, "assistant_attempt"} {
		req.Scene.Recent = append(req.Scene.Recent, scene.RecentEvent{Ref: event.Ref{Text: text, Kind: kind, Scope: event.ScopePublic, Seq: 11}})
	}
	data, err := (recentProvider{dep: Deps{GrowthPrompt: &fakeGrowthPromptSource{}}}).Provide(context.Background(), req)
	turns := data.Payload.([]corecontext.RecentTurn)
	if err != nil || len(turns) != 1 || turns[0].Text != text || turns[0].Seq != 11 {
		t.Fatalf("len=%d, err=%v", len(turns), err)
	}
}
