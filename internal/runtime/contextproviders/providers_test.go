package contextproviders

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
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
	if !data.Truncated || corecontext.EstimateTokens(data.Text) > 3000 {
		t.Fatalf("直播人格段必须按预算截断：tokens=%d truncated=%v", corecontext.EstimateTokens(data.Text), data.Truncated)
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
	embed.err = errors.New("向量不可用")
	_, err = (memoryProvider{dep: Deps{
		Memory: capture, Embedder: embed, Now: func() time.Time { return now },
	}}).Provide(context.Background(), corecontext.Request{
		Scene: sc, ThreadID: sc.ThreadID,
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: sc.ThreadID},
		Now:      now,
	})
	if err != nil {
		t.Fatalf("向量失败不应让记忆 provider 失败：%v", err)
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
