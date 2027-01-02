package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type queryEcho struct{}

func (queryEcho) Search(_ context.Context, q string) (string, error) { return q, nil }

func TestWebSearchQuery(t *testing.T) {
	tool := buildTools(toolDeps{WebSearch: queryEcho{}})[0]
	out, err := tool.Run(t.Context(), `{"query":"test"}`, toolruntime.Scope{})
	if err != nil || out.Summary != "test" || len(tool.Parameters) == 0 {
		t.Fatal(out, err, tool.Parameters)
	}
}

type schemaProbe struct{ stream, query string }

func (p *schemaProbe) Observe(_ context.Context, id string) (perception.Observation, error) {
	p.stream = id
	return perception.Observation{ID: "obs-" + id, Summary: "画面", StreamID: id, Modality: perception.ModalityVideo}, nil
}
func (p *schemaProbe) Brief(_ context.Context, r corecontext.Request) (string, []corecontext.ItemRef, error) {
	if len(r.Scene.Recent) > 0 {
		p.query = r.Scene.Recent[0].Text
	}
	return p.query, nil, nil
}
func TestNineSchemas(t *testing.T) {
	b := inmem.New()
	p := new(schemaProbe)
	tools := buildTools(toolDeps{Stores: Stores{Memory: b.Memory, Viewer: b.Viewer, Perception: b.Perception, Self: b.Self}, Watch: p, Knowledge: p, WatchStreamID: "default", WebSearch: queryEcho{}, Now: time.Now})
	cases := map[string]string{"viewer_profile": "uid", "memory_search": "query", "web_search": "query", "presence_history": "days", "live_status": "room_id", "watch_stream": "stream_id", "transcribe_audio": "stream_id", "knowledge_search": "query", "perception_recent": "hours"}
	scope := toolruntime.Scope{ThreadID: "live:test", ActorID: "actor"}
	scope.ContextRequest.Audience = event.Audience{ThreadID: scope.ThreadID, ActorID: scope.ActorID}
	for _, tool := range tools {
		field := cases[tool.Name]
		delete(cases, tool.Name)
		var spec struct {
			Properties map[string]struct{ Type string }
			Required   []string
		}
		if json.Unmarshal(tool.Parameters, &spec) != nil || spec.Properties[field].Type == "" {
			t.Fatal(tool.Name, string(tool.Parameters))
		}
		required := tool.Name == "memory_search" || tool.Name == "web_search"
		if required != (len(spec.Required) == 1 && spec.Required[0] == "query") {
			t.Error(tool.Name, spec)
		}
		for _, bad := range []string{"{", "null", "[]", `{"unknown":0}`, `{"` + field + `":false}`, `{"` + field + `":null}`} {
			_, err := tool.Run(t.Context(), bad, scope)
			if err == nil || !json.Valid([]byte(err.Error())) {
				t.Errorf("%s %q: %v", tool.Name, bad, err)
			}
		}
		_, err := tool.Run(t.Context(), "{}", scope)
		if (err != nil) != required {
			t.Errorf("%s {}: %v", tool.Name, err)
		}
		switch tool.Name {
		case "watch_stream", "transcribe_audio":
			if p.stream != "default" {
				t.Error(p.stream)
			}
			if _, err := tool.Run(t.Context(), `{"stream_id":"other"}`, scope); err != nil || p.stream != "other" {
				t.Error(p.stream, err)
			}
		case "knowledge_search":
			if _, err := tool.Run(t.Context(), `{"query":"test"}`, scope); err != nil || p.query != "test" {
				t.Error(p.query, err)
			}
		case "web_search", "memory_search":
			if _, err := tool.Run(t.Context(), "keyword", scope); err != nil {
				t.Error(err)
			}
		case "viewer_profile":
			private := scope
			private.ContextRequest.Audience.Private = true
			private.ContextRequest.PrivateMemoryAuthorized = true
			for _, args := range []string{`{"actor_id":"other"}`, `{"uid":"other"}`, `{"uid":"other","actor_id":"actor"}`} {
				if _, err := tool.Run(t.Context(), args, private); err == nil {
					t.Error("跨用户访问", args)
				}
			}
		}
	}
	if len(cases) > 0 {
		t.Fatal(cases)
	}
}

type schemaStore struct{ toolruntime.SpillStore }

func TestArtifactRegistration(t *testing.T) {
	if len(buildTools(toolDeps{})) != 0 {
		t.Fatal("未配置存储时不得注册读取工具")
	}
	tools := buildTools(toolDeps{SpillStore: schemaStore{}})
	if len(tools) != 1 || tools[0].Name != "artifact_read" || tools[0].Risk != "read" {
		t.Fatal(tools)
	}
}

func TestW1BochaUsage(t *testing.T) {
	b := inmem.New()
	cfg := config.Default()
	cfg.Tools.WebSearchProtocol = "bocha"
	cfg.Tools.WebSearchURL = "https://example.invalid"
	tool := buildTools(toolDeps{Config: &cfg, Usage: &obs.UsageRecorder{Store: b.Usage}, WebSearch: queryEcho{}})[0]
	if _, err := tool.Run(t.Context(), `{"query":"test"}`, toolruntime.Scope{}); err != nil {
		t.Fatal(err)
	}
	s, err := b.Usage.SummarizeUsage(t.Context(), obs.UsageQuery{Purpose: "web_search"})
	if err != nil || s.ByModel["bocha"].OKCalls != 1 || s.Total.UnknownUsageCalls != 0 {
		t.Fatal(s, err)
	}
}

type failedSearch struct{ err error }

func (f failedSearch) Search(context.Context, string) (string, error) { return "", f.err }
func TestFreezeSearch(t *testing.T) {
	b := inmem.New()
	cfg := config.Default()
	cfg.Tools.WebSearchProtocol = "bocha"
	cfg.Tools.WebSearchURL = "https://example.invalid"
	for _, failure := range []error{context.DeadlineExceeded, context.Canceled, nil} {
		tool := buildTools(toolDeps{Config: &cfg, Usage: &obs.UsageRecorder{Store: b.Usage}, WebSearch: failedSearch{failure}})[0]
		out, err := tool.Run(t.Context(), `{"query":"test"}`, toolruntime.Scope{})
		if out.Verified || (err == nil) != (failure == nil) {
			t.Error(out, err)
		}
	}
	s, err := b.Usage.SummarizeUsage(t.Context(), obs.UsageQuery{Purpose: "web_search"})
	if err != nil || s.Total.Calls != 3 || s.Total.OKCalls != 0 {
		t.Error(s.Total, err)
	}
}
