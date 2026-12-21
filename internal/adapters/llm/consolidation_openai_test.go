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
	if PromptVersion != "l2-v3" {
		t.Fatal(PromptVersion)
	}
	const change = `{"op":"open_intent","ttl_seconds":3600,"body":"思考","evidence_ids":["a"]}`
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
			b.Body = strings.Repeat("大", 6000)
			snap, err := c.BuildSnapshot(req, c.Limits{Count: 5, Page: 5, Tokens: client.InputLimit(1800)}, c.Cursor{}, []c.Observation{a, b}, nil)
			if err != nil || !snap.Truncated {
				t.Fatal(err)
			}
			p, u, err := client.Propose(t.Context(), snap.Input())
			if err != nil || len(p.Changes) != 1 || p.ToSeq != 1 || u.Cost != 14 || record.Prompt != PromptVersion || record.Version != version || record.Requested != alias || record.Provider != "deepseek" || record.Date == "" {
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
	inputs := []string{strings.Replace(valid, "model", "MODEL", 1), strings.Replace(valid, "choices", "CHOICES", 1), strings.Replace(valid, "content", "Content", 1), valid + "{}", strings.Repeat(" ", 256<<10) + valid, strings.Replace(valid, `"model"`, `"model":"bad","model"`, 1), strings.Replace(valid, "{", `{"provider":"bad",`, 1), envelope("other", "stop", good), envelope("DeepSeek-V4.1-Flash-1215", "stop", good)}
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

func TestSnapshotProtocol(t *testing.T) {
	h := c.CognitionUnit{Kind: c.EpisodicNote, Projection: c.Projection{ID: "note", Status: c.Active, Version: 3, EvidenceIDs: []c.Evidence{{ID: "past", BindingVersion: 2}}}}
	in := c.ReasonerInput{Partition: c.Partition{Level: "l2"}, History: []c.CognitionUnit{h}, Events: []c.InputEvent{{Evidence: c.Evidence{ID: "now"}}}}
	const good = `{"op":"supersede","target_id":"note","expected_version":3,"body":"更正","evidence_ids":["past"]}`
	parse := func(ch string, ok bool) {
		t.Helper()
		_, err := parseChanges(`{"changes":[`+ch+`]}`, in)
		if (err == nil) != ok {
			t.Fatal("协议校验错误", ch)
		}
	}
	parse(good, true)
	for _, bad := range []string{strings.Replace(good, "past", "other", 1), strings.Replace(good, "note", "other", 1), strings.Replace(good, "3", "4", 1), strings.Replace(good, "body", "Body", 1), strings.Replace(good, "target_id", "target_ID", 1), good + "," + good} {
		parse(bad, false)
	}
	in.History[0].Status = c.Expired
	parse(good, false)
	in.History[0] = h
	in.History[0].ThreadID = "another"
	parse(good, false)
	in.History[0] = h
	const intent = `{"op":"open_intent","body":"思考","ttl_seconds":3600,"evidence_ids":["past"]}`
	parse(intent, false)
	in.Events = nil
	in.Trigger = c.IntentTrigger
	in.History[0].Kind = c.OpenIntent
	parse(intent, true)
	for _, ttl := range []string{"0", "86401", "-1", "1.5"} {
		parse(strings.Replace(intent, "3600", ttl, 1), false)
	}
	parse(good, false)
	in.Trigger = c.StateTrigger
	parse(intent, false)
}
