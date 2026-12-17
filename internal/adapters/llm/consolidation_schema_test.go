package llm

import (
	c "RaiseMyFish/internal/core/cognition"
	"encoding/json"
	"strings"
	"testing"
)

// 穷举操作和五个可选字段的组合，取代分别对照普通条目与意图目标。
func TestReflectionSchema(t *testing.T) {
	_, raw, ok := strings.Cut(ReflectionPrompt, "JSON Schema: ")
	if !ok {
		t.Fatal("缺少协议")
	}
	var schema struct {
		Properties struct {
			Changes struct {
				Items struct {
					AdditionalProperties bool
					Properties           map[string]json.RawMessage
					OneOf                []struct {
						Required   []string
						Properties map[string]json.RawMessage
					}
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		t.Fatal(err)
	}
	spec := schema.Properties.Changes.Items
	if spec.AdditionalProperties || len(spec.Properties) != 6 || len(spec.OneOf) != 6 {
		t.Fatal("操作分支不完整")
	}
	in := c.ReasonerInput{Partition: c.Partition{Level: "l2"}, Events: []c.InputEvent{{Evidence: c.Evidence{ID: "new"}}}, History: []c.CognitionUnit{{Kind: c.EpisodicNote, Projection: c.Projection{ID: "old", Status: c.Active, Version: 1}}}}
	for _, op := range []string{"episode", "episodic_note", "tentative_interest", "open_intent", "supersede", "expire"} {
		for mask := range 32 {
			fields := map[string]any{"op": op}
			for i, k := range []string{"body", "evidence_ids", "target_id", "expected_version", "ttl_seconds"} {
				if mask&(1<<i) != 0 {
					fields[k] = []any{"摘要", []string{"new"}, "old", 1, 3600}[i]
				}
			}
			branches := 0
			for _, b := range spec.OneOf {
				var tag struct{ Const string }
				if err := json.Unmarshal(b.Properties["op"], &tag); err != nil {
					t.Fatal(err)
				}
				valid := op == tag.Const
				for _, k := range b.Required {
					valid = valid && fields[k] != nil
				}
				for k := range fields {
					valid = valid && spec.Properties[k] != nil && string(b.Properties[k]) != "false"
				}
				if valid {
					branches++
				}
			}
			buf, err := json.Marshal(map[string]any{"changes": []any{fields}})
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range []c.UnitKind{c.EpisodicNote, c.OpenIntent} {
				in.History[0].Kind = kind
				_, err = parseChanges(string(buf), in)
				allowed := branches == 1 && (op != "supersede" || (kind == c.OpenIntent) == (fields["ttl_seconds"] != nil))
				if allowed != (err == nil) {
					t.Fatalf("操作 %s 字段掩码 %d 目标 %s 与解析不一致", op, mask, kind)
				}
			}
		}
	}
}
