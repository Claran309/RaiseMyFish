package worker

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/obs"
	"context"
	"errors"
	"testing"
	"time"
)

type foldModel struct {
	text string
	err  error
}

func (m foldModel) Generate(context.Context, reasoner.Request) (reasoner.Response, error) {
	time.Sleep(2 * time.Millisecond)
	return reasoner.Response{Model: "summary", Text: m.text, Usage: reasoner.Usage{PromptTokens: obs.IntPtr(12), CachedPromptTokens: obs.IntPtr(3), CompletionTokens: obs.IntPtr(5)}}, m.err
}
func TestFoldLedger(t *testing.T) {
	for _, err := range []error{nil, errors.New("failed")} {
		store := inmem.New().Usage
		metrics := obs.NewMetrics(16)
		p := Pool{deps: Deps{Now: time.Now, ProviderScope: "mock", Usage: &obs.UsageRecorder{Store: store, Metrics: metrics}, MaxPromptTokens: 8000, SummaryModel: foldModel{err: err}}}
		if _, _, gotErr := p.fold(t.Context(), "", nil, nil); !errors.Is(gotErr, err) {
			t.Fatalf("fold err = %v, want %v", gotErr, err)
		}
		rows, e := store.ListUsage(t.Context(), obs.UsageQuery{})
		got := metrics.Snapshot().LLMTokens[obs.MetricsPurpose("session_compaction")]
		if e != nil || len(rows) != 1 || rows[0].OK != (err == nil) || rows[0].Model != "summary" || rows[0].ProviderScope != "mock" || rows[0].Purpose != "session_compaction" || rows[0].LatencyMS < 1 || *rows[0].PromptTokens != 12 || got.Prompt != 12 || got.CachedPrompt != 3 || got.Completion != 5 {
			t.Errorf("账本=%+v 指标=%+v err=%v", rows, got, e)
		}
	}
}
func TestFoldWrapped(t *testing.T) {
	for _, prefix := range []string{"```json\n", "```\n", "<think>思考</think>\n```json\n"} {
		p := Pool{deps: Deps{Now: time.Now, MaxPromptTokens: 8000, SummaryModel: foldModel{text: prefix + "{\"Summary\":\"ok\"}\n```"}}}
		if got, _, err := p.fold(t.Context(), "", nil, nil); err != nil || got != "ok" {
			t.Errorf("%q => %q", prefix, got)
		}
	}
}
