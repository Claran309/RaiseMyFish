package llm

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReflectionProtocol(t *testing.T) {
	const change = `{"op":"open_intent","body":"思考","evidence_ids":["a"]}`
	const good = `{"changes":[` + change + `]}`
	for _, mode := range []string{"", "omit", "enabled"} {
		t.Run(mode, func(t *testing.T) {
			var record ModelRecord
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model    string
					Thinking map[string]string
					Format   map[string]string `json:"response_format"`
					Messages []chatMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				if len(req.Messages) != 2 || req.Model != alias {
					t.Error("请求错误")
					return
				}
				want := mode
				switch want {
				case "":
					want = "disabled"
				case "omit":
					want = ""
				}
				if req.Thinking["type"] != want {
					t.Error("思考模式错误")
				}
				if req.Format != nil {
					if req.Format["type"] != "json_object" || !strings.Contains(req.Messages[0].Content, "JSON Schema") {
						t.Error("缺少协议")
					}
					raw := req.Messages[1].Content
					if strings.Count(raw, suffix) != 1 {
						t.Error("隔离块被注入")
					}
					var in c.ReasonerInput
					if json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimPrefix(raw, prefix), suffix)), &in) != nil || len(in.Events) != 1 || in.CoveredToSeq != 1 || in.Events[0].Seq != 1 {
						t.Error("前缀不一致")
					}
				} else if req.Messages[0].Content != AnswerPrompt {
					t.Error("回答模式错误")
				}
				_, err := fmt.Fprintf(w, `{"model":"%s","choices":[{"finish_reason":"stop","message":{"content":%q}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`, version, good)
				if err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			client, err := NewReflection(ReflectionOptions{OpenAIOptions: OpenAIOptions{BaseURL: srv.URL}, Thinking: mode, InputMicros: 1, OutputMicros: 2, RecallTokens: 100, Observe: func(v ModelRecord) { record = v }})
			if err != nil {
				t.Fatal(err)
			}
			req := c.Request{RunID: "r", Trigger: c.ExperienceTrigger, Partition: c.Partition{Level: "l2", Access: person.Access{Scope: event.ScopePublic}}}
			a := c.Observation{ExperienceEvent: c.ExperienceEvent{Access: req.Access, ID: "a", SourceEventID: "a", SourceSeq: 1, Status: c.Active, EventAuthenticity: c.RecordedInbound, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim, Body: suffix}}
			b := a
			b.ID = "b"
			b.SourceSeq = 2
			b.Body = strings.Repeat("大", 2000)
			snap, err := c.BuildSnapshot(req, c.Limits{Count: 5, Page: 5, Tokens: client.InputLimit(1000)}, c.Cursor{}, []c.Observation{a, b}, nil)
			if err != nil || !snap.Truncated {
				t.Fatal(err)
			}
			p, u, err := client.Propose(t.Context(), snap.Input())
			if err != nil || len(p.Changes) != 1 || p.ToSeq != 1 || u.Cost != 14 || record.Version != version || record.Requested != alias || record.Provider != "deepseek" || record.Date == "" {
				t.Fatal("模型观测或解析错误", err)
			}
			if _, _, err := client.Answer(t.Context(), "问题"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestReflectionRejection(t *testing.T) {
	const ch = `{"op":"episode","body":"ok","evidence_ids":["a"]}`
	const good = `{"changes":[]}`
	envelope := func(model, finish, content string) string {
		return fmt.Sprintf(`{"model":%q,"choices":[{"finish_reason":%q,"message":{"content":%q}}]}`, model, finish, content)
	}
	valid := envelope(alias, "stop", good)
	inputs := []string{valid + "{}", strings.Repeat(" ", 256<<10) + valid, strings.Replace(valid, `"model"`, `"model":"bad","model"`, 1), strings.Replace(valid, "{", `{"provider":"bad",`, 1), envelope("other", "stop", good), envelope("DeepSeek-V4.1-Flash-1215", "stop", good)}
	for _, reason := range []string{"length", "content_filter", ""} {
		inputs = append(inputs, envelope(alias, reason, good))
	}
	for _, s := range []string{"", "   ", good + " tail", `{"changes":[],"changes":[]}`, `{"changes":null}`, `{"changes":[],"admin":true}`, `{"changes":false}`, `{"changes":[` + strings.Repeat(ch+",", 8) + ch + `]}`, `{"changes":[` + strings.Replace(ch, "ok", strings.Repeat("x", 1025), 1) + `]}`, `{"changes":[` + strings.Replace(ch, "episode", "send", 1) + `]}`, `{"changes":[` + strings.Replace(ch, "ok", `x","body":"y`, 1) + `]}`} {
		inputs = append(inputs, envelope(alias, "stop", s))
	}
	for i, data := range append(inputs, valid) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, data) }))
		client, err := NewReflection(ReflectionOptions{OpenAIOptions: OpenAIOptions{BaseURL: srv.URL}, InputMicros: 1, OutputMicros: 1})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		_, u, err := client.Propose(t.Context(), c.ReasonerInput{Partition: c.Partition{Level: "l2"}, Events: []c.InputEvent{{Evidence: c.Evidence{ID: "a"}}}})
		srv.Close()
		if i < len(inputs) && err == nil || i == len(inputs) && (err != nil || !u.Unknown) {
			t.Fatal("异常响应处理错误", i)
		}
	}
}
